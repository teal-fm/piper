package musicbrainz

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

type deezerAPIError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Code    int    `json:"code"`
}

func (e *deezerAPIError) err() error {
	if e == nil {
		return nil
	}
	return fmt.Errorf("Deezer API error (%s, code %d): %s", e.Type, e.Code, e.Message)
}

type deezerSearchResponse struct {
	Data  []deezerSearchTrack `json:"data"`
	Error *deezerAPIError     `json:"error,omitempty"`
}

type deezerSearchTrack struct {
	ID       int64  `json:"id"`
	Title    string `json:"title"`
	Duration int64  `json:"duration"` // seconds
	Artist   struct {
		Name string `json:"name"`
	} `json:"artist"`
	Album struct {
		Title string `json:"title"`
	} `json:"album"`
}

type deezerTrackDetail struct {
	ID    int64           `json:"id"`
	ISRC  string          `json:"isrc"`
	Error *deezerAPIError `json:"error,omitempty"`
}

func (s *Service) fetchDeezerJSON(ctx context.Context, endpoint string, out any) error {
	if s.deezerLimiter != nil {
		if err := s.deezerLimiter.Wait(ctx); err != nil {
			return err
		}
	}
	resp, err := executeRequest(ctx, s.httpClient, endpoint)
	if err != nil {
		return err
	}
	return decodeBoundedJSON(resp, endpoint, "Deezer", out)
}

func (s *Service) deezerTitleForms(raw string) []string {
	var forms []string
	add := func(v string) {
		norm := normalizeTitleForMatch(v)
		if norm == "" {
			return
		}
		for _, existing := range forms {
			if existing == norm {
				return
			}
		}
		forms = append(forms, norm)
	}

	add(raw)
	if cleaned, changed := s.cleaner.CleanRecording(raw); changed {
		add(cleaned)
	}
	if stripped, ok := s.cleaner.StripTrailingLatinParen(raw); ok {
		add(stripped)
	}
	if stripped, ok := s.cleaner.StripTrailingNonLatinParen(raw); ok {
		add(stripped)
	}
	if native, ok := s.cleaner.ExtractTrailingNativeTitle(raw); ok {
		add(native)
	}
	return forms
}

func deezerArtistMatches(itemArtist, artistName, cleanedArtist string, cleaner *MetadataCleaner) bool {
	itemArtistNorm := normalizeTitleForMatch(itemArtist)
	if itemArtistNorm == "" {
		return false
	}
	artistNorm := normalizeTitleForMatch(artistName)
	cleanedArtistNorm := normalizeTitleForMatch(cleanedArtist)
	if itemArtistNorm == artistNorm || (cleanedArtistNorm != "" && itemArtistNorm == cleanedArtistNorm) {
		return true
	}
	if strings.Contains(artistName, ",") {
		for _, part := range strings.Split(artistName, ",") {
			if normalizeTitleForMatch(part) == itemArtistNorm {
				return true
			}
		}
	}
	if cleaner != nil {
		if nl, lat, ok := cleaner.SplitBilingualArtist(cmp.Or(cleanedArtist, artistName)); ok {
			if itemArtistNorm == normalizeTitleForMatch(nl) || itemArtistNorm == normalizeTitleForMatch(lat) {
				return true
			}
		}
	}
	return false
}

func (s *Service) matchesDeezerCandidate(item deezerSearchTrack, trackName, artistName, cleanedArtist string, durationMs int64, albumMatcher *albumMatcher, artistFiltered bool) bool {
	itemTitleNorm := normalizeTitleForMatch(item.Title)
	trackNorm := normalizeTitleForMatch(trackName)

	requestedVariants := extractNormalizedVariants(trackNorm)
	itemVariants := extractNormalizedVariants(itemTitleNorm)
	if !variantsCompatible(itemVariants, requestedVariants) {
		return false
	}

	itemForms := s.deezerTitleForms(item.Title)
	trackForms := s.deezerTitleForms(trackName)
	titleMatches := false
	for _, tf := range trackForms {
		for _, itf := range itemForms {
			if tf == itf {
				titleMatches = true
				break
			}
		}
		if titleMatches {
			break
		}
	}
	if !titleMatches {
		return false
	}

	// Accept collaborative/alias artist names on artist-filtered Deezer queries
	// when the non-generic expected album also matches (e.g. "Skrillex, Diplo" -> "Jack Ü").
	if !deezerArtistMatches(item.Artist.Name, artistName, cleanedArtist, &s.cleaner) &&
		!(artistFiltered && albumMatcher != nil && albumMatcher.matches(item.Album.Title)) {
		return false
	}

	if diff, ok := durationDiffMs(durationMs, item.Duration*1000); ok && diff > 30000 {
		return false
	}

	return true
}

