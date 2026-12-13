package provider

import (
	"context"
	"errors"
	"slices"
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/neilmc78/silo-plugin-audio-musicbrainz/internal/audiodb"
	"github.com/neilmc78/silo-plugin-audio-musicbrainz/internal/coverart"
	"github.com/neilmc78/silo-plugin-audio-musicbrainz/internal/musicbrainz"
)

const (
	bridgeID   = "0f28e4bf-8ac9-3a1d-9a7f-1d09f3bf5b49"
	bridgeRel  = "d7f7ff80-4e0a-4b4e-8a9c-6d3c2c7f0b11"
	greatestID = "11111111-2222-3333-4444-555555555555"
	liveID     = "66666666-7777-8888-9999-000000000000"
	sgArtistID = "5d02f264-e225-41ff-83f7-d9b1f0b1874a"
)

func credit(name, id, join string) musicbrainz.ArtistCredit {
	return musicbrainz.ArtistCredit{Name: name, JoinPhrase: join, Artist: musicbrainz.Artist{ID: id, Name: name}}
}

var bridge = musicbrainz.ReleaseGroup{
	ID: bridgeID, Title: "Bridge Over Troubled Water", PrimaryType: "Album",
	FirstReleaseDate: "1970-01-26", Score: 100,
	ArtistCredit: []musicbrainz.ArtistCredit{credit("Simon & Garfunkel", sgArtistID, "")},
	Genres:       []musicbrainz.Genre{{Name: "folk rock", Count: 7}, {Name: "pop", Count: 2}, {Name: "rock", Count: 0}},
}

type fakeMB struct {
	groups   map[string]musicbrainz.ReleaseGroup
	releases map[string]string
	search   []musicbrainz.ReleaseGroup
	err      error
	// discovery
	artists     []musicbrainz.ArtistMatch
	discography map[string][]musicbrainz.ReleaseGroup
	queries     []string
	lookups     int
}

func (f *fakeMB) SearchReleaseGroups(_ context.Context, query string, _ int) ([]musicbrainz.ReleaseGroup, error) {
	f.queries = append(f.queries, query)
	return f.search, f.err
}

func (f *fakeMB) ReleaseGroup(_ context.Context, id string) (musicbrainz.ReleaseGroup, error) {
	f.lookups++
	if f.err != nil {
		return musicbrainz.ReleaseGroup{}, f.err
	}
	g, ok := f.groups[id]
	if !ok {
		return musicbrainz.ReleaseGroup{}, musicbrainz.ErrNotFound
	}
	return g, nil
}

func (f *fakeMB) SearchArtists(_ context.Context, name string, _ int) ([]musicbrainz.ArtistMatch, error) {
	return f.artists, f.err
}

func (f *fakeMB) ArtistReleaseGroups(_ context.Context, artistID string, _ int) ([]musicbrainz.ReleaseGroup, error) {
	return f.discography[artistID], f.err
}

func (f *fakeMB) ReleaseGroupOfRelease(_ context.Context, id string) (string, error) {
	if g, ok := f.releases[id]; ok {
		return g, nil
	}
	return "", musicbrainz.ErrNotFound
}

type fakeCovers map[string]string

func (f fakeCovers) Front(_ context.Context, id string) (coverart.Image, bool, error) {
	u, ok := f[id]
	return coverart.Image{URL: u}, ok, nil
}

type fakeAudioDB struct {
	albums  map[string]audiodb.Album
	artists map[string]audiodb.Artist
}

func (f fakeAudioDB) AlbumByReleaseGroup(_ context.Context, id string) (audiodb.Album, bool, error) {
	a, ok := f.albums[id]
	return a, ok, nil
}

func (f fakeAudioDB) ArtistByMBID(_ context.Context, id string) (audiodb.Artist, bool, error) {
	a, ok := f.artists[id]
	return a, ok, nil
}

func newTestProvider(mb *fakeMB, adb AudioDB) *Provider {
	covers := fakeCovers{bridgeID: "https://archive.org/bridge-1200.jpg"}
	var newADB func(string) AudioDB
	if adb != nil {
		newADB = func(string) AudioDB { return adb }
	}
	return NewWithClients(nil, mb, covers, newADB)
}

