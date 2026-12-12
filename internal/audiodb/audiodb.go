// Package audiodb reads album reviews and artist artwork from TheAudioDB
// (https://www.theaudiodb.com/free_music_api), which indexes both by their
// MusicBrainz IDs.
package audiodb

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DefaultBaseURL is TheAudioDB's v1 JSON API root, before the key.
const DefaultBaseURL = "https://www.theaudiodb.com/api/v1/json"

// DefaultKey is TheAudioDB's free v1 key. The plugin uses only the free
// v1 API; v2 needs a paid key.
const DefaultKey = "123"

// Client calls TheAudioDB.
type Client struct {
	baseURL string
	key     string
	http    *http.Client
}

// New returns a client using key, or the free v1 key when key is empty.
func New(key string) *Client {
	if strings.TrimSpace(key) == "" {
		key = DefaultKey
	}
	return &Client{baseURL: DefaultBaseURL, key: strings.TrimSpace(key), http: &http.Client{Timeout: 15 * time.Second}}
}

// WithBaseURL points the client at another server, such as a test server.
func (c *Client) WithBaseURL(base string) *Client {
	c.baseURL = strings.TrimRight(base, "/")
	return c
}

// Album is TheAudioDB's album record.
type Album struct {
	Description string `json:"strDescriptionEN"`
	Thumb       string `json:"strAlbumThumb"`
	Label       string `json:"strLabel"`
}

// Artist is TheAudioDB's artist record.
type Artist struct {
	Thumb     string `json:"strArtistThumb"`
	Fanart    string `json:"strArtistFanart"`
	Biography string `json:"strBiographyEN"`
}

func (c *Client) get(ctx context.Context, endpoint string, query url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/"+url.PathEscape(c.key)+"/"+endpoint+"?"+query.Encode(), nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("theaudiodb %s: %w", endpoint, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("theaudiodb %s: HTTP %d", endpoint, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("theaudiodb %s: decoding response: %w", endpoint, err)
	}
	return nil
}

// AlbumByReleaseGroup looks up an album by its MusicBrainz release group ID.
// ok is false when TheAudioDB does not know it.
func (c *Client) AlbumByReleaseGroup(ctx context.Context, mbid string) (Album, bool, error) {
	var out struct {
		Album []Album `json:"album"`
	}
	if err := c.get(ctx, "album-mb.php", url.Values{"i": {mbid}}, &out); err != nil {
		return Album{}, false, err
	}
	if len(out.Album) == 0 {
		return Album{}, false, nil
	}
	return out.Album[0], true, nil
}

// ArtistByMBID looks up an artist by MusicBrainz artist ID.
func (c *Client) ArtistByMBID(ctx context.Context, mbid string) (Artist, bool, error) {
	var out struct {
		Artists []Artist `json:"artists"`
	}
	if err := c.get(ctx, "artist-mb.php", url.Values{"i": {mbid}}, &out); err != nil {
		return Artist{}, false, err
	}
	if len(out.Artists) == 0 {
		return Artist{}, false, nil
	}
	return out.Artists[0], true, nil
}