// LookupDeezerISRC searches Deezer for an exact verified track+artist match and
// returns its ISRC for cross-referencing in MusicBrainz. Results (including confirmed
// empty misses, but never API/quota errors) are cached in memory.
func (s *Service) LookupDeezerISRC(ctx context.Context, trackName, artistName string, durationMs int64) (string, error) {
	return s.lookupDeezerISRC(ctx, trackName, artistName, "", durationMs)
}

func (s *Service) lookupDeezerISRC(ctx context.Context, trackName, artistName, albumName string, durationMs int64) (string, error) {
	trackName = strings.TrimSpace(trackName)
	artistName = strings.TrimSpace(artistName)
	albumName = strings.TrimSpace(albumName)
	if trackName == "" || artistName == "" {
		return "", nil
	}

	durationSec := durationMs / 1000
	if durationSec < 0 {
		durationSec = 0
	}
	cacheKey := fmt.Sprintf("deezer:%s\x00%s\x00%d",
		normalizeTitleForMatch(artistName), normalizeTitleForMatch(trackName), durationSec)
	if cached, found := s.deezerISRCCache.get(cacheKey); found && (cached != "" || albumName == "") {
		return cached, nil
	}
	var albumCacheKey string
	if albumName != "" {
		albumCacheKey = cacheKey + "\x00" + normalizeTitleForMatch(albumName)
		if cached, found := s.deezerISRCCache.get(albumCacheKey); found {
			return cached, nil
		}
	}

	cleanedArtist, _ := s.cleaner.CleanArtist(artistName)
	cleanedArtist = strings.TrimSpace(cleanedArtist)
	if cleanedArtist == "" {
		cleanedArtist = artistName
	}

	var matcher *albumMatcher
	if albumName != "" && !isGenericAlbumName(albumName) {
		matcher = newAlbumMatcher(albumName, &s.cleaner)
	}

	type deezerQuery struct {
		query          string
		artistFiltered bool
	}
	queries := []deezerQuery{
		{
			query:          fmt.Sprintf(`artist:"%s" track:"%s"`, strings.ReplaceAll(cleanedArtist, `"`, ""), strings.ReplaceAll(trackName, `"`, "")),
			artistFiltered: true,
		},
	}
	if nl, lat, ok := s.cleaner.SplitBilingualArtist(cleanedArtist); ok {
		queries = append(queries,
			deezerQuery{
				query:          fmt.Sprintf(`artist:"%s" track:"%s"`, strings.ReplaceAll(nl, `"`, ""), strings.ReplaceAll(trackName, `"`, "")),
				artistFiltered: true,
			},
			deezerQuery{
				query:          fmt.Sprintf(`artist:"%s" track:"%s"`, strings.ReplaceAll(lat, `"`, ""), strings.ReplaceAll(trackName, `"`, "")),
				artistFiltered: true,
			},
		)
	}
	queries = append(queries, deezerQuery{
		query:          cleanedArtist + " " + trackName,
		artistFiltered: false,
	})

	var matchedItem *deezerSearchTrack
	hadArtistFilteredResults := false
	for _, q := range queries {
		if !q.artistFiltered && hadArtistFilteredResults {
			break
		}
		endpoint := "https://api.deezer.com/search?limit=5&q=" + url.QueryEscape(q.query)
		var res deezerSearchResponse
		if err := s.fetchDeezerJSON(ctx, endpoint, &res); err != nil {
			return "", err
		}
		if err := res.Error.err(); err != nil {
			return "", err
		}
		if q.artistFiltered && len(res.Data) > 0 {
			hadArtistFilteredResults = true
		}
		for i := range res.Data {
			if s.matchesDeezerCandidate(res.Data[i], trackName, artistName, cleanedArtist, durationMs, matcher, q.artistFiltered) {
				matchedItem = &res.Data[i]
				break
			}
		}
		if matchedItem != nil {
			break
		}
	}

	missCacheKey := cacheKey
	if albumCacheKey != "" {
		missCacheKey = albumCacheKey
	}
	if matchedItem == nil {
		s.deezerISRCCache.set(missCacheKey, "")
		return "", nil
	}

	detailEndpoint := "https://api.deezer.com/track/" + strconv.FormatInt(matchedItem.ID, 10)
	var detail deezerTrackDetail
	if err := s.fetchDeezerJSON(ctx, detailEndpoint, &detail); err != nil {
		return "", err
	}
	if err := detail.Error.err(); err != nil {
		return "", err
	}

	isrc := strings.TrimSpace(detail.ISRC)
	hitCacheKey := albumCacheKey
	if deezerArtistMatches(matchedItem.Artist.Name, artistName, cleanedArtist, &s.cleaner) || hitCacheKey == "" {
		hitCacheKey = cacheKey
	}
	s.deezerISRCCache.set(hitCacheKey, isrc)
	return isrc, nil
}
