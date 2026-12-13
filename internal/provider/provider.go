// Package provider implements Silo's metadata_provider.v1 capability for
// music albums, backed by MusicBrainz.
//
// Silo treats each album folder in a music library as one item and asks the
// library's "music" metadata chain about it. Search receives the album title
// with the album artist appended ("Bridge over Troubled Water Simon &
// Garfunkel"), so the provider searches MusicBrainz release groups on both
// fields and keeps the groups whose title and credit together make up the
// query. A MusicBrainz link or ID pasted into the Match dialog is looked up
// directly; a release ID (what taggers write as MUSICBRAINZ_ALBUMID) resolves
// to its release group.
//
// Covers come from the Cover Art Archive. TheAudioDB, when enabled, adds the
// album's description, its label and the artist's fan art as a backdrop.
package provider

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/neilmc78/silo-plugin-audio-musicbrainz/internal/audiodb"
	"github.com/neilmc78/silo-plugin-audio-musicbrainz/internal/coverart"
	"github.com/neilmc78/silo-plugin-audio-musicbrainz/internal/musicbrainz"
)

// CapabilityID is the metadata_provider.v1 capability id in manifest.json.
// Silo stores the release group ID under this key.
const CapabilityID = "musicbrainz"

// ItemType is the content level this provider serves: an album in a music
// library.
const ItemType = "music"

// albumItemType is the catalog type of an album. Silo's manual match and
// refresh call a music library's sources with it rather than ItemType.
const albumItemType = "audiobook"

// servesItemType reports whether a request is about an album.
func servesItemType(itemType string) bool {
	return itemType == ItemType || itemType == albumItemType
}

// Global config key and fields. They must match manifest.json.
const (
	keyMusicBrainz = "musicbrainz"
	fieldAudioDB   = "audiodb"
	fieldAudioKey  = "audiodb_key"
)

const (
	searchLimit  = 25
	maxResults   = 5
	maxGenres    = 5
	cacheTTL     = 24 * time.Hour
	throttleWait = 30 * time.Second
)

var (
	mbidPattern = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	// A musicbrainz.org link names the entity before the ID.
	linkPattern = regexp.MustCompile(`(?i)musicbrainz\.org/(release-group|release)/([0-9a-f-]{36})`)
	// Bracketed edition notes such as "(Deluxe Edition)" or "[Remastered]".
	bracketPattern = regexp.MustCompile(`\s*[\(\[][^\)\]]*[\)\]]`)
)

// Config is the plugin's parsed configuration.
type Config struct {
	// AudioDB turns on TheAudioDB descriptions, labels and fan art.
	AudioDB bool
	// AudioDBKey is a TheAudioDB API key; empty uses the free v1 key.
	AudioDBKey string
}

// ParseConfig reads Configure entries. Missing values take their defaults;
// it fails only on values of the wrong type.
func ParseConfig(entries []*pluginv1.ConfigEntry) (Config, error) {
	cfg := Config{AudioDB: true}
	for _, entry := range entries {
		if entry.GetKey() != keyMusicBrainz {
			continue
		}
		values := entry.GetValue().AsMap()
		if raw, ok := values[fieldAudioDB]; ok && raw != nil {
			b, ok := raw.(bool)
			if !ok {
				return Config{}, fmt.Errorf("%s.%s must be a boolean", keyMusicBrainz, fieldAudioDB)
			}
			cfg.AudioDB = b
		}
		if raw, ok := values[fieldAudioKey]; ok && raw != nil {
			s, ok := raw.(string)
			if !ok {
				return Config{}, fmt.Errorf("%s.%s must be a string", keyMusicBrainz, fieldAudioKey)
			}
			cfg.AudioDBKey = strings.TrimSpace(s)
		}
	}
	return cfg, nil
}

// MusicBrainz is what the provider needs from the MusicBrainz client.
type MusicBrainz interface {
	SearchReleaseGroups(ctx context.Context, query string, limit int) ([]musicbrainz.ReleaseGroup, error)
	ReleaseGroup(ctx context.Context, id string) (musicbrainz.ReleaseGroup, error)
	ReleaseGroupOfRelease(ctx context.Context, releaseID string) (string, error)
	SearchArtists(ctx context.Context, name string, limit int) ([]musicbrainz.ArtistMatch, error)
	ArtistReleaseGroups(ctx context.Context, artistID string, limit int) ([]musicbrainz.ReleaseGroup, error)
}

