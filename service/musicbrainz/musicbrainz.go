package musicbrainz

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/time/rate"

	"github.com/teal-fm/piper/db"
	"github.com/teal-fm/piper/models"
)

// ArtistCredit API Types
type ArtistCredit struct {
	Artist struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		SortName string `json:"sort-name,omitempty"`
	} `json:"artist"`
	Joinphrase string `json:"joinphrase,omitempty"`
	Name       string `json:"name"`
}

type ReleaseGroup struct {
	ID             string   `json:"id"`
	Title          string   `json:"title"`
	PrimaryType    string   `json:"primary-type,omitempty"`
	SecondaryTypes []string `json:"secondary-types,omitempty"`
}

type Release struct {
	ID             string        `json:"id"`
	Title          string        `json:"title"`
	Status         string        `json:"status,omitempty"`
	Date           string        `json:"date,omitempty"` // YYYY-MM-DD, YYYY-MM, or YYYY
	Country        string        `json:"country,omitempty"`
	Disambiguation string        `json:"disambiguation,omitempty"`
	TrackCount     int           `json:"track-count,omitempty"`
	ReleaseGroup   *ReleaseGroup `json:"release-group,omitempty"`
}

type Recording struct {
	ID             string         `json:"id"`
	Title          string         `json:"title"`
	Disambiguation string         `json:"disambiguation,omitempty"`
	Video          bool           `json:"video,omitempty"`
	Score          int            `json:"score,omitempty"`
	Length         int            `json:"length,omitempty"` // milliseconds
	ISRCs          []string       `json:"isrcs,omitempty"`
	ArtistCredit   []ArtistCredit `json:"artist-credit,omitempty"`
	Releases       []Release      `json:"releases,omitempty"`
}

type SearchResponse struct {
	Created    time.Time   `json:"created"`
	Count      int         `json:"count"`
	Offset     int         `json:"offset"`
	Recordings []Recording `json:"recordings"`
}

type ArtistAlias struct {
	Name string `json:"name"`
}

type ArtistSearchResult struct {
	ID      string        `json:"id"`
	Name    string        `json:"name"`
	Score   int           `json:"score,omitempty"`
	Aliases []ArtistAlias `json:"aliases,omitempty"`
}

type ArtistSearchResponse struct {
	Artists []ArtistSearchResult `json:"artists"`
}

type SearchParams struct {
	Track    string
	Artist   string
	ArtistID string
	Release  string
	ISRC     string
	RawTrack bool
}

// maxSearchCacheEntries caps the search cache size.
const maxSearchCacheEntries = 1000

const maxRetryAttempts = 3

// cacheEntry holds the cached data and its expiration time.
type cacheEntry struct {
	recordings []Recording
	expiresAt  time.Time
}

type artistCacheEntry struct {
	mbid      string
	expiresAt time.Time
}

type Service struct {
	db             *db.DB
	httpClient     *http.Client
	limiter        *rate.Limiter
	deezerLimiter  *rate.Limiter
	searchCache    map[string]cacheEntry       // In-memory cache for search results
	artistCache    map[string]artistCacheEntry // In-memory cache for artist MBIDs
	cacheMutex     sync.RWMutex                // Mutex to protect the caches
	cacheTTL       time.Duration               // Time-to-live for cache entries
	retryBackoff   time.Duration               // Base backoff between retries
	hydrateTimeout time.Duration               // Overall per-track HydrateTrack timeout
	cleaner        MetadataCleaner
	logger         *log.Logger
}

// NewMusicBrainzService creates a new service instance with rate limiting and caching.
func NewMusicBrainzService(db *db.DB) *Service {
	// MusicBrainz allows 1 request per second; use a slight margin to reduce 503s.
	limiter := rate.NewLimiter(rate.Every(1100*time.Millisecond), 1)
	// Set a default cache TTL (e.g., 1 hour)
	defaultCacheTTL := 1 * time.Hour
	logger := log.New(os.Stdout, "musicbrainz: ", log.LstdFlags|log.Lmsgprefix)
	return &Service{
		db: db,
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
		limiter:        limiter,
		deezerLimiter:  rate.NewLimiter(rate.Every(150*time.Millisecond), 2),
		searchCache:    make(map[string]cacheEntry),
		artistCache:    make(map[string]artistCacheEntry),
		cacheTTL:       defaultCacheTTL,
		retryBackoff:   1 * time.Second,
		hydrateTimeout: 45 * time.Second,
		cleaner:        *NewMetadataCleaner("Latin"),
		logger:         logger,
	}
}

func generateCacheKey(params SearchParams) string {
	key := fmt.Sprintf("track=%s&artist=%s&release=%s&isrc=%s",
		url.QueryEscape(params.Track),
		url.QueryEscape(params.Artist),
		url.QueryEscape(params.Release),
		url.QueryEscape(params.ISRC))
	if params.ArtistID != "" {
		key += "&arid=" + url.QueryEscape(params.ArtistID)
	}
	if params.RawTrack {
		key += "&raw=1"
	}
	return key
}

func escapeLuceneQuoted(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, `"`, `\"`)
}

func buildSearchQuery(params SearchParams) string {
	var queryParts []string
	if params.ISRC != "" {
		queryParts = append(queryParts, fmt.Sprintf(`isrc:"%s"`, escapeLuceneQuoted(params.ISRC)))
	}
	if params.Track != "" {
		queryParts = append(queryParts, fmt.Sprintf(`recording:"%s"`, escapeLuceneQuoted(params.Track)))
	}
	if params.ArtistID != "" {
		queryParts = append(queryParts, fmt.Sprintf("arid:%s", params.ArtistID))
	} else if params.Artist != "" {
		queryParts = append(queryParts, fmt.Sprintf(`artist:"%s"`, escapeLuceneQuoted(params.Artist)))
	}
	if params.Release != "" {
		queryParts = append(queryParts, fmt.Sprintf(`release:"%s"`, escapeLuceneQuoted(params.Release)))
	}
	return strings.Join(queryParts, " AND ")
}

func buildSearchEndpoint(query string) string {
	return fmt.Sprintf("https://musicbrainz.org/ws/2/recording?query=%s&fmt=json&inc=artists+releases+isrcs", url.QueryEscape(query))
}

