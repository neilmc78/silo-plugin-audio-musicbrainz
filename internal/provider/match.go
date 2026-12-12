package provider

import (
	"cmp"
	"slices"
	"strings"
	"unicode"

	"github.com/neilmc78/silo-plugin-audio-musicbrainz/internal/musicbrainz"
)

// Match strengths, strongest last.
const (
	matchNone = iota
	// The query starts with the title but the rest is not the credit:
	// another artist's album of the same name.
	matchTitlePrefix
	// The query is the title alone (Silo knew no artist).
	matchTitle
	// The query is the title followed by text that holds the credit or is
	// held in it.
	matchTitleArtist
	// The query is exactly the title followed by the credit.
	matchExact
)

// normalize lowercases s, spells "&" and "+" as "and", and turns every other
// run of punctuation into one space, so tags and MusicBrainz titles compare
// on their words.
func normalize(s string) string {
	var b strings.Builder
	space := true
	write := func(word string) {
		if !space {
			b.WriteByte(' ')
		}
		b.WriteString(word)
		space = false
	}
	var word strings.Builder
	flush := func() {
		if word.Len() > 0 {
			write(word.String())
			word.Reset()
		}
	}
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			word.WriteRune(r)
		case r == '\'' || r == '’':
			// "Don't" and "Dont" are the same word.
		case r == '&' || r == '+':
			flush()
			write("and")
		default:
			flush()
		}
	}
	flush()
	return b.String()
}

// withoutBrackets drops bracketed edition notes such as "(Deluxe Edition)".
func withoutBrackets(s string) string {
	return strings.TrimSpace(bracketPattern.ReplaceAllString(s, ""))
}

// LuceneQuery turns Silo's "album artist" query into a release group search
// that lets each word match either the title or the credit, so MusicBrainz
// ranks groups matching on both highest. It returns "" for a query with no
// words.
func LuceneQuery(query string) string {
	words := strings.Fields(normalize(query))
	if len(words) == 0 {
		return ""
	}
	terms := strings.Join(words, " ")
	return "releasegroup:(" + terms + ") OR artist:(" + terms + ")"
}

// matchStrength says how well a release group explains the query.
func matchStrength(query string, group musicbrainz.ReleaseGroup) int {
	credit := normalize(group.Credit())
	best := matchNone
	for _, q := range unique(normalize(query), normalize(withoutBrackets(query))) {
		for _, title := range unique(normalize(group.Title), normalize(withoutBrackets(group.Title))) {
			if title == "" {
				continue
			}
			best = max(best, strength(q, title, credit))
		}
	}
	return best
}

func strength(query, title, credit string) int {
	switch {
	case credit != "" && query == title+" "+credit:
		return matchExact
	case query == title:
		return matchTitle
	case strings.HasPrefix(query, title+" "):
		rest := strings.TrimPrefix(query, title+" ")
		if credit != "" && (strings.Contains(rest, credit) || strings.Contains(credit, rest)) {
			return matchTitleArtist
		}
		return matchTitlePrefix
	}
	return matchNone
}

func unique(values ...string) []string {
	var out []string
	for _, v := range values {
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// RankGroups keeps the release groups whose title (and credit) make up the
// query, best first, at most limit of them. Groups that only share the title
// with another artist are kept only when nothing better matched, for Silo's
// own artist check to judge. Ties go to the group released in year, then to
// plain studio albums over compilations and live records, then to
// MusicBrainz's own score.
func RankGroups(query string, year int, groups []musicbrainz.ReleaseGroup, limit int) []musicbrainz.ReleaseGroup {
	type ranked struct {
		group    musicbrainz.ReleaseGroup
		strength int
		index    int
	}
	var all []ranked
	best := matchNone
	for i, g := range groups {
		s := matchStrength(query, g)
		if s == matchNone {
			continue
		}
		best = max(best, s)
		all = append(all, ranked{group: g, strength: s, index: i})
	}
	floor := matchTitle
	if best < matchTitle {
		floor = matchTitlePrefix
	}
	all = slices.DeleteFunc(all, func(r ranked) bool { return r.strength < floor })
	slices.SortStableFunc(all, func(a, b ranked) int {
		return cmp.Or(
			cmp.Compare(b.strength, a.strength),
			cmp.Compare(yearRank(b.group, year), yearRank(a.group, year)),
			cmp.Compare(typeRank(b.group), typeRank(a.group)),
			cmp.Compare(b.group.Score, a.group.Score),
			cmp.Compare(a.index, b.index),
		)
	})
	out := make([]musicbrainz.ReleaseGroup, 0, min(limit, len(all)))
	for _, r := range all {
		if len(out) == limit {
			break
		}
		out = append(out, r.group)
	}
	return out
}

func yearRank(g musicbrainz.ReleaseGroup, year int) int {
	if year > 0 && g.Year() == year {
		return 1
	}
	return 0
}

// typeRank prefers albums, then EPs and singles, and anything with a
// secondary type (compilation, live, remix, soundtrack) after those.
func typeRank(g musicbrainz.ReleaseGroup) int {
	rank := 0
	switch strings.ToLower(g.PrimaryType) {
	case "album":
		rank = 3
	case "ep":
		rank = 2
	case "single":
		rank = 1
	}
	if len(g.SecondaryTypes) == 0 {
		rank += 4
	}
	return rank
}
