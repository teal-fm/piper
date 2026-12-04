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
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"

	"github.com/teal-fm/piper/db"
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
	ID               string         `json:"id"`
	Title            string         `json:"title"`
	Disambiguation   string         `json:"disambiguation,omitempty"`
	Video            bool           `json:"video,omitempty"`
	Score            int            `json:"score,omitempty"`
	Length           int            `json:"length,omitempty"` // milliseconds
	ISRCs            []string       `json:"isrcs,omitempty"`
	ArtistCredit     []ArtistCredit `json:"artist-credit,omitempty"`
	Releases         []Release      `json:"releases,omitempty"`
	hasExplicitScore bool
}

func (r *Recording) UnmarshalJSON(data []byte) error {
	type recordingAlias Recording
	var probe struct {
		Score *int `json:"score"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return err
	}
	var raw recordingAlias
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*r = Recording(raw)
	r.hasExplicitScore = probe.Score != nil
	return nil
}

func (r *Recording) effectiveScore() int {
	if r.Score == 0 && !r.hasExplicitScore {
		return 100
	}
	return r.Score
}

func (r *Recording) hasScoreField() bool {
	return r.Score != 0 || r.hasExplicitScore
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
	ID               string        `json:"id"`
	Name             string        `json:"name"`
	Score            int           `json:"score,omitempty"`
	Aliases          []ArtistAlias `json:"aliases,omitempty"`
	hasExplicitScore bool
}

func (a *ArtistSearchResult) UnmarshalJSON(data []byte) error {
	type artistAlias ArtistSearchResult
	var probe struct {
		Score *int `json:"score"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return err
	}
	var raw artistAlias
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*a = ArtistSearchResult(raw)
	a.hasExplicitScore = probe.Score != nil
	return nil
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

const (
	maxRetryAttempts     = 3
	maxHTTPResponseBytes = 10 << 20
	defaultCacheTTL      = 1 * time.Hour
)

var (
	errMBBudgetExhausted = errors.New("MusicBrainz request budget exhausted")
	errMBLimiterDeadline = errors.New("MusicBrainz rate limiter deadline exceeded")
)

type budgetKey struct{}
type budgetBypassKey struct{}

type requestBudget struct {
	remaining atomic.Int32
}

func withMBRequestBudget(ctx context.Context, maxRequests int) context.Context {
	b := &requestBudget{}
	b.remaining.Store(int32(maxRequests))
	return context.WithValue(ctx, budgetKey{}, b)
}

func withMBBudgetBypass(ctx context.Context) context.Context {
	return context.WithValue(ctx, budgetBypassKey{}, true)
}

func tryConsumeMBBudget(ctx context.Context) bool {
	if bypass, _ := ctx.Value(budgetBypassKey{}).(bool); bypass {
		return true
	}
	b, _ := ctx.Value(budgetKey{}).(*requestBudget)
	if b == nil {
		return true
	}
	for {
		cur := b.remaining.Load()
		if cur <= 0 {
			return false
		}
		if b.remaining.CompareAndSwap(cur, cur-1) {
			return true
		}
	}
}

type Service struct {
	httpClient           *http.Client
	limiter              *rate.Limiter
	deezerLimiter        *rate.Limiter
	recordingSearchCache *ttlCache[[]Recording]
	catalogCache         *ttlCache[[]Recording]
	recordingCache       *ttlCache[*Recording]
	artistIDCache        *ttlCache[[]string]
	workTitleCache       *ttlCache[[]string]
	deezerISRCCache      *ttlCache[string]
	retryBackoff         time.Duration
	hydrateTimeout       time.Duration
	cleaner              MetadataCleaner
	logger               *log.Logger
}

// NewMusicBrainzService creates a new service instance with rate limiting and caching.
func NewMusicBrainzService(_ *db.DB) *Service {
	// MusicBrainz allows 1 request per second; use a slight margin to reduce 503s.
	limiter := rate.NewLimiter(rate.Every(1100*time.Millisecond), 1)
	logger := log.New(os.Stdout, "musicbrainz: ", log.LstdFlags|log.Lmsgprefix)
	return &Service{
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
		limiter:              limiter,
		deezerLimiter:        rate.NewLimiter(rate.Every(150*time.Millisecond), 2),
		recordingSearchCache: newTTLCache[[]Recording](1000, defaultCacheTTL),
		catalogCache:         newTTLCache[[]Recording](256, defaultCacheTTL),
		recordingCache:       newTTLCache[*Recording](500, defaultCacheTTL),
		artistIDCache:        newTTLCache[[]string](1000, defaultCacheTTL),
		workTitleCache:       newTTLCache[[]string](500, defaultCacheTTL),
		deezerISRCCache:      newTTLCache[string](1000, defaultCacheTTL),
		retryBackoff:         1 * time.Second,
		hydrateTimeout:       45 * time.Second,
		cleaner:              *NewMetadataCleaner(),
		logger:               logger,
	}
}

// SetHTTPTransport overrides the HTTP RoundTripper used by API requests.
func (s *Service) SetHTTPTransport(rt http.RoundTripper) {
	if s != nil && rt != nil {
		s.httpClient.Transport = rt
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

func isValidLuceneIdentifier(id string) bool {
	if id == "" {
		return false
	}
	return !strings.ContainsAny(id, " \t\r\n\"\\:()[]{}!^~*?+&|/")
}

func formatLuceneTerm(field, val string) string {
	if isValidLuceneIdentifier(val) {
		return field + ":" + val
	}
	return fmt.Sprintf(`%s:"%s"`, field, escapeLuceneQuoted(val))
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
		queryParts = append(queryParts, formatLuceneTerm("arid", params.ArtistID))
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
	if !tryConsumeMBBudget(ctx) {
		return nil, errMBBudgetExhausted
	}
	var lastErr error
	for attempt := range maxRetryAttempts {
		if err := s.limiter.Wait(ctx); err != nil {
			if ctx.Err() == nil {
				return nil, fmt.Errorf("%w: %v", errMBLimiterDeadline, err)
			}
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
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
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

func decodeBoundedJSON(resp *http.Response, endpoint, serviceName string, out any) error {
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("%s API request to %s returned status %d", serviceName, endpoint, resp.StatusCode)
	}
	lr := &io.LimitedReader{R: resp.Body, N: maxHTTPResponseBytes + 1}
	dec := json.NewDecoder(lr)
	if err := dec.Decode(out); err != nil {
		if lr.N <= 0 {
			return fmt.Errorf("%s response from %s exceeded %d bytes", serviceName, endpoint, maxHTTPResponseBytes)
		}
		return fmt.Errorf("failed to decode %s response from %s: %w", serviceName, endpoint, err)
	}
	if lr.N <= 0 {
		return fmt.Errorf("%s response from %s exceeded %d bytes", serviceName, endpoint, maxHTTPResponseBytes)
	}
	// Drain trailing whitespace/tail so HTTP/1.1 keep-alive connections can be reused.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
	return nil
}

func (s *Service) fetchMBJSON(ctx context.Context, endpoint string, out any) error {
	resp, err := s.doRequestWithRetry(ctx, endpoint)
	if err != nil {
		return err
	}
	return decodeBoundedJSON(resp, endpoint, "MusicBrainz", out)
}

// RecordingMetadata looks up a known recording without fuzzy matching it to
// another version. It shares the search client's cache and rate limit.
func (s *Service) RecordingMetadata(ctx context.Context, id string) (*Recording, error) {
	key := "recording:" + id
	if rec, ok := s.recordingCache.get(key); ok && rec != nil {
		copied := *rec
		return &copied, nil
	}
	endpoint := "https://musicbrainz.org/ws/2/recording/" + url.PathEscape(id) + "?fmt=json&inc=isrcs"
	var recording Recording
	if err := s.fetchMBJSON(ctx, endpoint, &recording); err != nil {
		return nil, err
	}
	stored := recording
	s.recordingCache.set(key, &stored)
	ret := recording
	return &ret, nil
}

func (s *Service) fetchArtistResults(ctx context.Context, queryName string) ([]ArtistSearchResult, error) {
	var result ArtistSearchResponse
	if err := s.fetchMBJSON(ctx, buildArtistSearchEndpoint(queryName), &result); err != nil {
		return nil, err
	}
	return result.Artists, nil
}

// SearchArtistMBIDs resolves an artist name (including localized/romanized aliases)
// to up to 3 top matching MusicBrainz artist MBIDs, caching confirmed results and empty misses.
func (s *Service) SearchArtistMBIDs(ctx context.Context, artistName string) ([]string, error) {
	rawName := strings.TrimSpace(s.cleaner.StripArtistTopicSuffix(artistName))
	if rawName == "" {
		return nil, nil
	}

	cacheKey := "arids:" + strings.ToLower(rawName)
	if cached, found := s.artistIDCache.get(cacheKey); found {
		return slices.Clone(cached), nil
	}

	rawArtists, err := s.fetchArtistResults(ctx, rawName)
	if err != nil {
		return nil, err
	}
	ids := selectBestArtistMBIDs(rawArtists, rawName, 3)

	cleaned, _ := s.cleaner.CleanArtist(rawName)
	if len(ids) == 0 && ctx.Err() == nil && cleaned != "" && !strings.EqualFold(cleaned, rawName) {
		cleanArtists, cleanErr := s.fetchArtistResults(ctx, cleaned)
		if cleanErr != nil {
			return nil, cleanErr
		}
		ids = selectBestArtistMBIDs(cleanArtists, cleaned, 3)
	}

	if len(ids) == 0 && ctx.Err() == nil {
		target := cmp.Or(cleaned, rawName)
		nonLatinPart, latinPart, isBilingual := s.cleaner.SplitBilingualArtist(target)

		if !isBilingual {
			if parts := strings.Fields(target); len(parts) == 2 {
				reversed := parts[1] + " " + parts[0]
				revArtists, revErr := s.fetchArtistResults(ctx, reversed)
				if revErr != nil {
					return nil, revErr
				}
				// Guard 2-word swapping against spurious Western-name swaps by requiring either
				// a hyphenated East Asian given name ("Yu-Ching") or a non-Latin canonical MB name.
				hasHyphen := strings.Contains(parts[0], "-") || strings.Contains(parts[1], "-")
				if !hasHyphen {
					var filtered []ArtistSearchResult
					for _, a := range revArtists {
						_, hasNonLatin := classifyScriptLetters(a.Name)
						if hasNonLatin {
							filtered = append(filtered, a)
						}
					}
					revArtists = filtered
				}
				ids = selectBestArtistMBIDs(revArtists, reversed, 3)
			}
		}

		if len(ids) == 0 && ctx.Err() == nil && isBilingual {
			nonLatinArtists, nlErr := s.fetchArtistResults(ctx, nonLatinPart)
			if nlErr != nil {
				return nil, nlErr
			}
			nonLatinIDs := selectBestArtistMBIDs(nonLatinArtists, nonLatinPart, 3)

			if err := ctx.Err(); err != nil {
				return nil, err
			}
			latinArtists, lErr := s.fetchArtistResults(ctx, latinPart)
			if lErr != nil {
				return nil, lErr
			}
			latinIDs := selectBestArtistMBIDs(latinArtists, latinPart, 3)

			var common []string
			for _, id := range nonLatinIDs {
				if slices.Contains(latinIDs, id) {
					common = append(common, id)
				}
			}
			if len(common) > 0 {
				ids = common
			} else if len(nonLatinIDs) > 0 {
				ids = nonLatinIDs
			} else {
				ids = latinIDs
			}
		}
	}

	if err := ctx.Err(); err != nil && len(ids) == 0 {
		return nil, err
	}
	s.artistIDCache.set(cacheKey, slices.Clone(ids))
	return ids, nil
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
		score := a.Score
		if a.Score == 0 && !a.hasExplicitScore {
			score = 100
		}
		if a.ID == "" || score < 90 {
			continue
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
	if params.RawTrack {
		params.Track = strings.TrimSpace(params.Track)
	} else {
		params.Track, _ = s.cleaner.CleanRecording(params.Track)
	}
	params.Artist, _ = s.cleaner.CleanArtist(params.Artist)
	params.Release, _ = s.cleaner.CleanRelease(params.Release)
	params.ArtistID = strings.TrimSpace(params.ArtistID)
	params.ISRC = strings.TrimSpace(params.ISRC)

	if params.Track == "" && params.Artist == "" && params.ArtistID == "" && params.Release == "" && params.ISRC == "" {
		return nil, fmt.Errorf("at least one non-empty search parameter (Track, Artist, ArtistID, Release, ISRC) must be provided")
	}

	cacheKey := generateCacheKey(params)
	if recordings, found := s.recordingSearchCache.get(cacheKey); found {
		s.logger.Printf("Cache hit for MusicBrainz search: key=%s", cacheKey)
		return slices.Clone(recordings), nil
	}

	s.logger.Printf("Cache miss for MusicBrainz search: key=%s", cacheKey)
	endpoint := buildSearchEndpoint(buildSearchQuery(params))

	var result SearchResponse
	if err := s.fetchMBJSON(ctx, endpoint, &result); err != nil {
		return nil, err
	}

	s.recordingSearchCache.set(cacheKey, slices.Clone(result.Recordings))
	s.logger.Printf("Cached MusicBrainz search result for key=%s", cacheKey)
	return result.Recordings, nil
}
