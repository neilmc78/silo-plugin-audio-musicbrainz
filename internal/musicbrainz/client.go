// Package musicbrainz is a small client for the MusicBrainz web service
// (https://musicbrainz.org/doc/MusicBrainz_API). MusicBrainz asks clients to
// send a meaningful User-Agent and to make at most one request a second, so
// every request goes through one shared limiter.
package musicbrainz

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultBaseURL is the MusicBrainz web service root.
const DefaultBaseURL = "https://musicbrainz.org/ws/2"

// MinInterval is the gap the client keeps between requests. MusicBrainz
// allows one request a second per client; the margin keeps clock skew from
// tipping it over.
const MinInterval = 1100 * time.Millisecond

var (
	// ErrNotFound means MusicBrainz has no entity with that ID.
	ErrNotFound = errors.New("musicbrainz: not found")
	// ErrThrottled means MusicBrainz refused the request for going too fast
	// (HTTP 503) and the caller should back off.
	ErrThrottled = errors.New("musicbrainz: rate limited")
	// ErrUnavailable means MusicBrainz could not be reached or dropped the
	// connection, which it also does to clients it thinks are going too
	// fast. The caller should try again later.
	ErrUnavailable = errors.New("musicbrainz: unavailable")
)

// Client calls the MusicBrainz web service.
type Client struct {
	baseURL   string
	userAgent string
	http      *http.Client
	interval  time.Duration

	mu   sync.Mutex
	next time.Time
}

// New returns a client that identifies itself with userAgent.
func New(userAgent string) *Client {
	return &Client{
		baseURL:   DefaultBaseURL,
		userAgent: userAgent,
		http:      &http.Client{Timeout: 20 * time.Second},
		interval:  MinInterval,
	}
}

// WithBaseURL points the client at another server, such as a mirror or a
// test server. A zero interval turns off the request spacing.
func (c *Client) WithBaseURL(base string, interval time.Duration) *Client {
	c.baseURL = strings.TrimRight(base, "/")
	c.interval = interval
	return c
}

// wait blocks until the client may send its next request.
func (c *Client) wait(ctx context.Context) error {
	c.mu.Lock()
	now := time.Now()
	at := c.next
	if at.Before(now) {
		at = now
	}
	c.next = at.Add(c.interval)
	c.mu.Unlock()
	if d := time.Until(at); d > 0 {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
	}
	return nil
}

// throttleRetries is how many times a refused request is retried, waiting
// longer each time, before the caller is told to back off.
const throttleRetries = 3

func (c *Client) get(ctx context.Context, path string, query url.Values, out any) error {
	if query == nil {
		query = url.Values{}
	}
	query.Set("fmt", "json")
	backoff := 2 * c.interval
	for attempt := 0; ; attempt++ {
		retryAfter, err := c.getOnce(ctx, path, query, out)
		retryable := errors.Is(err, ErrThrottled) || errors.Is(err, ErrUnavailable)
		if !retryable || attempt == throttleRetries || ctx.Err() != nil {
			return err
		}
		// MusicBrainz refuses bursts across all its clients as well as ours,
		// and resets connections under load, so either is usually over in a
		// second or two.
		wait := max(backoff, retryAfter)
		backoff *= 2
		c.mu.Lock()
		if next := time.Now().Add(wait); next.After(c.next) {
			c.next = next
		}
		c.mu.Unlock()
	}
}

// getOnce sends one request. A throttled request returns the wait the server
// asked for, if any.
func (c *Client) getOnce(ctx context.Context, path string, query url.Values, out any) (time.Duration, error) {
	if err := c.wait(ctx); err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/"+path+"?"+query.Encode(), nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, fmt.Errorf("%w: %s: %v", ErrUnavailable, path, err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return 0, ErrNotFound
	case resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusTooManyRequests:
		return retryAfter(resp.Header.Get("Retry-After")), ErrThrottled
	case resp.StatusCode >= 500:
		return 0, fmt.Errorf("%w: %s: HTTP %d", ErrUnavailable, path, resp.StatusCode)
	case resp.StatusCode != http.StatusOK:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return 0, fmt.Errorf("musicbrainz %s: HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		if ctx.Err() == nil && !isSyntaxError(err) {
			// The connection dropped mid-body.
			return 0, fmt.Errorf("%w: %s: %v", ErrUnavailable, path, err)
		}
		return 0, fmt.Errorf("musicbrainz %s: decoding response: %w", path, err)
	}
	return 0, nil
}

// retryAfter reads a Retry-After header in seconds, capped so one refusal
// cannot hold a request for long.
func retryAfter(header string) time.Duration {
	seconds, err := strconv.Atoi(strings.TrimSpace(header))
	if err != nil || seconds <= 0 {
		return 0
	}
	return min(time.Duration(seconds)*time.Second, 10*time.Second)
}

// Artist is the artist half of an artist credit.
type Artist struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	SortName string `json:"sort-name"`
}

// ArtistCredit is one name in a credit such as "Simon & Garfunkel" or
// "Calvin Harris feat. Rihanna". Name is the name as credited on the
// release, which can differ from the artist's own name.
type ArtistCredit struct {
	Name       string `json:"name"`
	JoinPhrase string `json:"joinphrase"`
	Artist     Artist `json:"artist"`
}