// CoverArt is what the provider needs from the Cover Art Archive client.
type CoverArt interface {
	Front(ctx context.Context, releaseGroupID string) (coverart.Image, bool, error)
}

// AudioDB is what the provider needs from the TheAudioDB client.
type AudioDB interface {
	AlbumByReleaseGroup(ctx context.Context, mbid string) (audiodb.Album, bool, error)
	ArtistByMBID(ctx context.Context, mbid string) (audiodb.Artist, bool, error)
}

type cachedGroup struct {
	group musicbrainz.ReleaseGroup
	at    time.Time
}

// Provider serves MetadataProvider.
type Provider struct {
	pluginv1.UnimplementedMetadataProviderServer

	logger     *slog.Logger
	mb         MusicBrainz
	covers     CoverArt
	newAudioDB func(key string) AudioDB
	now        func() time.Time

	mu      sync.Mutex
	cfg     Config
	audioDB AudioDB
	groups  map[string]cachedGroup
}

var _ pluginv1.MetadataProviderServer = (*Provider)(nil)

// New returns a provider that calls the live services, identifying itself
// with userAgent.
func New(logger *slog.Logger, userAgent string) *Provider {
	return NewWithClients(logger, musicbrainz.New(userAgent), coverart.New(userAgent),
		func(key string) AudioDB { return audiodb.New(key) })
}

// NewWithClients returns a provider over the given clients. newAudioDB may be
// nil to leave TheAudioDB out.
func NewWithClients(logger *slog.Logger, mb MusicBrainz, covers CoverArt, newAudioDB func(key string) AudioDB) *Provider {
	if logger == nil {
		logger = slog.Default()
	}
	p := &Provider{
		logger:     logger,
		mb:         mb,
		covers:     covers,
		newAudioDB: newAudioDB,
		now:        time.Now,
		groups:     map[string]cachedGroup{},
	}
	p.applyConfig(Config{AudioDB: true})
	return p
}

// Configure applies the plugin's settings.
func (p *Provider) Configure(_ context.Context, entries []*pluginv1.ConfigEntry) error {
	cfg, err := ParseConfig(entries)
	if err != nil {
		return err
	}
	p.applyConfig(cfg)
	return nil
}

func (p *Provider) applyConfig(cfg Config) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cfg = cfg
	p.audioDB = nil
	if cfg.AudioDB && p.newAudioDB != nil {
		p.audioDB = p.newAudioDB(cfg.AudioDBKey)
	}
}

func (p *Provider) theAudioDB() AudioDB {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.audioDB
}

// providerError turns client errors into the gRPC status Silo expects: a
// throttled MusicBrainz becomes ResourceExhausted and an unreachable one
// Unavailable, both with a retry delay, so Silo retries the album later
// instead of failing it.
func providerError(err error) error {
	if errors.Is(err, musicbrainz.ErrUnavailable) {
		st, detailErr := status.New(codes.Unavailable, "musicbrainz unreachable: "+err.Error()).
			WithDetails(&errdetails.RetryInfo{RetryDelay: durationpb.New(throttleWait)})
		if detailErr != nil {
			return status.Error(codes.Unavailable, err.Error())
		}
		return st.Err()
	}
	if errors.Is(err, musicbrainz.ErrThrottled) {
		st, detailErr := status.New(codes.ResourceExhausted, "musicbrainz rate limit reached").
			WithDetails(&errdetails.RetryInfo{RetryDelay: durationpb.New(throttleWait)})
		if detailErr != nil {
			return status.Error(codes.ResourceExhausted, "musicbrainz rate limit reached")
		}
		return st.Err()
	}
	return err
}