func buildArtistSearchEndpoint(artistName string) string {
	escaped := escapeLuceneQuoted(artistName)
	query := fmt.Sprintf(`artist:"%s" OR alias:"%s"`, escaped, escaped)
	return fmt.Sprintf("https://musicbrainz.org/ws/2/artist?query=%s&fmt=json&limit=5", url.QueryEscape(query))
}

func (s *Service) getCacheEntry(cacheKey string) ([]Recording, bool) {
	s.cacheMutex.RLock()
	entry, found := s.searchCache[cacheKey]
	s.cacheMutex.RUnlock()
	if !found {
		return nil, false
	}
	if time.Now().UTC().Before(entry.expiresAt) {
		return entry.recordings, true
	}
	// Entry is expired; delete it under a write lock.
	s.cacheMutex.Lock()
	if entry, found := s.searchCache[cacheKey]; found && !time.Now().UTC().Before(entry.expiresAt) {
		delete(s.searchCache, cacheKey)
	}
	s.cacheMutex.Unlock()
	return nil, false
}

func (s *Service) setCacheEntry(cacheKey string, recordings []Recording) {
	now := time.Now().UTC()
	s.cacheMutex.Lock()
	defer s.cacheMutex.Unlock()
	// Opportunistically sweep expired entries so the cache doesn't grow unbounded.
	for key, entry := range s.searchCache {
		if !now.Before(entry.expiresAt) {
			delete(s.searchCache, key)
		}
	}
	// Cap the cache size by evicting the entry closest to expiry.
	if len(s.searchCache) >= maxSearchCacheEntries {
		var oldestKey string
		var oldestExpiry time.Time
		for key, entry := range s.searchCache {
			if oldestKey == "" || entry.expiresAt.Before(oldestExpiry) {
				oldestKey = key
				oldestExpiry = entry.expiresAt
			}
		}
		delete(s.searchCache, oldestKey)
	}
	s.searchCache[cacheKey] = cacheEntry{
		recordings: recordings,
		expiresAt:  now.Add(s.cacheTTL),
	}
}

func (s *Service) getArtistCacheEntry(cacheKey string) (string, bool) {
	s.cacheMutex.RLock()
	entry, found := s.artistCache[cacheKey]
	s.cacheMutex.RUnlock()
	if !found {
		return "", false
	}
	if time.Now().UTC().Before(entry.expiresAt) {
		return entry.mbid, true
	}
	s.cacheMutex.Lock()
	if entry, found := s.artistCache[cacheKey]; found && !time.Now().UTC().Before(entry.expiresAt) {
		delete(s.artistCache, cacheKey)
	}
	s.cacheMutex.Unlock()
	return "", false
}

func (s *Service) setArtistCacheEntry(cacheKey, mbid string) {
	now := time.Now().UTC()
	s.cacheMutex.Lock()
	defer s.cacheMutex.Unlock()
	for key, entry := range s.artistCache {
		if !now.Before(entry.expiresAt) {
			delete(s.artistCache, key)
		}
	}
	if len(s.artistCache) >= maxSearchCacheEntries {
		var oldestKey string
		var oldestExpiry time.Time
		for key, entry := range s.artistCache {
			if oldestKey == "" || entry.expiresAt.Before(oldestExpiry) {
				oldestKey = key
				oldestExpiry = entry.expiresAt
			}
		}
		delete(s.artistCache, oldestKey)
	}
	s.artistCache[cacheKey] = artistCacheEntry{
		mbid:      mbid,
		expiresAt: now.Add(s.cacheTTL),
	}
}

func executeRequest(ctx context.Context, client *http.Client, endpoint string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("User-Agent", "piper/0.0.1 ( https://github.com/teal-fm/piper )")

	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("context error during request execution: %w", ctx.Err())
		}
		return nil, fmt.Errorf("failed to execute request to %s: %w", endpoint, err)
	}
	return resp, nil
}

func (s *Service) retryDelay(retryAfter string, attempt int) time.Duration {
	if retryAfter != "" {
		if secs, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil && secs > 0 {
			d := time.Duration(secs) * time.Second
			if d > 10*time.Second {
				return 10 * time.Second
			}
			return d
		}
	}
	return s.retryBackoff * time.Duration(1<<attempt)
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (s *Service) doRequestWithRetry(ctx context.Context, endpoint string) (*http.Response, error) {
	var lastErr error
	for attempt := range maxRetryAttempts {
		if err := s.limiter.Wait(ctx); err != nil {
			return nil, fmt.Errorf("rate limiter error: %w", err)
		}

		resp, err := executeRequest(ctx, s.httpClient, endpoint)
		if err == nil {
			if resp.StatusCode != http.StatusServiceUnavailable && resp.StatusCode != http.StatusTooManyRequests {
				return resp, nil
			}
			if attempt == maxRetryAttempts-1 {
				return resp, nil
			}
			wait := s.retryDelay(resp.Header.Get("Retry-After"), attempt)
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if err := sleepWithContext(ctx, wait); err != nil {
				return nil, err
			}
			continue
		}

		if ctx.Err() != nil {
			return nil, err
		}
		lastErr = err
		if attempt == maxRetryAttempts-1 {
			return nil, lastErr
		}
		if err := sleepWithContext(ctx, s.retryDelay("", attempt)); err != nil {
			return nil, err
		}
	}
	return nil, lastErr
}

func decodeResponse(resp *http.Response, endpoint string) (SearchResponse, error) {
	var result SearchResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return result, fmt.Errorf("failed to decode response from %s: %w", endpoint, err)
	}
	return result, nil
}

// RecordingMetadata looks up a known recording without fuzzy matching it to
// another version. It shares the search client's cache and rate limit.
func (s *Service) RecordingMetadata(ctx context.Context, id string) (*Recording, error) {
	key := "recording:" + id
	if records, ok := s.getCacheEntry(key); ok && len(records) > 0 {
		return &records[0], nil
	}
	endpoint := "https://musicbrainz.org/ws/2/recording/" + url.PathEscape(id) + "?fmt=json&inc=isrcs"
	resp, err := s.doRequestWithRetry(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("recording lookup returned status %d", resp.StatusCode)
	}
	var recording Recording
	if err := json.NewDecoder(resp.Body).Decode(&recording); err != nil {
		return nil, err
	}
	s.setCacheEntry(key, []Recording{recording})
	return &recording, nil
}

