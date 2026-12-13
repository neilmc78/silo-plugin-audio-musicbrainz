package provider

import (
	"strings"
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/neilmc78/silo-plugin-audio-musicbrainz/internal/musicbrainz"
)

func discoverRequest(t *testing.T, query string) *pluginv1.SearchMetadataRequest {
	t.Helper()
	marker, err := structpb.NewStruct(map[string]any{discoverKey: discoverAlbums})
	if err != nil {
		t.Fatal(err)
	}
	return &pluginv1.SearchMetadataRequest{Query: query, ItemType: ItemType, ProviderIds: marker}
}

func resultTitles(resp *pluginv1.SearchMetadataResponse) []string {
	var out []string
	for _, r := range resp.GetResults() {
		out = append(out, r.GetTitle())
	}
	return out
}

func group(id, title, artist, kind, date string, count int, secondary ...string) musicbrainz.ReleaseGroup {
	return musicbrainz.ReleaseGroup{
		ID: id, Title: title, PrimaryType: kind, SecondaryTypes: secondary, FirstReleaseDate: date, Count: count,
		ArtistCredit: []musicbrainz.ArtistCredit{{Name: artist}},
	}
}

// An artist's name lists their albums, studio albums newest first, before
// albums that only share words with the name.
func TestDiscoverListsANamedArtistsAlbums(t *testing.T) {
	mb := &fakeMB{
		artists: []musicbrainz.ArtistMatch{{ID: "dl", Name: "Def Leppard", Score: 100}},
		discography: map[string][]musicbrainz.ReleaseGroup{"dl": {
			group("pyro", "Pyromania", "Def Leppard", "Album", "1983", 0),
			group("live", "Viva! Hysteria", "Def Leppard", "Album", "2013", 0, "Live"),
			group("hyst", "Hysteria", "Def Leppard", "Album", "1987", 0),
		}},
		search: []musicbrainz.ReleaseGroup{
			group("self", "Def Leppard", "Def Leppard", "Album", "2015", 9),
			group("hyst", "Hysteria", "Def Leppard", "Album", "1987", 60),
		},
	}
	resp, err := newTestProvider(mb, nil).Search(t.Context(), discoverRequest(t, "def leppard"))
	if err != nil {
		t.Fatal(err)
	}
	got := resultTitles(resp)
	want := []string{"Hysteria", "Pyromania", "Viva! Hysteria", "Def Leppard"}
	if len(got) != len(want) {
		t.Fatalf("titles = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("titles = %v, want %v", got, want)
		}
	}
}

// A title shared by many albums puts the one with more releases first.
func TestDiscoverRanksASharedTitleByReleases(t *testing.T) {
	mb := &fakeMB{search: []musicbrainz.ReleaseGroup{
		group("a", "Hysteria", "Amnesia", "Album", "1988", 1),
		group("b", "Hysteria Live", "Someone", "Album", "1990", 80),
		group("c", "Hysteria", "Def Leppard", "Album", "1987", 60),
	}}
	resp, err := newTestProvider(mb, nil).Search(t.Context(), discoverRequest(t, "Hysteria"))
	if err != nil {
		t.Fatal(err)
	}
	if got := resultTitles(resp); len(got) != 3 || resp.GetResults()[0].GetProviderId() != "c" || got[2] != "Hysteria Live" {
		t.Fatalf("results = %v (first %s)", got, resp.GetResults()[0].GetProviderId())
	}
}

// A misspelt title finds the album it nearly spells ahead of titles that
// only share a word.
func TestDiscoverForgivesATypo(t *testing.T) {
	mb := &fakeMB{search: []musicbrainz.ReleaseGroup{
		group("a", "Almost Definately", "Ekkohaus", "Single", "2010", 1),
		group("b", "Maybe Maybe", "Someone", "Single", "2020", 1),
		group("c", "Definitely Maybe", "Oasis", "Album", "1994", 90),
	}}
	resp, err := newTestProvider(mb, nil).Search(t.Context(), discoverRequest(t, "Definately Maybe"))
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetResults()[0].GetProviderId() != "c" {
		t.Fatalf("results = %v", resultTitles(resp))
	}
	if q := mb.queries[len(mb.queries)-1]; !strings.Contains(q, "definately~ AND maybe~") {
		t.Fatalf("query = %s", q)
	}
}