// releaseGroup looks up a release group, caching it for a day: Silo fetches
// the same group for search admission, metadata and images in a row.
func (p *Provider) releaseGroup(ctx context.Context, id string) (musicbrainz.ReleaseGroup, error) {
	id = strings.ToLower(id)
	p.mu.Lock()
	if c, ok := p.groups[id]; ok && p.now().Sub(c.at) < cacheTTL {
		p.mu.Unlock()
		return c.group, nil
	}
	p.mu.Unlock()
	group, err := p.mb.ReleaseGroup(ctx, id)
	if err != nil {
		return musicbrainz.ReleaseGroup{}, err
	}
	p.mu.Lock()
	p.groups[id] = cachedGroup{group: group, at: p.now()}
	p.mu.Unlock()
	return group, nil
}

// lookupID resolves an ID that may name a release group or a release.
// kind is "release-group", "release" or "" when unknown.
func (p *Provider) lookupID(ctx context.Context, kind, id string) (musicbrainz.ReleaseGroup, bool, error) {
	if kind != "release" {
		group, err := p.releaseGroup(ctx, id)
		if err == nil {
			return group, true, nil
		}
		if !errors.Is(err, musicbrainz.ErrNotFound) || kind == "release-group" {
			return musicbrainz.ReleaseGroup{}, false, ignoreNotFound(err)
		}
	}
	groupID, err := p.mb.ReleaseGroupOfRelease(ctx, id)
	if err != nil {
		return musicbrainz.ReleaseGroup{}, false, ignoreNotFound(err)
	}
	group, err := p.releaseGroup(ctx, groupID)
	if err != nil {
		return musicbrainz.ReleaseGroup{}, false, ignoreNotFound(err)
	}
	return group, true, nil
}

func ignoreNotFound(err error) error {
	if errors.Is(err, musicbrainz.ErrNotFound) {
		return nil
	}
	return err
}

// QueryID finds a MusicBrainz ID in a search query: a musicbrainz.org link
// or a bare ID. kind is the entity the link names, or "" for a bare ID.
func QueryID(query string) (kind, id string) {
	if m := linkPattern.FindStringSubmatch(query); m != nil && mbidPattern.MatchString(m[2]) {
		return strings.ToLower(m[1]), strings.ToLower(m[2])
	}
	if m := mbidPattern.FindString(query); m != "" && strings.TrimSpace(query) == m {
		return "", strings.ToLower(m)
	}
	return "", ""
}

// Search answers a match search for an album.
func (p *Provider) Search(ctx context.Context, req *pluginv1.SearchMetadataRequest) (*pluginv1.SearchMetadataResponse, error) {
	resp := &pluginv1.SearchMetadataResponse{}
	if !servesItemType(req.GetItemType()) {
		return resp, nil
	}
	if stringMap(req.GetProviderIds())[discoverKey] == discoverAlbums {
		return p.discover(ctx, req)
	}
	kind, id := "release-group", stringMap(req.GetProviderIds())[CapabilityID]
	if !mbidPattern.MatchString(id) {
		kind, id = QueryID(req.GetQuery())
	}
	if id != "" {
		group, ok, err := p.lookupID(ctx, kind, id)
		if err != nil {
			return nil, providerError(err)
		}
		if ok {
			resp.Results = append(resp.Results, searchResult(group, req.GetItemType()))
		}
		return resp, nil
	}

	query := strings.TrimSpace(req.GetQuery())
	lucene := LuceneQuery(query)
	if lucene == "" {
		return resp, nil
	}
	groups, err := p.mb.SearchReleaseGroups(ctx, lucene, searchLimit)
	if err != nil {
		return nil, providerError(err)
	}
	ranked := RankGroups(query, int(req.GetYear()), groups, maxResults)
	if len(ranked) == 0 && req.GetItemType() == albumItemType {
		// A search typed into the Match dialog need not be "album artist":
		// show MusicBrainz's own best results. Silo checks any it picks
		// automatically against the album, so this is for people to judge.
		ranked = groups[:min(len(groups), maxResults)]
	}
	for _, group := range ranked {
		resp.Results = append(resp.Results, searchResult(group, req.GetItemType()))
	}
	return resp, nil
}

func searchResult(group musicbrainz.ReleaseGroup, itemType string) *pluginv1.ProviderSearchResult {
	return &pluginv1.ProviderSearchResult{
		ProviderId:  group.ID,
		ItemType:    itemType,
		Title:       plainPunctuation(group.Title),
		Year:        int32(group.Year()),
		Overview:    plainPunctuation(describe(group)),
		ProviderIds: providerIDs(group.ID),
		// The archive redirects to the image; a group without a cover
		// shows no thumbnail in the Match dialog.
		ImageUrl: coverart.DefaultBaseURL + "/release-group/" + group.ID + "/front-250",
	}
}