// SearchArtistMBID resolves an artist name (including localized/romanized aliases)
// to a MusicBrainz artist MBID, caching both hits and misses.
func (s *Service) SearchArtistMBID(ctx context.Context, artistName string) (string, error) {
	ids, err := s.SearchArtistMBIDs(ctx, artistName)
	if err != nil || len(ids) == 0 {
		return "", err
	}
	return ids[0], nil
}

func (s *Service) fetchArtistMBIDs(ctx context.Context, queryName string) ([]string, error) {
	endpoint := buildArtistSearchEndpoint(queryName)
	resp, err := s.doRequestWithRetry(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("MusicBrainz artist search to %s returned status %d", endpoint, resp.StatusCode)
	}

	var result ArtistSearchResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode artist search response from %s: %w", endpoint, err)
	}

	return selectBestArtistMBIDs(result.Artists, queryName, 3), nil
}

// SearchArtistMBIDs resolves an artist name (including localized/romanized aliases)
// to up to 3 top matching MusicBrainz artist MBIDs, caching both hits and misses.
func (s *Service) SearchArtistMBIDs(ctx context.Context, artistName string) ([]string, error) {
	rawName := strings.TrimSpace(s.cleaner.StripArtistTopicSuffix(artistName))
	if rawName == "" {
		return nil, nil
	}

	cacheKey := "arids:" + strings.ToLower(rawName)
	if cached, found := s.getArtistCacheEntry(cacheKey); found {
		if cached == "" {
			return nil, nil
		}
		return strings.Split(cached, ","), nil
	}

	ids, err := s.fetchArtistMBIDs(ctx, rawName)
	if err != nil {
		return nil, err
	}
	cleaned, _ := s.cleaner.CleanArtist(rawName)
	if len(ids) == 0 && ctx.Err() == nil && cleaned != "" && !strings.EqualFold(cleaned, rawName) {
		if cleanIDs, cleanErr := s.fetchArtistMBIDs(ctx, cleaned); cleanErr == nil {
			ids = cleanIDs
		}
	}
	if len(ids) == 0 && ctx.Err() == nil {
		target := cmp.Or(cleaned, rawName)
		if parts := strings.Fields(target); len(parts) == 2 {
			reversed := parts[1] + " " + parts[0]
			if revIDs, revErr := s.fetchArtistMBIDs(ctx, reversed); revErr == nil {
				ids = revIDs
			}
		}
	}

	s.setArtistCacheEntry(cacheKey, strings.Join(ids, ","))
	return ids, nil
}

func selectBestArtistMBID(artists []ArtistSearchResult, queryName string) string {
	ids := selectBestArtistMBIDs(artists, queryName, 1)
	if len(ids) == 0 {
		return ""
	}
	return ids[0]
}

func selectBestArtistMBIDs(artists []ArtistSearchResult, queryName string, maxResults int) []string {
	if maxResults <= 0 {
		return nil
	}
	queryLower := strings.ToLower(strings.TrimSpace(queryName))
	type candidate struct {
		id    string
		score int
		exact bool
	}
	var cands []candidate

	for _, a := range artists {
		if a.ID == "" || (a.Score > 0 && a.Score < 90) {
			continue
		}
		score := a.Score
		if score == 0 {
			score = 100
		}
		exact := strings.ToLower(strings.TrimSpace(a.Name)) == queryLower
		if !exact {
			for _, alias := range a.Aliases {
				if strings.ToLower(strings.TrimSpace(alias.Name)) == queryLower {
					exact = true
					break
				}
			}
		}
		cands = append(cands, candidate{id: a.ID, score: score, exact: exact})
	}

	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].exact != cands[j].exact {
			return cands[i].exact
		}
		return cands[i].score > cands[j].score
	})

	out := make([]string, 0, min(maxResults, len(cands)))
	for _, c := range cands {
		if slices.Contains(out, c.id) {
			continue
		}
		out = append(out, c.id)
		if len(out) >= maxResults {
			break
		}
	}
	return out
}

func (s *Service) SearchMusicBrainz(ctx context.Context, params SearchParams) ([]Recording, error) {
	if params.Track == "" && params.Artist == "" && params.ArtistID == "" && params.Release == "" && params.ISRC == "" {
		return nil, fmt.Errorf("at least one search parameter (Track, Artist, ArtistID, Release, ISRC) must be provided")
	}

	if params.RawTrack {
		params.Track = strings.TrimSpace(params.Track)
	} else {
		params.Track, _ = s.cleaner.CleanRecording(params.Track)
	}
	params.Artist, _ = s.cleaner.CleanArtist(params.Artist)
	params.Release, _ = s.cleaner.CleanRelease(params.Release)

	cacheKey := generateCacheKey(params)

	if recordings, found := s.getCacheEntry(cacheKey); found {
		s.logger.Printf("Cache hit for MusicBrainz search: key=%s", cacheKey)
		return recordings, nil
	}

	s.logger.Printf("Cache miss for MusicBrainz search: key=%s", cacheKey)

	query := buildSearchQuery(params)
	endpoint := buildSearchEndpoint(query)

	resp, err := s.doRequestWithRetry(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("MusicBrainz API request to %s returned status %d", endpoint, resp.StatusCode)
	}

	result, err := decodeResponse(resp, endpoint)
	if err != nil {
		return nil, err
	}

	s.setCacheEntry(cacheKey, result.Recordings)
	s.logger.Printf("Cached MusicBrainz search result for key=%s, TTL=%s", cacheKey, s.cacheTTL)

	return result.Recordings, nil
}

// isOfficialAlbum checks if a release is an official album (not a compilation, EP, promo, etc.)
func isOfficialAlbum(r *Release) bool {
	// Must be Official status (not Promotion, Bootleg, etc.)
	if r.Status != "" && r.Status != "Official" {
		return false
	}
	// Check release group type if available
	if r.ReleaseGroup != nil {
		// Must be an Album
		if r.ReleaseGroup.PrimaryType != "Album" {
			return false
		}
		// Must not be a compilation, soundtrack, etc.
		if len(r.ReleaseGroup.SecondaryTypes) > 0 {
			return false
		}
	}
	return true
}

