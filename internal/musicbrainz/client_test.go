package musicbrainz

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// searchResponse is trimmed from a real release-group search response.
const searchResponse = `{
  "created": "2026-01-01T00:00:00.000Z", "count": 1, "offset": 0,
  "release-groups": [{
    "id": "0f28e4bf-8ac9-3a1d-9a7f-1d09f3bf5b49",
    "type-id": "f529b476-6e62-324f-b0aa-1f3e33d313fc",
    "score": 100,
    "primary-type": "Album",
    "title": "Bridge Over Troubled Water",
    "first-release-date": "1970-01-26",
    "artist-credit": [{"name": "Simon & Garfunkel", "artist": {"id": "5d02f264-e225-41ff-83f7-d9b1f0b1874a", "name": "Simon & Garfunkel", "sort-name": "Simon & Garfunkel"}}],
    "secondary-types": ["Compilation"],
    "tags": [{"count": 3, "name": "folk rock"}]
  }]
}`

func TestSearchReleaseGroupsSendsUserAgentAndDecodes(t *testing.T) {
	var gotUA, gotQuery, gotFmt string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA, gotQuery, gotFmt = r.UserAgent(), r.URL.Query().Get("query"), r.URL.Query().Get("fmt")
		if r.URL.Path != "/release-group" {
			t.Errorf("path = %q", r.URL.Path)
		}
		_, _ = w.Write([]byte(searchResponse))
	}))
	defer srv.Close()

	c := New("Test/1.0 ( test )").WithBaseURL(srv.URL, 0)
	groups, err := c.SearchReleaseGroups(t.Context(), `releasegroup:(bridge)`, 5)
	if err != nil {
		t.Fatal(err)
	}
	if gotUA != "Test/1.0 ( test )" || gotQuery != "releasegroup:(bridge)" || gotFmt != "json" {
		t.Fatalf("ua=%q query=%q fmt=%q", gotUA, gotQuery, gotFmt)
	}
	if len(groups) != 1 {
		t.Fatalf("groups = %d", len(groups))
	}
	g := groups[0]
	if g.Title != "Bridge Over Troubled Water" || g.Year() != 1970 || g.Credit() != "Simon & Garfunkel" ||
		g.Score != 100 || len(g.SecondaryTypes) != 1 || g.Tags[0].Count != 3 {
		t.Fatalf("group = %+v", g)
	}
}

func TestCreditJoinsNamesWithJoinPhrases(t *testing.T) {
	g := ReleaseGroup{ArtistCredit: []ArtistCredit{
		{Name: "JAY Z", JoinPhrase: " / ", Artist: Artist{Name: "JAY-Z"}},
		{JoinPhrase: "", Artist: Artist{Name: "Linkin Park"}},
	}}
	if got := g.Credit(); got != "JAY Z / Linkin Park" {
		t.Fatalf("Credit = %q", got)
	}
	if (ReleaseGroup{FirstReleaseDate: "19xx"}).Year() != 0 {
		t.Fatal("a malformed date has no year")
	}
}

func TestStatusErrors(t *testing.T) {
	code := http.StatusNotFound
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
	}))
	defer srv.Close()
	c := New("Test/1.0").WithBaseURL(srv.URL, 0)
	if _, err := c.ReleaseGroup(t.Context(), "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("404: err = %v", err)
	}
	code = http.StatusServiceUnavailable
	if _, err := c.ReleaseGroup(t.Context(), "x"); !errors.Is(err, ErrThrottled) {
		t.Fatalf("503: err = %v", err)
	}
}

func TestRequestsAreSpacedOut(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"release-groups":[]}`))
	}))
	defer srv.Close()
	c := New("Test/1.0").WithBaseURL(srv.URL, 50*time.Millisecond)
	start := time.Now()
	for range 3 {
		if _, err := c.SearchReleaseGroups(t.Context(), "x", 1); err != nil {
			t.Fatal(err)
		}
	}
	if elapsed := time.Since(start); elapsed < 100*time.Millisecond {
		t.Fatalf("three requests took %v, want at least two 50ms gaps", elapsed)
	}
}

func TestThrottledRequestsAreRetried(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"release-groups":[{"id":"x","title":"T"}]}`))
	}))
	defer srv.Close()
	c := New("Test/1.0").WithBaseURL(srv.URL, time.Millisecond)
	groups, err := c.SearchReleaseGroups(t.Context(), "x", 1)
	if err != nil || len(groups) != 1 || calls != 3 {
		t.Fatalf("groups=%d calls=%d err=%v, want success on the third try", len(groups), calls, err)
	}
}

func TestDroppedConnectionsAreRetried(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			// Drop the connection without answering, as MusicBrainz does.
			conn, _, _ := w.(http.Hijacker).Hijack()
			_ = conn.Close()
			return
		}
		_, _ = w.Write([]byte(`{"release-groups":[]}`))
	}))
	defer srv.Close()
	c := New("Test/1.0").WithBaseURL(srv.URL, time.Millisecond)
	if _, err := c.SearchReleaseGroups(t.Context(), "x", 1); err != nil || calls != 2 {
		t.Fatalf("calls=%d err=%v, want success on the second try", calls, err)
	}
	srv.Close()
	if _, err := c.SearchReleaseGroups(t.Context(), "x", 1); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable once retries run out", err)
	}
}