// describe is the one-line summary shown in the Match dialog: credit, type
// and disambiguation, such as "Simon & Garfunkel · Album".
func describe(group musicbrainz.ReleaseGroup) string {
	parts := []string{group.Credit()}
	kind := group.PrimaryType
	if len(group.SecondaryTypes) > 0 {
		kind = strings.TrimSpace(kind + " (" + strings.Join(group.SecondaryTypes, ", ") + ")")
	}
	parts = append(parts, kind, group.Disambiguation)
	var out []string
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return strings.Join(out, " · ")
}

// GetMetadata loads an album matched through this provider.
func (p *Provider) GetMetadata(ctx context.Context, req *pluginv1.GetMetadataRequest) (*pluginv1.GetMetadataResponse, error) {
	if !servesItemType(req.GetItemType()) {
		return &pluginv1.GetMetadataResponse{}, nil
	}
	id := requestedID(req.GetProviderId(), req.GetProviderIds())
	if id == "" {
		return &pluginv1.GetMetadataResponse{}, nil
	}
	group, err := p.releaseGroup(ctx, id)
	if errors.Is(err, musicbrainz.ErrNotFound) {
		return &pluginv1.GetMetadataResponse{}, nil
	}
	if err != nil {
		return nil, providerError(err)
	}
	item := albumItem(group)
	item.ItemType = req.GetItemType()
	if cover, ok, err := p.covers.Front(ctx, group.ID); err != nil {
		p.logger.WarnContext(ctx, "cover art lookup failed", "release_group", group.ID, "error", err)
	} else if ok {
		item.PosterPath = cover.URL
	}
	if adb := p.theAudioDB(); adb != nil {
		p.addAudioDB(ctx, adb, group, item)
	}
	return &pluginv1.GetMetadataResponse{Item: item}, nil
}

// addAudioDB fills the description, label and backdrop from TheAudioDB. Its
// failures cost the extras only, never the match.
func (p *Provider) addAudioDB(ctx context.Context, adb AudioDB, group musicbrainz.ReleaseGroup, item *pluginv1.MetadataItem) {
	if album, ok, err := adb.AlbumByReleaseGroup(ctx, group.ID); err != nil {
		p.logger.WarnContext(ctx, "theaudiodb album lookup failed", "release_group", group.ID, "error", err)
	} else if ok {
		item.Overview = strings.TrimSpace(album.Description)
		if label := strings.TrimSpace(album.Label); label != "" {
			item.Studios = []string{label}
		}
	}
	if fanart := p.artistFanart(ctx, adb, group); fanart != "" {
		item.BackdropPath = fanart
	}
}

func (p *Provider) artistFanart(ctx context.Context, adb AudioDB, group musicbrainz.ReleaseGroup) string {
	for _, credit := range group.ArtistCredit {
		if credit.Artist.ID == "" {
			continue
		}
		artist, ok, err := adb.ArtistByMBID(ctx, credit.Artist.ID)
		if err != nil {
			p.logger.WarnContext(ctx, "theaudiodb artist lookup failed", "artist", credit.Artist.ID, "error", err)
			return ""
		}
		if ok && artist.Fanart != "" {
			return artist.Fanart
		}
	}
	return ""
}

// GetImages offers the album cover as poster and the artist's fan art as
// backdrop.
func (p *Provider) GetImages(ctx context.Context, req *pluginv1.GetImagesRequest) (*pluginv1.GetImagesResponse, error) {
	resp := &pluginv1.GetImagesResponse{}
	if !servesItemType(req.GetItemType()) || req.SeasonNumber != nil {
		return resp, nil
	}
	id := requestedID(req.GetProviderId(), req.GetProviderIds())
	if id == "" {
		return resp, nil
	}
	cover, ok, err := p.covers.Front(ctx, id)
	if err != nil {
		return nil, err
	}
	if ok {
		resp.Images = append(resp.Images, &pluginv1.ImageRecord{Kind: "poster", Url: cover.URL})
	}
	if adb := p.theAudioDB(); adb != nil {
		group, err := p.releaseGroup(ctx, id)
		if err != nil && !errors.Is(err, musicbrainz.ErrNotFound) {
			return nil, providerError(err)
		}
		if fanart := p.artistFanart(ctx, adb, group); fanart != "" {
			resp.Images = append(resp.Images, &pluginv1.ImageRecord{Kind: "backdrop", Url: fanart})
		}
	}
	return resp, nil
}