// Genre is a genre or folksonomy tag with its vote count.
type Genre struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// ReleaseGroup is an album, single or EP across all its releases.
type ReleaseGroup struct {
	ID               string   `json:"id"`
	Title            string   `json:"title"`
	PrimaryType      string   `json:"primary-type"`
	SecondaryTypes   []string `json:"secondary-types"`
	FirstReleaseDate string   `json:"first-release-date"`
	Disambiguation   string   `json:"disambiguation"`
	Score            int      `json:"score"`
	// Count is how many releases (editions) the group has, in search
	// results: a rough measure of how well known the album is.
	Count        int            `json:"count"`
	ArtistCredit []ArtistCredit `json:"artist-credit"`
	Genres       []Genre        `json:"genres"`
	Tags         []Genre        `json:"tags"`
}

// Year is the year of the group's first release, or 0.
func (g ReleaseGroup) Year() int {
	if len(g.FirstReleaseDate) < 4 {
		return 0
	}
	year := 0
	for _, r := range g.FirstReleaseDate[:4] {
		if r < '0' || r > '9' {
			return 0
		}
		year = year*10 + int(r-'0')
	}
	return year
}

// Credit is the artist credit as printed: names joined by their join
// phrases.
func (g ReleaseGroup) Credit() string {
	var b strings.Builder
	for _, c := range g.ArtistCredit {
		name := c.Name
		if name == "" {
			name = c.Artist.Name
		}
		b.WriteString(name)
		b.WriteString(c.JoinPhrase)
	}
	return strings.TrimSpace(b.String())
}

// SearchReleaseGroups runs a Lucene query against the release-group index
// (https://musicbrainz.org/doc/MusicBrainz_API/Search#Release_Group).
func (c *Client) SearchReleaseGroups(ctx context.Context, query string, limit int) ([]ReleaseGroup, error) {
	var out struct {
		ReleaseGroups []ReleaseGroup `json:"release-groups"`
	}
	q := url.Values{"query": {query}, "limit": {fmt.Sprint(limit)}}
	if err := c.get(ctx, "release-group", q, &out); err != nil {
		return nil, err
	}
	return out.ReleaseGroups, nil
}

// ArtistMatch is one artist search result.
type ArtistMatch struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	SortName       string `json:"sort-name"`
	Score          int    `json:"score"`
	Disambiguation string `json:"disambiguation"`
}

// SearchArtists searches the artist index by name.
func (c *Client) SearchArtists(ctx context.Context, name string, limit int) ([]ArtistMatch, error) {
	var out struct {
		Artists []ArtistMatch `json:"artists"`
	}
	q := url.Values{"query": {`artist:"` + strings.ReplaceAll(name, `"`, ``) + `"`}, "limit": {fmt.Sprint(limit)}}
	if err := c.get(ctx, "artist", q, &out); err != nil {
		return nil, err
	}
	return out.Artists, nil
}

// ArtistReleaseGroups lists an artist's albums and EPs, at most limit of them
// (https://musicbrainz.org/doc/MusicBrainz_API#Browse).
func (c *Client) ArtistReleaseGroups(ctx context.Context, artistID string, limit int) ([]ReleaseGroup, error) {
	var out struct {
		ReleaseGroups []ReleaseGroup `json:"release-groups"`
	}
	q := url.Values{
		"artist": {artistID},
		"type":   {"album|ep"},
		"inc":    {"artist-credits"},
		"limit":  {fmt.Sprint(limit)},
	}
	if err := c.get(ctx, "release-group", q, &out); err != nil {
		return nil, err
	}
	return out.ReleaseGroups, nil
}

// ReleaseGroup looks up one release group with its artist credit, genres
// and tags.
func (c *Client) ReleaseGroup(ctx context.Context, id string) (ReleaseGroup, error) {
	var out ReleaseGroup
	q := url.Values{"inc": {"artist-credits+genres+tags"}}
	if err := c.get(ctx, "release-group/"+url.PathEscape(id), q, &out); err != nil {
		return ReleaseGroup{}, err
	}
	return out, nil
}

// ReleaseGroupOfRelease returns the release group a release belongs to.
// Taggers such as MusicBrainz Picard write the release ID into files as
// MUSICBRAINZ_ALBUMID, so a pasted ID is as likely a release as a group.
func (c *Client) ReleaseGroupOfRelease(ctx context.Context, releaseID string) (string, error) {
	var out struct {
		ReleaseGroup struct {
			ID string `json:"id"`
		} `json:"release-group"`
	}
	q := url.Values{"inc": {"release-groups"}}
	if err := c.get(ctx, "release/"+url.PathEscape(releaseID), q, &out); err != nil {
		return "", err
	}
	if out.ReleaseGroup.ID == "" {
		return "", ErrNotFound
	}
	return out.ReleaseGroup.ID, nil
}

// isSyntaxError tells a malformed body from one cut off by the network.
func isSyntaxError(err error) bool {
	var syntax *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	return errors.As(err, &syntax) || errors.As(err, &typeErr)
}