var (
	unwantedVariantRegexp  = regexp.MustCompile(`(?i)\b(demo|live|instrumental|karaoke|music video|acoustic|remix|remixed|extended|rehearsal|rehearsals|radio edit|outtake|dj[\s\-‐–]?mix|drumless|sped[\s\-]?up|slowed|taylor'?s version|re-?recorded|rerecorded)\b`)
	untitledSubtitleRegexp = regexp.MustCompile(`(?i)^untitled(?:\s*#?\d+)?\s*\(([^)]+)\)$`)
	liveWordRegexp         = regexp.MustCompile(`(?i)\blive\b`)
	videoWordRegexp        = regexp.MustCompile(`(?i)\bvideo\b`)
)

var genericAlbumNames = map[string]struct{}{
	"greatest hits":   {},
	"best of":         {},
	"single":          {},
	"live":            {},
	"compilation":     {},
	"various artists": {},
	"untitled":        {},
	"ep":              {},
	"ost":             {},
	"soundtrack":      {},
	"demo":            {},
	"demos":           {},
	"b-sides":         {},
	"rarities":        {},
	"anthology":       {},
	"collection":      {},
	"essentials":      {},
	"remixes":         {},
	"hits":            {},
	"vol":             {},
	"volume":          {},
}

func isGenericAlbumName(album string) bool {
	norm := strings.ToLower(strings.TrimSpace(album))
	if norm == "" {
		return true
	}
	alnum := 0
	for _, r := range norm {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || (r > 127 && unicode.IsLetter(r)) {
			alnum++
		}
	}
	if alnum < 4 {
		return true
	}
	_, ok := genericAlbumNames[norm]
	return ok
}

func normalizeTitleForMatch(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= 0xFF01 && r <= 0xFF5E:
			b.WriteRune(r - 0xFEE0)
		case r == '\u3000':
			b.WriteByte(' ')
		case r == '’' || r == '‘':
			b.WriteByte('\'')
		case r == '“' || r == '”':
			b.WriteByte('"')
		case r == '『':
			b.WriteRune('「')
		case r == '』':
			b.WriteRune('」')
		default:
			b.WriteRune(r)
		}
	}
	return strings.ToLower(strings.Join(strings.Fields(b.String()), " "))
}

var albumPunctReplacer = strings.NewReplacer(
	":", " ",
	"-", " ",
	"–", " ",
	"—", " ",
	"/", " ",
	".", " ",
	",", " ",
	"!", " ",
	"?", " ",
	"・", " ",
)

func foldAlbumPunctuation(s string) string {
	return strings.Join(strings.Fields(albumPunctReplacer.Replace(s)), " ")
}

func matchesExpectedAlbum(releaseTitle, expectedNorm, cleanedExpectedNorm string, cleaner *MetadataCleaner) bool {
	relNorm := normalizeTitleForMatch(releaseTitle)
	if relNorm == "" {
		return false
	}
	cleanedRel := releaseTitle
	if cleaner != nil {
		cleanedRel, _ = cleaner.CleanRelease(releaseTitle)
	}
	cleanedRelNorm := normalizeTitleForMatch(cleanedRel)
	foldedRel := foldAlbumPunctuation(relNorm)
	foldedCleanedRel := foldAlbumPunctuation(cleanedRelNorm)

	for _, target := range []string{expectedNorm, cleanedExpectedNorm} {
		if target == "" {
			continue
		}
		if relNorm == target || cleanedRelNorm == target {
			return true
		}
		if foldedTarget := foldAlbumPunctuation(target); foldedTarget != "" &&
			(foldedRel == foldedTarget || foldedCleanedRel == foldedTarget) {
			return true
		}
		if isMostlyLatin(target) && hasPhoneticNonLatin(releaseTitle) {
			if matchTitlePhonetically(target, releaseTitle, cleaner) >= 0.80 {
				return true
			}
		} else if hasPhoneticNonLatin(target) && isMostlyLatin(releaseTitle) {
			if matchTitlePhonetically(releaseTitle, target, cleaner) >= 0.80 {
				return true
			}
		}
	}
	return false
}

