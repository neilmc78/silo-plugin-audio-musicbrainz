// Package coverart reads album covers from the Cover Art Archive
// (https://musicbrainz.org/doc/Cover_Art_Archive/API), which stores the
// artwork MusicBrainz editors upload.
package coverart

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// DefaultBaseURL is the Cover Art Archive root.
const DefaultBaseURL = "https://coverartarchive.org"

// Client calls the Cover Art Archive.
type Client struct {
	baseURL   string
	userAgent string
	http      *http.Client
}

// New returns a client that identifies itself with userAgent.
func New(userAgent string) *Client {
	return &Client{baseURL: DefaultBaseURL, userAgent: userAgent, http: &http.Client{Timeout: 20 * time.Second}}
}

// WithBaseURL points the client at another server, such as a test server.
func (c *Client) WithBaseURL(base string) *Client {
	c.baseURL = strings.TrimRight(base, "/")
	return c
}

// Image is one cover image.
type Image struct {
	URL       string
	Thumbnail string
}

type listing struct {
	Images []struct {
		Front      bool              `json:"front"`
		Approved   bool              `json:"approved"`
		Image      string            `json:"image"`
		Thumbnails map[string]string `json:"thumbnails"`
	} `json:"images"`
}

// Front returns the front cover of a release group, chosen by the archive
// from its releases. ok is false when the group has no cover.
func (c *Client) Front(ctx context.Context, releaseGroupID string) (Image, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/release-group/"+releaseGroupID, nil)
	if err != nil {
		return Image{}, false, err
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return Image{}, false, fmt.Errorf("cover art archive: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return Image{}, false, nil
	}
	if resp.StatusCode != http.StatusOK {
		return Image{}, false, fmt.Errorf("cover art archive: HTTP %d", resp.StatusCode)
	}
	var out listing
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return Image{}, false, fmt.Errorf("cover art archive: decoding response: %w", err)
	}
	for _, img := range out.Images {
		if !img.Front {
			continue
		}
		// The full image can be a 20 MB scan; the 1200px thumbnail is
		// plenty for a poster.
		full := firstNonEmpty(img.Thumbnails["1200"], img.Thumbnails["large"], img.Image)
		thumb := firstNonEmpty(img.Thumbnails["500"], img.Thumbnails["small"], full)
		if full == "" {
			continue
		}
		return Image{URL: https(full), Thumbnail: https(thumb)}, true, nil
	}
	return Image{}, false, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// https upgrades the archive's http links.
func https(u string) string {
	if rest, ok := strings.CutPrefix(u, "http://"); ok {
		return "https://" + rest
	}
	return u
}