// albumItem is the metadata MusicBrainz itself gives for a release group.
func albumItem(group musicbrainz.ReleaseGroup) *pluginv1.MetadataItem {
	item := &pluginv1.MetadataItem{
		ProviderId:  group.ID,
		ItemType:    ItemType,
		Title:       plainPunctuation(group.Title),
		Year:        int32(group.Year()),
		ProviderIds: providerIDs(group.ID),
		Genres:      Genres(group),
	}
	if len(group.FirstReleaseDate) == len("2006-01-02") {
		item.ReleaseDate = group.FirstReleaseDate
	}
	// Silo files album artists as the item's authors, under the artist's own
	// name: The Fat of the Land credits "Prodigy", but the album belongs with
	// the rest of The Prodigy's.
	for i, credit := range group.ArtistCredit {
		name := strings.TrimSpace(credit.Artist.Name)
		if name == "" {
			name = strings.TrimSpace(credit.Name)
		}
		if name == "" {
			continue
		}
		item.People = append(item.People, &pluginv1.PersonRecord{Name: plainPunctuation(name), Kind: "author", SortOrder: int32(i)})
	}
	return item
}

// typographic maps MusicBrainz's typographic punctuation to the plain
// characters tags use.
var typographic = strings.NewReplacer(
	"\u2018", "'", "\u2019", "'", "\u201B", "'", "\u2032", "'",
	"\u201C", `"`, "\u201D", `"`, "\u2033", `"`,
	"\u2010", "-", "\u2011", "-", "\u2012", "-", "\u2013", "-",
	"\u2026", "...",
)

// plainPunctuation spells names and titles as tags do. MusicBrainz writes
// "Guns N\u2019 Roses" where files say "Guns N' Roses"; Silo keys artists by
// name, so the curly form would split one artist into two.
func plainPunctuation(s string) string {
	return typographic.Replace(s)
}

// Genres returns the group's most-voted genres, falling back to its most
// voted tags when no genre has votes, title-cased.
func Genres(group musicbrainz.ReleaseGroup) []string {
	pick := func(list []musicbrainz.Genre) []string {
		sorted := slices.Clone(list)
		slices.SortStableFunc(sorted, func(a, b musicbrainz.Genre) int { return b.Count - a.Count })
		var out []string
		for _, g := range sorted {
			if g.Count <= 0 || strings.TrimSpace(g.Name) == "" {
				continue
			}
			out = append(out, titleCase(g.Name))
			if len(out) == maxGenres {
				break
			}
		}
		return out
	}
	if out := pick(group.Genres); len(out) > 0 {
		return out
	}
	return pick(group.Tags)
}

func titleCase(s string) string {
	words := strings.Fields(s)
	for i, w := range words {
		r := []rune(w)
		r[0] = unicode.ToUpper(r[0])
		words[i] = string(r)
	}
	return strings.Join(words, " ")
}

// requestedID is the release group ID of a GetMetadata or GetImages request.
func requestedID(providerID string, ids *structpb.Struct) string {
	if providerID == "" {
		providerID = stringMap(ids)[CapabilityID]
	}
	providerID = strings.ToLower(strings.TrimSpace(providerID))
	if !mbidPattern.MatchString(providerID) || len(providerID) != 36 {
		return ""
	}
	return providerID
}

func providerIDs(id string) *structpb.Struct {
	s, _ := structpb.NewStruct(map[string]any{CapabilityID: id})
	return s
}

func stringMap(s *structpb.Struct) map[string]string {
	out := map[string]string{}
	for k, v := range s.AsMap() {
		if text, ok := v.(string); ok {
			out[k] = text
		}
	}
	return out
}
