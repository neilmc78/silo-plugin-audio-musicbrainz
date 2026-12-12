package coverart

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFrontPicksTheFrontCoverThumbnail(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/release-group/abc" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"images":[
			{"front":false,"image":"http://coverartarchive.org/back.jpg","thumbnails":{}},
			{"front":true,"image":"http://coverartarchive.org/front.jpg","thumbnails":{"500":"http://coverartarchive.org/front-500.jpg","1200":"http://coverartarchive.org/front-1200.jpg"}}
		]}`))
	}))
	defer srv.Close()
	c := New("Test/1.0").WithBaseURL(srv.URL)
	img, ok, err := c.Front(t.Context(), "abc")
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if img.URL != "https://coverartarchive.org/front-1200.jpg" || img.Thumbnail != "https://coverartarchive.org/front-500.jpg" {
		t.Fatalf("image = %+v", img)
	}
	if _, ok, err := c.Front(t.Context(), "missing"); ok || err != nil {
		t.Fatalf("missing group: ok=%v err=%v, want no cover and no error", ok, err)
	}
}