func ids(t *testing.T, id string) *structpb.Struct {
	t.Helper()
	s, err := structpb.NewStruct(map[string]any{CapabilityID: id})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func titles(groups []musicbrainz.ReleaseGroup) []string {
	var out []string
	for _, g := range groups {
		out = append(out, g.Title+" / "+g.Credit())
	}
	return out
}

func TestRankGroupsKeepsTitleAndArtistMatches(t *testing.T) {
	cheryl := []musicbrainz.ArtistCredit{credit("Cheryl Cole", "c", "")}
	groups := []musicbrainz.ReleaseGroup{
		{ID: "a", Title: "3 Words", PrimaryType: "Album", Score: 100, ArtistCredit: cheryl},
		{ID: "b", Title: "Messy Little Raindrops", PrimaryType: "Album", Score: 90, ArtistCredit: cheryl},
		{ID: "c", Title: "Messy Little Raindrops", PrimaryType: "Album", SecondaryTypes: []string{"Live"}, Score: 95, ArtistCredit: cheryl},
		{ID: "d", Title: "Messy Little Raindrops", PrimaryType: "Album", Score: 99, ArtistCredit: []musicbrainz.ArtistCredit{credit("Someone Else", "x", "")}},
	}
	got := titles(RankGroups("Messy Little Raindrops (Deluxe Edition) Cheryl Cole", 0, groups, 5))
	want := []string{"Messy Little Raindrops / Cheryl Cole", "Messy Little Raindrops / Cheryl Cole"}
	if !slices.Equal(got, want) {
		t.Fatalf("ranked = %q, want %q", got, want)
	}
	if first := RankGroups("Messy Little Raindrops Cheryl Cole", 0, groups, 5)[0]; first.ID != "b" {
		t.Fatalf("first = %s, want the studio album b over the live record", first.ID)
	}
}

func TestRankGroupsMatchesAmpersandsAndYear(t *testing.T) {
	remaster := bridge
	remaster.ID, remaster.FirstReleaseDate, remaster.Score = "r", "2011-03-01", 100
	got := RankGroups("Bridge over Troubled Water Simon and Garfunkel", 1970, []musicbrainz.ReleaseGroup{remaster, bridge}, 5)
	if len(got) != 2 || got[0].ID != bridgeID {
		t.Fatalf("ranked = %q, want the 1970 group first", titles(got))
	}
}

func TestRankGroupsFallsBackToTitleOnlyMatches(t *testing.T) {
	abba := musicbrainz.ReleaseGroup{ID: "abba", Title: "Greatest Hits", PrimaryType: "Album", ArtistCredit: []musicbrainz.ArtistCredit{credit("ABBA", "x", "")}}
	if got := RankGroups("Greatest Hits Queen", 0, []musicbrainz.ReleaseGroup{abba}, 5); len(got) != 1 {
		t.Fatalf("ranked = %q, want the same-title album left for Silo's artist check", titles(got))
	}
	if got := RankGroups("Something Else Entirely", 0, []musicbrainz.ReleaseGroup{abba}, 5); len(got) != 0 {
		t.Fatalf("ranked = %q, want nothing", titles(got))
	}
}

func TestLuceneQueryTriesEachTitleArtistSplit(t *testing.T) {
	got := LuceneQuery("Bad: Michael Jackson")
	want := `(releasegroup:"bad" AND artist:"michael jackson") OR (releasegroup:"michael jackson" AND artist:"bad") OR ` +
		`(releasegroup:"bad michael" AND artist:"jackson") OR (releasegroup:"jackson" AND artist:"bad michael") OR ` +
		`releasegroup:(bad michael jackson)`
	if got != want {
		t.Fatalf("LuceneQuery = %q, want %q", got, want)
	}
	if got := LuceneQuery("Thriller"); got != "releasegroup:(thriller)" {
		t.Fatalf("a one-word query searches the title: %q", got)
	}
	if LuceneQuery(" !? ") != "" {
		t.Fatal("a query with no words must not search")
	}
}

func TestRankGroupsTakesTheArtistTypedFirst(t *testing.T) {
	credit := []musicbrainz.ArtistCredit{{Name: "Michael Jackson"}}
	bad := musicbrainz.ReleaseGroup{ID: "bad", Title: "Bad", PrimaryType: "Album", ArtistCredit: credit}
	comp := musicbrainz.ReleaseGroup{ID: "comp", Title: "Michael Jackson", PrimaryType: "Album", SecondaryTypes: []string{"Compilation"}, ArtistCredit: credit}
	for _, query := range []string{"Michael Jackson Bad", "Bad Michael Jackson"} {
		got := RankGroups(query, 0, []musicbrainz.ReleaseGroup{comp, bad}, 5)
		if len(got) != 1 || got[0].ID != "bad" {
			t.Fatalf("%q ranked %+v, want only Bad", query, got)
		}
	}
}

func TestQueryID(t *testing.T) {
	for query, want := range map[string][2]string{
		"https://musicbrainz.org/release-group/" + bridgeID:  {"release-group", bridgeID},
		"https://musicbrainz.org/release/" + bridgeRel + "/": {"release", bridgeRel},
		"  " + bridgeID + " ":                                {"", bridgeID},
		"Bridge over Troubled Water":                         {"", ""},
	} {
		kind, id := QueryID(query)
		if kind != want[0] || id != want[1] {
			t.Errorf("QueryID(%q) = %q, %q, want %q, %q", query, kind, id, want[0], want[1])
		}
	}
}

func TestSearchByTextReturnsRankedGroups(t *testing.T) {
	mb := &fakeMB{search: []musicbrainz.ReleaseGroup{bridge}}
	p := newTestProvider(mb, nil)
	resp, err := p.Search(t.Context(), &pluginv1.SearchMetadataRequest{
		Query: "Bridge over Troubled Water Simon & Garfunkel", ItemType: ItemType, Year: 1970,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.GetResults()) != 1 {
		t.Fatalf("results = %d, want 1", len(resp.GetResults()))
	}
	r := resp.GetResults()[0]
	if r.GetProviderId() != bridgeID || r.GetYear() != 1970 || r.GetOverview() != "Simon & Garfunkel · Album" ||
		r.GetProviderIds().AsMap()[CapabilityID] != bridgeID {
		t.Fatalf("result = %v", r)
	}
}

func TestSearchIgnoresOtherContentLevels(t *testing.T) {
	mb := &fakeMB{search: []musicbrainz.ReleaseGroup{bridge}}
	resp, err := newTestProvider(mb, nil).Search(t.Context(), &pluginv1.SearchMetadataRequest{Query: "Bridge", ItemType: "movie"})
	if err != nil || len(resp.GetResults()) != 0 || len(mb.queries) != 0 {
		t.Fatalf("results=%d queries=%d err=%v, want no search outside music", len(resp.GetResults()), len(mb.queries), err)
	}
}

func TestSearchByPastedReleaseIDFindsItsGroup(t *testing.T) {
	mb := &fakeMB{groups: map[string]musicbrainz.ReleaseGroup{bridgeID: bridge}, releases: map[string]string{bridgeRel: bridgeID}}
	p := newTestProvider(mb, nil)
	for _, query := range []string{bridgeRel, "https://musicbrainz.org/release/" + bridgeRel, bridgeID} {
		resp, err := p.Search(t.Context(), &pluginv1.SearchMetadataRequest{Query: query, ItemType: ItemType})
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.GetResults()) != 1 || resp.GetResults()[0].GetProviderId() != bridgeID {
			t.Fatalf("query %q: results = %v, want the release group", query, resp.GetResults())
		}
	}
	if len(mb.queries) != 0 {
		t.Fatalf("text searches = %d, want IDs looked up directly", len(mb.queries))
	}
}

func TestGetMetadataBuildsTheAlbum(t *testing.T) {
	mb := &fakeMB{groups: map[string]musicbrainz.ReleaseGroup{bridgeID: bridge}}
	adb := fakeAudioDB{
		albums:  map[string]audiodb.Album{bridgeID: {Description: " The duo's last album. ", Label: "Columbia"}},
		artists: map[string]audiodb.Artist{sgArtistID: {Fanart: "https://r2.theaudiodb.com/fanart.jpg"}},
	}
	p := newTestProvider(mb, adb)
	resp, err := p.GetMetadata(t.Context(), &pluginv1.GetMetadataRequest{ItemType: ItemType, ProviderIds: ids(t, bridgeID)})
	if err != nil {
		t.Fatal(err)
	}
	item := resp.GetItem()
	if item.GetTitle() != "Bridge Over Troubled Water" || item.GetYear() != 1970 || item.GetReleaseDate() != "1970-01-26" {
		t.Fatalf("item = %v", item)
	}
	if !slices.Equal(item.GetGenres(), []string{"Folk Rock", "Pop"}) {
		t.Fatalf("genres = %q", item.GetGenres())
	}
	if len(item.GetPeople()) != 1 || item.GetPeople()[0].GetName() != "Simon & Garfunkel" || item.GetPeople()[0].GetKind() != "author" {
		t.Fatalf("people = %v, want the credited artist as author", item.GetPeople())
	}
	if item.GetPosterPath() != "https://archive.org/bridge-1200.jpg" || item.GetBackdropPath() != "https://r2.theaudiodb.com/fanart.jpg" {
		t.Fatalf("poster=%q backdrop=%q", item.GetPosterPath(), item.GetBackdropPath())
	}
	if item.GetOverview() != "The duo's last album." || !slices.Equal(item.GetStudios(), []string{"Columbia"}) {
		t.Fatalf("overview=%q studios=%q", item.GetOverview(), item.GetStudios())
	}

	// The lookup is cached for the images Silo asks for next.
	images, err := p.GetImages(t.Context(), &pluginv1.GetImagesRequest{ItemType: ItemType, ProviderId: bridgeID})
	if err != nil {
		t.Fatal(err)
	}
	if len(images.GetImages()) != 2 || mb.lookups != 1 {
		t.Fatalf("images=%d lookups=%d, want poster and backdrop from one lookup", len(images.GetImages()), mb.lookups)
	}
}

func TestGetMetadataWithoutAudioDB(t *testing.T) {
	mb := &fakeMB{groups: map[string]musicbrainz.ReleaseGroup{bridgeID: bridge}}
	p := newTestProvider(mb, fakeAudioDB{albums: map[string]audiodb.Album{bridgeID: {Description: "x"}}})
	off, _ := structpb.NewStruct(map[string]any{fieldAudioDB: false})
	if err := p.Configure(t.Context(), []*pluginv1.ConfigEntry{{Key: keyMusicBrainz, Value: off}}); err != nil {
		t.Fatal(err)
	}
	resp, err := p.GetMetadata(t.Context(), &pluginv1.GetMetadataRequest{ItemType: ItemType, ProviderId: bridgeID})
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetItem().GetOverview() != "" {
		t.Fatalf("overview = %q with TheAudioDB off", resp.GetItem().GetOverview())
	}
}

func TestThrottledMusicBrainzPausesTheProvider(t *testing.T) {
	mb := &fakeMB{err: musicbrainz.ErrThrottled}
	_, err := newTestProvider(mb, nil).Search(t.Context(), &pluginv1.SearchMetadataRequest{Query: "Bridge", ItemType: ItemType})
	if status.Code(err) != codes.ResourceExhausted || len(status.Convert(err).Details()) == 0 {
		t.Fatalf("err = %v, want ResourceExhausted with a retry delay", err)
	}
	boom := errors.New("boom")
	if !errors.Is(providerError(boom), boom) {
		t.Fatal("other errors must pass through")
	}
}

func TestParseConfigRejectsWrongTypes(t *testing.T) {
	bad, _ := structpb.NewStruct(map[string]any{fieldAudioDB: "yes"})
	if _, err := ParseConfig([]*pluginv1.ConfigEntry{{Key: keyMusicBrainz, Value: bad}}); err == nil {
		t.Fatal("want an error for a non-boolean switch")
	}
	cfg, err := ParseConfig(nil)
	if err != nil || !cfg.AudioDB {
		t.Fatalf("defaults = %+v, %v; want TheAudioDB on", cfg, err)
	}
}

func TestNamesAndTitlesUsePlainPunctuation(t *testing.T) {
	g := musicbrainz.ReleaseGroup{
		ID: bridgeID, Title: "Appetite for Destruction \u2013 Don\u2019t Cry",
		ArtistCredit: []musicbrainz.ArtistCredit{credit("Guns N\u2019 Roses", "g", "")},
	}
	item := albumItem(g)
	if item.GetTitle() != "Appetite for Destruction - Don't Cry" || item.GetPeople()[0].GetName() != "Guns N' Roses" {
		t.Fatalf("title=%q artist=%q", item.GetTitle(), item.GetPeople()[0].GetName())
	}
}

func TestManualSearchShowsMusicBrainzResultsWhenNothingRanks(t *testing.T) {
	mb := &fakeMB{search: []musicbrainz.ReleaseGroup{bridge}, groups: map[string]musicbrainz.ReleaseGroup{bridgeID: bridge}}
	p := newTestProvider(mb, nil)
	// The enricher's "album artist" search keeps only groups that fit it.
	resp, err := p.Search(t.Context(), &pluginv1.SearchMetadataRequest{Query: "troubled simon", ItemType: ItemType})
	if err != nil || len(resp.GetResults()) != 0 {
		t.Fatalf("music search: results=%d err=%v, want none", len(resp.GetResults()), err)
	}
	// The Match dialog searches an album as an audiobook item and shows
	// MusicBrainz's own results for a person to pick from.
	resp, err = p.Search(t.Context(), &pluginv1.SearchMetadataRequest{Query: "troubled simon", ItemType: "audiobook"})
	if err != nil || len(resp.GetResults()) != 1 || resp.GetResults()[0].GetItemType() != "audiobook" {
		t.Fatalf("match search: results=%v err=%v, want the MusicBrainz result", resp.GetResults(), err)
	}
	meta, err := p.GetMetadata(t.Context(), &pluginv1.GetMetadataRequest{ItemType: "audiobook", ProviderId: bridgeID})
	if err != nil || meta.GetItem().GetTitle() != "Bridge Over Troubled Water" || meta.GetItem().GetItemType() != "audiobook" {
		t.Fatalf("GetMetadata as an audiobook item: %v, %v", meta.GetItem(), err)
	}
}
