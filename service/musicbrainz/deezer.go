package musicbrainz

import (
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

func stripDualScriptTrailingParen(s string) (string, bool) {
	prefix, inner, ok := splitTrailingParenPair(s)
	if !ok {
		return "", false
	}

	prefixHasLatin, prefixHasNonLatin := classifyScriptLetters(prefix)
	innerHasLatin, innerHasNonLatin := classifyScriptLetters(inner)

	if prefixHasLatin && !prefixHasNonLatin && innerHasNonLatin && !innerHasLatin {
		return prefix, true
	}
	if prefixHasNonLatin && innerHasLatin && !innerHasNonLatin && !unwantedVariantRegexp.MatchString(normalizeTitleForMatch(inner)) {
		return prefix, true
	}
	return "", false
}

func (s *Service) matchesDeezerCandidate(item deezerSearchTrack, trackName, artistName, cleanedArtist string, durationMs int64) bool {
	itemTitleNorm := normalizeTitleForMatch(item.Title)
	cleanedItemTitle, _ := s.cleaner.CleanRecording(item.Title)
	cleanedItemTitleNorm := normalizeTitleForMatch(cleanedItemTitle)

	trackNorm := normalizeTitleForMatch(trackName)
	cleanedTrack, _ := s.cleaner.CleanRecording(trackName)
	cleanedTrackNorm := normalizeTitleForMatch(cleanedTrack)

	requestedVariants := extractNormalizedVariants(trackNorm)
	itemVariants := extractNormalizedVariants(itemTitleNorm)
	if len(requestedVariants) == 0 && len(itemVariants) > 0 {
		return false
	}
	if len(requestedVariants) > 0 && !containsAllVariants(itemVariants, requestedVariants) {
		return false
	}

	titleForms := func(raw string) (dual, trailingNative string) {
		if stripped, ok := stripDualScriptTrailingParen(raw); ok {
			dual = normalizeTitleForMatch(stripped)
		}
		if native, ok := s.cleaner.ExtractTrailingNativeTitle(raw); ok {
			trailingNative = normalizeTitleForMatch(native)
		}
		return dual, trailingNative
	}
	dualItemNorm, nativeItemNorm := titleForms(item.Title)
	dualTrackNorm, nativeTrackNorm := titleForms(trackName)

	titleMatches := itemTitleNorm != "" && (itemTitleNorm == trackNorm ||
		(cleanedTrackNorm != "" && itemTitleNorm == cleanedTrackNorm) ||
		(cleanedItemTitleNorm != "" && (cleanedItemTitleNorm == trackNorm || cleanedItemTitleNorm == cleanedTrackNorm)) ||
		(dualItemNorm != "" && (dualItemNorm == trackNorm || (cleanedTrackNorm != "" && dualItemNorm == cleanedTrackNorm))) ||
		(dualTrackNorm != "" && (itemTitleNorm == dualTrackNorm || cleanedItemTitleNorm == dualTrackNorm)) ||
		(nativeTrackNorm != "" && (itemTitleNorm == nativeTrackNorm || cleanedItemTitleNorm == nativeTrackNorm)) ||
		(nativeItemNorm != "" && (nativeItemNorm == trackNorm || nativeItemNorm == cleanedTrackNorm)))
	if !titleMatches {
		return false
	}

	itemArtistNorm := normalizeTitleForMatch(item.Artist.Name)
	artistNorm := normalizeTitleForMatch(artistName)
	cleanedArtistNorm := normalizeTitleForMatch(cleanedArtist)
	artistMatches := itemArtistNorm != "" && (itemArtistNorm == artistNorm ||
		(cleanedArtistNorm != "" && itemArtistNorm == cleanedArtistNorm))
	if !artistMatches && itemArtistNorm != "" && strings.Contains(artistName, ",") {
		for _, part := range strings.Split(artistName, ",") {
			if normalizeTitleForMatch(part) == itemArtistNorm {
				artistMatches = true
				break
			}
		}
	}
	if !artistMatches {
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
	trackName = strings.TrimSpace(trackName)
	artistName = strings.TrimSpace(artistName)
	if trackName == "" || artistName == "" {
		return "", nil
	}

	durationSec := durationMs / 1000
	if durationSec < 0 {
		durationSec = 0
	}
	cacheKey := fmt.Sprintf("deezer:%s\x00%s\x00%d",
		normalizeTitleForMatch(artistName), normalizeTitleForMatch(trackName), durationSec)
	if cached, found := s.deezerISRCCache.get(cacheKey); found {
		return cached, nil
	}

	cleanedArtist, _ := s.cleaner.CleanArtist(artistName)
	cleanedArtist = strings.TrimSpace(cleanedArtist)
	if cleanedArtist == "" {
		cleanedArtist = artistName
	}

	queries := []string{
		fmt.Sprintf(`artist:"%s" track:"%s"`, strings.ReplaceAll(cleanedArtist, `"`, ""), strings.ReplaceAll(trackName, `"`, "")),
		cleanedArtist + " " + trackName,
	}

	var matchedID int64
	for _, q := range queries {
		endpoint := "https://api.deezer.com/search?limit=5&q=" + url.QueryEscape(q)
		var res deezerSearchResponse
		if err := s.fetchDeezerJSON(ctx, endpoint, &res); err != nil {
			return "", err
		}
		if err := res.Error.err(); err != nil {
			return "", err
		}
		for _, item := range res.Data {
			if s.matchesDeezerCandidate(item, trackName, artistName, cleanedArtist, durationMs) {
				matchedID = item.ID
				break
			}
		}
		if matchedID != 0 || len(res.Data) > 0 {
			break
		}
	}

	if matchedID == 0 {
		s.deezerISRCCache.set(cacheKey, "")
		return "", nil
	}

	detailEndpoint := "https://api.deezer.com/track/" + strconv.FormatInt(matchedID, 10)
	var detail deezerTrackDetail
	if err := s.fetchDeezerJSON(ctx, detailEndpoint, &detail); err != nil {
		return "", err
	}
	if err := detail.Error.err(); err != nil {
		return "", err
	}

	isrc := strings.TrimSpace(detail.ISRC)
	s.deezerISRCCache.set(cacheKey, isrc)
	return isrc, nil
}