func selectBestRecording(recordings []Recording, track models.Track, cleaner *MetadataCleaner) *Recording {
	if len(recordings) == 0 {
		return nil
	}

	inputNorm := normalizeTitleForMatch(track.Name)
	cleanedInput, _ := cleaner.CleanRecording(track.Name)
	cleanedInputNorm := normalizeTitleForMatch(cleanedInput)

	expectedAlbumNorm := normalizeTitleForMatch(track.Album)
	cleanedAlbum, _ := cleaner.CleanRelease(track.Album)
	cleanedAlbumNorm := normalizeTitleForMatch(cleanedAlbum)

	requestedVariants := unwantedVariantRegexp.FindAllString(inputNorm, -1)
	inputHasLive := liveWordRegexp.MatchString(inputNorm)
	inputHasVideo := videoWordRegexp.MatchString(inputNorm)

	inputArtists := make([]string, 0, len(track.Artist)*2)
	for _, a := range track.Artist {
		for _, part := range strings.Split(a.Name, ",") {
			if norm := normalizeTitleForMatch(part); norm != "" && !slices.Contains(inputArtists, norm) {
				inputArtists = append(inputArtists, norm)
			}
		}
		if cleaner != nil {
			if ca, changed := cleaner.CleanArtist(a.Name); changed {
				if norm := normalizeTitleForMatch(ca); norm != "" && !slices.Contains(inputArtists, norm) {
					inputArtists = append(inputArtists, norm)
				}
			}
		}
	}

	bestIdx := -1
	bestScore := 0

	for i := range recordings {
		r := &recordings[i]
		candNorm := normalizeTitleForMatch(r.Title)
		exactTitleMatch := candNorm != "" && (candNorm == inputNorm || (cleanedInputNorm != "" && candNorm == cleanedInputNorm))

		minScore := 75
		if exactTitleMatch {
			minScore = 60
		}
		if r.Score > 0 && r.Score < minScore {
			continue
		}

		score := r.Score
		if score == 0 {
			score = 100
		}

		if exactTitleMatch {
			score += 30
		}

		if len(inputArtists) > 0 {
			artistMatched := false
			for _, ac := range r.ArtistCredit {
				if slices.Contains(inputArtists, normalizeTitleForMatch(ac.Name)) ||
					slices.Contains(inputArtists, normalizeTitleForMatch(ac.Artist.Name)) {
					artistMatched = true
					break
				}
			}
			if artistMatched {
				score += 15
			}
		}

		if r.Video && !inputHasVideo {
			score -= 40
		}

		disambNorm := normalizeTitleForMatch(r.Disambiguation)
		if len(requestedVariants) > 0 {
			candVariants := unwantedVariantRegexp.FindAllString(candNorm+" "+disambNorm, -1)
			matchedVariant := false
			for _, rv := range requestedVariants {
				if slices.Contains(candVariants, rv) {
					matchedVariant = true
					break
				}
			}
			if matchedVariant {
				score += 25
			} else {
				score -= 15
			}
		} else if unwantedVariantRegexp.MatchString(candNorm) || unwantedVariantRegexp.MatchString(disambNorm) {
			score -= 30
		}

		releaseMatchBonus := 0
		hasOfficialAlbum := false
		hasOfficialRelease := false
		allBootlegOrLive := len(r.Releases) > 0
		for j := range r.Releases {
			rel := &r.Releases[j]
			officialAlbum := isOfficialAlbum(rel)
			if officialAlbum {
				hasOfficialAlbum = true
			}
			if rel.Status == "Official" {
				hasOfficialRelease = true
			}
			isLiveRelease := rel.ReleaseGroup != nil && slices.Contains(rel.ReleaseGroup.SecondaryTypes, "Live")
			if rel.Status != "Bootleg" && !isLiveRelease {
				allBootlegOrLive = false
			}

			if expectedAlbumNorm != "" && matchesExpectedAlbum(rel.Title, expectedAlbumNorm, cleanedAlbumNorm, cleaner) {
				if officialAlbum && releaseMatchBonus < 25 {
					releaseMatchBonus = 25
				} else if releaseMatchBonus < 15 {
					releaseMatchBonus = 15
				}
			}
		}
		score += releaseMatchBonus

		if hasOfficialAlbum {
			score += 15
		} else if hasOfficialRelease {
			score += 5
		} else if allBootlegOrLive && !inputHasLive {
			score -= 45
		}

		if len(r.ISRCs) > 0 {
			score += 15
		}
		if len(r.Releases) >= 20 {
			score += 15
		} else if len(r.Releases) >= 5 {
			score += 10
		}

		if track.DurationMs > 0 && r.Length > 0 {
			diff := track.DurationMs - int64(r.Length)
			if diff < 0 {
				diff = -diff
			}
			switch {
			case diff <= 3000:
				score += 20
			case diff <= 10000:
				score += 10
			case diff > 30000:
				score -= 25
			}
		}

		if bestIdx == -1 || score > bestScore {
			bestIdx = i
			bestScore = score
		}
	}

	if bestIdx == -1 {
		return nil
	}
	best := recordings[bestIdx]
	return &best
}

func isLowConfidenceRecording(r *Recording, track models.Track, cleaner *MetadataCleaner) bool {
	if r == nil {
		return false
	}

	inputNorm := normalizeTitleForMatch(track.Name)
	inputHasLive := liveWordRegexp.MatchString(inputNorm)
	inputHasVideo := videoWordRegexp.MatchString(inputNorm)
	requestedVariants := unwantedVariantRegexp.FindAllString(inputNorm, -1)

	if r.Video && !inputHasVideo {
		return true
	}
	if len(requestedVariants) == 0 && (unwantedVariantRegexp.MatchString(normalizeTitleForMatch(r.Title)) ||
		unwantedVariantRegexp.MatchString(normalizeTitleForMatch(r.Disambiguation))) {
		return true
	}
	if len(r.Releases) == 0 {
		return false
	}

	expectedNorm := normalizeTitleForMatch(track.Album)
	cleanedAlbum := track.Album
	if cleaner != nil {
		cleanedAlbum, _ = cleaner.CleanRelease(track.Album)
	}
	cleanedExpectedNorm := normalizeTitleForMatch(cleanedAlbum)

	allBootlegLiveOrMix := true
	allCompilationOnly := true
	matchesAlbum := false

	for i := range r.Releases {
		rel := &r.Releases[i]
		isBootlegOrPromo := rel.Status == "Bootleg" || rel.Status == "Promotion" || rel.Status == "Pseudo-Release"
		isLiveOrMix := (rel.ReleaseGroup != nil && (slices.Contains(rel.ReleaseGroup.SecondaryTypes, "Live") ||
			slices.Contains(rel.ReleaseGroup.SecondaryTypes, "DJ-mix") ||
			slices.Contains(rel.ReleaseGroup.SecondaryTypes, "Mixtape/Street"))) ||
			liveWordRegexp.MatchString(normalizeTitleForMatch(rel.Title))
		isCompilation := rel.ReleaseGroup != nil && (slices.Contains(rel.ReleaseGroup.SecondaryTypes, "Compilation") ||
			slices.Contains(rel.ReleaseGroup.SecondaryTypes, "DJ-mix") ||
			slices.Contains(rel.ReleaseGroup.SecondaryTypes, "Mixtape/Street"))

		if !isBootlegOrPromo && !isLiveOrMix {
			allBootlegLiveOrMix = false
		}
		if !isBootlegOrPromo && !isCompilation {
			allCompilationOnly = false
		}
		if expectedNorm != "" && matchesExpectedAlbum(rel.Title, expectedNorm, cleanedExpectedNorm, cleaner) {
			matchesAlbum = true
		}
	}

	if allBootlegLiveOrMix && !inputHasLive && !matchesAlbum {
		return true
	}
	if allCompilationOnly && !matchesAlbum {
		return true
	}
	if len(r.ISRCs) == 0 && expectedNorm != "" && !matchesAlbum && !hasPhoneticNonLatin(r.Title) {
		return true
	}
	return false
}

