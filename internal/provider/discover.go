package provider

import (
	"cmp"
	"context"
	"slices"
	"strings"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"

	"github.com/neilmc78/silo-plugin-audio-musicbrainz/internal/musicbrainz"
)

// Silo marks a search for albums to request, rather than a match for an
// album in the library, with provider ID discover=albums.
const (
	discoverKey    = "discover"
	discoverAlbums = "albums"
)

const (
	discoverArtistLimit = 100
	discoverSearchLimit = 50
	discoverMaxResults  = 60
	// An artist search score at or above this, for a name equal to the
	// query, counts as the query naming that artist.
	discoverArtistScore = 90
)

// discover answers a search for albums to request. A query that names an
// artist lists that artist's albums and EPs, newest first, studio albums
// before live records and compilations. Albums whose title (or title and
// artist) the query names follow, the better known first, then the rest of
// MusicBrainz's matches.
func (p *Provider) discover(ctx context.Context, req *pluginv1.SearchMetadataRequest) (*pluginv1.SearchMetadataResponse, error) {
	resp := &pluginv1.SearchMetadataResponse{}
	query := strings.TrimSpace(req.GetQuery())
	if normalize(query) == "" {
		return resp, nil
	}
	seen := map[string]bool{}
	add := func(groups []musicbrainz.ReleaseGroup) {
		for _, g := range groups {
			if g.ID == "" || seen[g.ID] || len(resp.Results) >= discoverMaxResults {
				continue
			}
			seen[g.ID] = true
			resp.Results = append(resp.Results, searchResult(g, req.GetItemType()))
		}
	}

	artists, err := p.mb.SearchArtists(ctx, query, 5)
	if err != nil {
		return nil, providerError(err)
	}
	if artist, ok := namedArtist(query, artists); ok {
		groups, err := p.mb.ArtistReleaseGroups(ctx, artist.ID, discoverArtistLimit)
		if err != nil {
			return nil, providerError(err)
		}
		add(Discography(groups))
	}

	lucene := discoverLucene(query)
	if lucene != "" {
		groups, err := p.mb.SearchReleaseGroups(ctx, lucene, discoverSearchLimit)
		if err != nil {
			return nil, providerError(err)
		}
		add(RankDiscovered(query, groups))
	}
	return resp, nil
}

// namedArtist returns the artist the query names: a strong search match
// whose name is the query.
func namedArtist(query string, artists []musicbrainz.ArtistMatch) (musicbrainz.ArtistMatch, bool) {
	q := normalize(query)
	for _, a := range artists {
		if a.Score >= discoverArtistScore && normalize(a.Name) == q {
			return a, true
		}
	}
	return musicbrainz.ArtistMatch{}, false
}

// Discography orders an artist's release groups: studio albums, then EPs,
// then live records, compilations and the like, each newest first.
func Discography(groups []musicbrainz.ReleaseGroup) []musicbrainz.ReleaseGroup {
	out := slices.Clone(groups)
	slices.SortStableFunc(out, func(a, b musicbrainz.ReleaseGroup) int {
		return cmp.Or(
			cmp.Compare(typeRank(b), typeRank(a)),
			cmp.Compare(b.Year(), a.Year()),
		)
	})
	return out
}

// RankDiscovered orders search results for discovery: the groups whose title
// (with or without the artist) the query names first, then the rest. Within
// each, the group with more releases, a fair sign of a better known album,
// goes first, then plain albums over the rest, then MusicBrainz's score.
func RankDiscovered(query string, groups []musicbrainz.ReleaseGroup) []musicbrainz.ReleaseGroup {
	type ranked struct {
		group    musicbrainz.ReleaseGroup
		strength int
		close    int
	}
	all := make([]ranked, 0, len(groups))
	for _, g := range groups {
		s := matchStrength(query, g)
		if s == matchTitlePrefix {
			s = matchNone
		}
		all = append(all, ranked{group: g, strength: s, close: closeWords(query, g)})
	}
	slices.SortStableFunc(all, func(a, b ranked) int {
		return cmp.Or(
			cmp.Compare(b.strength, a.strength),
			cmp.Compare(b.close, a.close),
			cmp.Compare(b.group.Count, a.group.Count),
			cmp.Compare(typeRank(b.group), typeRank(a.group)),
			cmp.Compare(b.group.Score, a.group.Score),
		)
	})
	out := make([]musicbrainz.ReleaseGroup, len(all))
	for i, r := range all {
		out[i] = r.group
	}
	return out
}

// discoverLucene is LuceneQuery with a typo-tolerant word search added, so
// "Definately Maybe" still finds "Definitely Maybe".
func discoverLucene(query string) string {
	exact := LuceneQuery(query)
	words := strings.Fields(normalize(query))
	if exact == "" || len(words) == 0 {
		return exact
	}
	fuzzy := make([]string, len(words))
	for i, w := range words {
		if len([]rune(w)) >= 4 {
			fuzzy[i] = w + "~"
		} else {
			fuzzy[i] = w
		}
	}
	return exact + " OR releasegroup:(" + strings.Join(fuzzy, " AND ") + ")"
}

// closeWords scores how nearly a group's title and credit spell the query:
// the query words found in them, allowing a typo or two in longer words,
// less one for each title word the query lacks.
func closeWords(query string, g musicbrainz.ReleaseGroup) int {
	title := strings.Fields(normalize(g.Title))
	have := append(slices.Clone(title), strings.Fields(normalize(g.Credit()))...)
	score := 0
	used := make([]bool, len(title))
	for _, w := range strings.Fields(normalize(query)) {
		for i, h := range have {
			if nearWord(w, h) {
				score += 2
				if i < len(title) {
					used[i] = true
				}
				break
			}
		}
	}
	for _, u := range used {
		if !u {
			score--
		}
	}
	return score
}

// nearWord reports whether two words are the same allowing one edit in a
// word of 4 or more letters and two in one of 8 or more.
func nearWord(a, b string) bool {
	if a == b {
		return true
	}
	n := min(len([]rune(a)), len([]rune(b)))
	allowed := 0
	switch {
	case n >= 8:
		allowed = 2
	case n >= 4:
		allowed = 1
	}
	return allowed > 0 && editDistance(a, b) <= allowed
}

func editDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}