// GetBestRelease selects the 'best' release from a list based on specific criteria.
// expectedAlbum is the album name we're looking for (e.g., from the user's listening data).
func (s *Service) GetBestRelease(releases []Release, trackTitle string, expectedAlbum string) *Release {
	if len(releases) == 0 {
		return nil
	}
	if len(releases) == 1 {
		// Return a pointer to the single element
		r := releases[0]
		return &r
	}

	// Clone before sorting so concurrent HydrateTrack calls sharing cached
	// recordings never mutate the same backing slice.
	releases = slices.Clone(releases)

	// Sort releases: Prefer valid dates first, then sort by date, title, id.
	sort.SliceStable(releases, func(i, j int) bool {
		dateA := releases[i].Date
		dateB := releases[j].Date
		validDateA := len(dateA) >= 4 // Basic check for YYYY format or longer
		validDateB := len(dateB) >= 4

		// Put invalid/empty dates at the end
		if validDateA && !validDateB {
			return true
		}
		if !validDateA && validDateB {
			return false
		}
		// If both valid or both invalid, compare dates lexicographically
		if dateA != dateB {
			return dateA < dateB
		}
		// If dates are same, compare by title
		if releases[i].Title != releases[j].Title {
			return releases[i].Title < releases[j].Title
		}
		// If titles are same, compare by ID
		return releases[i].ID < releases[j].ID
	})

	// Normalize expected album for comparison
	expectedAlbumLower := normalizeTitleForMatch(expectedAlbum)
	cleanedAlbum, _ := s.cleaner.CleanRelease(expectedAlbum)
	cleanedAlbumLower := normalizeTitleForMatch(cleanedAlbum)

	// 1. If we have an expected album name, find an official album first,
	// falling back to any official release (e.g. an official Greatest Hits compilation) that matches it.
	if expectedAlbumLower != "" {
		for i := range releases {
			release := &releases[i]
			if matchesExpectedAlbum(release.Title, expectedAlbumLower, cleanedAlbumLower, &s.cleaner) && isOfficialAlbum(release) {
				return release
			}
		}
		for i := range releases {
			release := &releases[i]
			if matchesExpectedAlbum(release.Title, expectedAlbumLower, cleanedAlbumLower, &s.cleaner) && release.Status == "Official" {
				return release
			}
		}
	}

	// 2. Find oldest official album release where country is 'XW' or 'US' AND title is NOT track title,
	// preferring explicit Status == "Official" over untagged Status == "".
	for _, requireOfficialStatus := range []bool{true, false} {
		for i := range releases {
			release := &releases[i]
			if (release.Country == "XW" || release.Country == "US") && release.Title != trackTitle && isOfficialAlbum(release) &&
				(!requireOfficialStatus || release.Status == "Official") {
				return release
			}
		}
	}

	// 3. Find oldest official album release where title is NOT track title,
	// preferring explicit Status == "Official" over untagged Status == "".
	for _, requireOfficialStatus := range []bool{true, false} {
		for i := range releases {
			release := &releases[i]
			if release.Title != trackTitle && isOfficialAlbum(release) &&
				(!requireOfficialStatus || release.Status == "Official") {
				return release
			}
		}
	}

	// 4. Find oldest official release (any type) where title is NOT track title
	for i := range releases {
		release := &releases[i]
		if release.Title != trackTitle && release.Status == "Official" {
			return release
		}
	}

	// 5. Find any release where title is NOT track title
	for i := range releases {
		release := &releases[i]
		if release.Title != trackTitle {
			return release
		}
	}

	// 6. If none found, return the oldest release overall (which is the first one after sorting)
	s.logger.Printf("Could not find a suitable release for '%s', picking oldest: '%s' (%s)", trackTitle, releases[0].Title, releases[0].ID)
	r := releases[0]
	return &r
}

func isYouTubeHostOrName(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return false
	}
	if s == "youtube" || s == "youtube music" || s == "youtubemusic" {
		return true
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "youtube.com" || strings.HasSuffix(host, ".youtube.com") || host == "youtu.be"
}

func isYouTubeSource(track models.Track) bool {
	return isYouTubeHostOrName(track.ServiceBaseUrl) || isYouTubeHostOrName(track.URL)
}

func HydrateTrack(mb *Service, track models.Track) (*models.Track, error) {
	timeout := mb.hydrateTimeout
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	artistArray := make([]string, len(track.Artist))
	for i, a := range track.Artist {
		artistArray[i] = a.Name
	}
	joinedArtists := strings.Join(artistArray, ", ")

	displayTitle := track.Name
	if isYouTubeSource(track) {
		if stripped, ok := mb.cleaner.StripTrailingRomanization(track.Name); ok {
			displayTitle = stripped
		}
	}
	rankTrack := track
	rankTrack.Name = displayTitle

	var bestResult *Recording
	var fallbackResult *Recording
	var lastErr error
	var arids []string
	var artistLookedUp bool

	acceptCandidate := func(candidate *Recording, checkTrack models.Track, hydrate bool) {
		if hydrate && len(candidate.Releases) == 0 {
			if fullRec, lookupErr := mb.LookupRecordingByID(ctx, candidate.ID); lookupErr == nil && fullRec != nil {
				candidate = fullRec
			}
		}
		lastErr = nil
		if isLowConfidenceRecording(candidate, checkTrack, &mb.cleaner) {
			if fallbackResult == nil {
				fallbackResult = candidate
			}
			return
		}
		bestResult = candidate
	}

	searchTiers2To4 := func(title string) {
		currentRankTrack := track
		currentRankTrack.Name = title

		cleanedTitle, _ := mb.cleaner.CleanRecording(title)
		hasExplicitVariant := unwantedVariantRegexp.MatchString(normalizeTitleForMatch(title)) &&
			normalizeTitleForMatch(cleanedTitle) != normalizeTitleForMatch(title)

		runOne := func(params SearchParams) {
			if ctx.Err() != nil {
				return
			}
			res, err := mb.SearchMusicBrainz(ctx, params)
			if err != nil {
				lastErr = err
				mb.logger.Printf("MusicBrainz search failed (%+v): %v", params, err)
				return
			}
			lastErr = nil
			if candidate := selectBestRecording(res, currentRankTrack, &mb.cleaner); candidate != nil {
				acceptCandidate(candidate, currentRankTrack, false)
			}
		}

		trySearch := func(params SearchParams) {
			if ctx.Err() != nil {
				return
			}
			if hasExplicitVariant && params.Track != "" {
				rawParams := params
				rawParams.RawTrack = true
				runOne(rawParams)
				if bestResult != nil || ctx.Err() != nil {
					return
				}
			}
			runOne(params)
		}

		// Tier 2: full search query with track, artist, and release.
		trySearch(SearchParams{
			Track:   title,
			Artist:  joinedArtists,
			Release: track.Album,
		})

		// Tier 3: retry without release when album metadata differs (e.g. Deluxe/Remastered/compilation).
		if bestResult == nil && ctx.Err() == nil && track.Album != "" {
			trySearch(SearchParams{
				Track:  title,
				Artist: joinedArtists,
			})
		}

		// Tier 4: resolve artist MBID(s) via alias lookup and search by arid.
		if bestResult == nil && ctx.Err() == nil && len(artistArray) > 0 && strings.TrimSpace(artistArray[0]) != "" {
			if !artistLookedUp {
				resolvedIDs, err := mb.SearchArtistMBIDs(ctx, artistArray[0])
				if err != nil {
					lastErr = err
					mb.logger.Printf("Artist alias lookup failed for %q: %v", artistArray[0], err)
					return
				}
				arids = resolvedIDs
				artistLookedUp = true
			}
			for _, aid := range arids {
				if ctx.Err() != nil {
					break
				}
				if track.Album != "" {
					trySearch(SearchParams{
						Track:    title,
						ArtistID: aid,
						Release:  track.Album,
					})
				}
				if bestResult == nil && ctx.Err() == nil {
					trySearch(SearchParams{
						Track:    title,
						ArtistID: aid,
					})
				}
				if bestResult != nil {
					break
				}
			}
		}
	}

	// Tier 1: ISRC-only lookup.
	// ISRCs are unique identifiers, so additional filters (track name,
	// artist) can cause false negatives when MusicBrainz stores the
	// metadata in a different script or language.
	if track.ISRC != "" {
		isrcRes, err := mb.SearchMusicBrainz(ctx, SearchParams{ISRC: track.ISRC})
		if err != nil {
			mb.logger.Printf("ISRC lookup failed for %s, falling back to full query: %v", track.ISRC, err)
		} else if candidate := selectBestRecording(isrcRes, rankTrack, &mb.cleaner); candidate != nil {
			bestResult = candidate
		} else {
			mb.logger.Printf("ISRC lookup returned no qualifying results for %s, falling back to full query", track.ISRC)
		}
	}

	if bestResult == nil && ctx.Err() == nil {
		searchTiers2To4(displayTitle)
	}

	// Search-only fallback for dual titles like "봄날 (Spring Day)" or
	// "夜に駆ける (Racing into the Night)" without changing displayTitle.
	if bestResult == nil && ctx.Err() == nil {
		if nativeTitle, ok := mb.cleaner.StripTrailingLatinParen(displayTitle); ok {
			searchTiers2To4(nativeTitle)
		}
	}

	// Search-only fallback for "<native> - <romanization>" titles when not already
	// stripped by isYouTubeSource (e.g. non-YT scrobbles of YTM dual titles).
	if bestResult == nil && ctx.Err() == nil {
		if nativeTitle, ok := mb.cleaner.StripTrailingRomanization(displayTitle); ok {
			searchTiers2To4(nativeTitle)
		}
	}

	// Search-only fallback for reversed dual titles like "Spring Day (봄날)",
	// "Racing into the Night (夜に駆ける)", or "Yi Jian Mei - 一翦梅".
	if bestResult == nil && ctx.Err() == nil {
		if nativeTitle, ok := mb.cleaner.ExtractTrailingNativeTitle(displayTitle); ok {
			searchTiers2To4(nativeTitle)
		}
	}

	// Search-only fallback for untitled-with-subtitle tracks like "Untitled #1 (Vaka)".
	if bestResult == nil && ctx.Err() == nil {
		if m := untitledSubtitleRegexp.FindStringSubmatch(displayTitle); len(m) == 2 {
			if sub := strings.TrimSpace(m[1]); sub != "" {
				searchTiers2To4(sub)
			}
		}
	}

	// Tier 4.5: pure-MB release tracklist + artist catalog phonetic matching
	// for romanized non-Latin titles (CJK/Hangul/Cyrillic) when text/alias search misses.
	if bestResult == nil && ctx.Err() == nil && len(arids) > 0 && isMostlyLatin(displayTitle) {
		for _, aid := range arids {
			if ctx.Err() != nil {
				break
			}
			if track.Album != "" {
				relRecs, err := mb.GetReleaseRecordingsByArtistAndAlbum(ctx, aid, track.Album)
				if err != nil {
					mb.logger.Printf("Release tracklist lookup failed for arid=%s album=%q: %v", aid, track.Album, err)
				} else if candidate := matchRecordingPhonetically(relRecs, rankTrack, &mb.cleaner); candidate != nil {
					acceptCandidate(candidate, rankTrack, true)
				}
			}
			if bestResult == nil && ctx.Err() == nil {
				artRecs, err := mb.BrowseArtistRecordings(ctx, aid)
				if err != nil {
					mb.logger.Printf("Artist recordings browse failed for arid=%s: %v", aid, err)
				} else if candidate := matchRecordingPhonetically(artRecs, rankTrack, &mb.cleaner); candidate != nil {
					acceptCandidate(candidate, rankTrack, true)
				}
			}
			if bestResult != nil {
				break
			}
		}
	}

	// Work-alias native title fallback for translated Latin titles
	// (e.g. "One-Winged Angel" -> work "片翼の天使"), directly scoped to top arids.
	if bestResult == nil && ctx.Err() == nil && len(arids) > 0 && isMostlyLatin(displayTitle) {
		nativeTitles, err := mb.SearchWorkNativeTitles(ctx, displayTitle)
		if err != nil {
			mb.logger.Printf("Work alias lookup failed for %q: %v", displayTitle, err)
		} else {
			maxArids := min(2, len(arids))
			for _, nt := range nativeTitles {
				if ctx.Err() != nil {
					break
				}
				workRankTrack := track
				workRankTrack.Name = nt
				for _, aid := range arids[:maxArids] {
					if ctx.Err() != nil {
						break
					}
					if track.Album != "" {
						res, err := mb.SearchMusicBrainz(ctx, SearchParams{
							Track:    nt,
							ArtistID: aid,
							Release:  track.Album,
						})
						if err != nil {
							lastErr = err
						} else if candidate := selectBestRecording(res, workRankTrack, &mb.cleaner); candidate != nil {
							acceptCandidate(candidate, workRankTrack, false)
						}
					}
					if bestResult == nil && ctx.Err() == nil {
						res, err := mb.SearchMusicBrainz(ctx, SearchParams{
							Track:    nt,
							ArtistID: aid,
						})
						if err != nil {
							lastErr = err
						} else if candidate := selectBestRecording(res, workRankTrack, &mb.cleaner); candidate != nil {
							acceptCandidate(candidate, workRankTrack, false)
						}
					}
					if bestResult != nil {
						break
					}
				}
				if bestResult != nil {
					break
				}
			}
		}
	}

	// Pseudo-Release tracklist fallback for translated/romanized release editions
	// whose track titles link directly to canonical native recording MBIDs.
	if bestResult == nil && ctx.Err() == nil && len(arids) > 0 && track.Album != "" && isMostlyLatin(displayTitle) {
		for _, aid := range arids[:min(2, len(arids))] {
			if ctx.Err() != nil {
				break
			}
			pseudoRecs, err := mb.GetPseudoReleaseRecordingsByArtistAndAlbum(ctx, aid, track.Album)
			if err != nil {
				mb.logger.Printf("Pseudo-release tracklist lookup failed for arid=%s album=%q: %v", aid, track.Album, err)
				continue
			}
			if candidate := matchRecordingPhonetically(pseudoRecs, rankTrack, &mb.cleaner); candidate != nil {
				acceptCandidate(candidate, rankTrack, true)
			}
			if bestResult != nil {
				break
			}
		}
	}

	// Tier 4.6: release-scoped fallback without artist filter for supergroups / side projects
	// (e.g. "MF DOOM" scrobbling "Accordion" on "Madvillainy" where MB credits "Madvillain").
	hasArtist := len(artistArray) > 0 && strings.TrimSpace(artistArray[0]) != ""
	if bestResult == nil && ctx.Err() == nil && track.Album != "" && (!hasArtist || artistLookedUp) {
		cleanedAlbum, _ := mb.cleaner.CleanRelease(track.Album)
		if !isGenericAlbumName(cleanedAlbum) {
			relRes, err := mb.SearchMusicBrainz(ctx, SearchParams{
				Track:   displayTitle,
				Release: track.Album,
			})
			if err != nil {
				lastErr = err
				mb.logger.Printf("Release-scoped search failed for track=%q release=%q: %v", displayTitle, track.Album, err)
			} else if candidate := selectBestRecording(relRes, rankTrack, &mb.cleaner); candidate != nil && len(candidate.ISRCs) > 0 {
				candNorm := normalizeTitleForMatch(candidate.Title)
				displayNorm := normalizeTitleForMatch(displayTitle)
				cleanedDisplay, _ := mb.cleaner.CleanRecording(displayTitle)
				cleanedDisplayNorm := normalizeTitleForMatch(cleanedDisplay)
				exactTitle := candNorm != "" && (candNorm == displayNorm || (cleanedDisplayNorm != "" && candNorm == cleanedDisplayNorm))

				expectedNorm := normalizeTitleForMatch(track.Album)
				cleanedExpectedNorm := normalizeTitleForMatch(cleanedAlbum)
				albumMatched := false
				for i := range candidate.Releases {
					rel := &candidate.Releases[i]
					if rel.Status == "Official" && matchesExpectedAlbum(rel.Title, expectedNorm, cleanedExpectedNorm, &mb.cleaner) {
						albumMatched = true
						break
					}
				}

				durOK := true
				if track.DurationMs > 0 && candidate.Length > 0 {
					diff := track.DurationMs - int64(candidate.Length)
					if diff < 0 {
						diff = -diff
					}
					durOK = diff <= 15000
				}

				if exactTitle && albumMatched && durOK && !isLowConfidenceRecording(candidate, rankTrack, &mb.cleaner) {
					bestResult = candidate
					lastErr = nil
				}
			}
		}
	}

	var deezerISRC string
	// Tier 5: last-resort Deezer ISRC bridge when MusicBrainz text/alias searches miss.
	if bestResult == nil && ctx.Err() == nil && track.ISRC == "" && displayTitle != "" && len(artistArray) > 0 && strings.TrimSpace(artistArray[0]) != "" {
		isrc, err := mb.LookupDeezerISRC(ctx, displayTitle, joinedArtists, track.DurationMs)
		if err != nil {
			mb.logger.Printf("Deezer ISRC lookup failed for %q - %q: %v", joinedArtists, displayTitle, err)
		} else if isrc != "" {
			deezerISRC = isrc
			isrcRes, err := mb.SearchMusicBrainz(ctx, SearchParams{ISRC: deezerISRC})
			if err != nil {
				mb.logger.Printf("MusicBrainz ISRC lookup (via Deezer %s) failed: %v", deezerISRC, err)
			} else if candidate := selectBestRecording(isrcRes, rankTrack, &mb.cleaner); candidate != nil {
				bestResult = candidate
				lastErr = nil
			}
		}
	}

	if bestResult == nil && fallbackResult != nil {
		bestResult = fallbackResult
		lastErr = nil
	}

	if bestResult == nil {
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, errors.New("no results found")
	}

	firstResultAlbum := mb.GetBestRelease(bestResult.Releases, bestResult.Title, track.Album)

	var firstISRC string
	if len(bestResult.ISRCs) > 0 {
		firstISRC = bestResult.ISRCs[0]
	}

	artists := make([]models.Artist, len(bestResult.ArtistCredit))

	for i, a := range bestResult.ArtistCredit {
		artists[i] = models.Artist{
			Name: a.Name,
			ID:   a.Artist.ID,
			MBID: &a.Artist.ID,
		}
	}

	resTrack := models.Track{
		HasStamped:     track.HasStamped,
		PlayID:         track.PlayID,
		Name:           displayTitle,
		URL:            track.URL,
		ServiceBaseUrl: track.ServiceBaseUrl,
		RecordingMBID:  &bestResult.ID,
		ISRC:           cmp.Or(track.ISRC, firstISRC, deezerISRC),
		Timestamp:      track.Timestamp,
		ProgressMs:     track.ProgressMs,
		DurationMs:     cmp.Or(track.DurationMs, int64(bestResult.Length)),
		Artist:         artists,
	}

	if firstResultAlbum != nil {
		resTrack.Album = firstResultAlbum.Title
		resTrack.ReleaseMBID = &firstResultAlbum.ID
	} else {
		resTrack.Album = track.Album
	}

	return &resTrack, nil
}
