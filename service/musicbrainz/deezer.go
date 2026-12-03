package musicbrainz

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

type deezerSearchResponse struct {
	Data []deezerSearchTrack `json:"data"`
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
	ID   int64  `json:"id"`
	ISRC string `json:"isrc"`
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
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Deezer API request to %s returned status %d", endpoint, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("failed to decode Deezer response from %s: %w", endpoint, err)
	}
	return nil
}

func classifyScriptLetters(s string) (hasLatin, hasNonLatin bool) {
	for _, r := range s {
		if unicode.Is(unicode.Latin, r) {
			hasLatin = true
		} else if unicode.IsLetter(r) {
			hasNonLatin = true
		}
		if hasLatin && hasNonLatin {
			return hasLatin, hasNonLatin
		}
	}
	return hasLatin, hasNonLatin
}

func stripDualScriptTrailingParen(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if !strings.HasSuffix(s, ")") {
		return "", false
	}
	openIdx := strings.LastIndex(s, "(")
	if openIdx <= 0 {
		return "", false
	}
	prefix := strings.TrimSpace(s[:openIdx])
	inner := strings.TrimSpace(s[openIdx+1 : len(s)-1])
	if prefix == "" || inner == "" {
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

	requestedVariants := unwantedVariantRegexp.FindAllString(trackNorm, -1)
	if len(requestedVariants) == 0 && unwantedVariantRegexp.MatchString(itemTitleNorm) {
		return false
	}

	var dualItemNorm, dualTrackNorm string
	if stripped, ok := stripDualScriptTrailingParen(item.Title); ok {
		dualItemNorm = normalizeTitleForMatch(stripped)
	}
	if stripped, ok := stripDualScriptTrailingParen(trackName); ok {
		dualTrackNorm = normalizeTitleForMatch(stripped)
	}

	titleMatches := itemTitleNorm != "" && (itemTitleNorm == trackNorm ||
		(cleanedTrackNorm != "" && itemTitleNorm == cleanedTrackNorm) ||
		(cleanedItemTitleNorm != "" && (cleanedItemTitleNorm == trackNorm || cleanedItemTitleNorm == cleanedTrackNorm)) ||
		(dualItemNorm != "" && (dualItemNorm == trackNorm || (cleanedTrackNorm != "" && dualItemNorm == cleanedTrackNorm))) ||
		(dualTrackNorm != "" && (itemTitleNorm == dualTrackNorm || cleanedItemTitleNorm == dualTrackNorm)))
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

	if durationMs > 0 && item.Duration > 0 {
		diff := durationMs - item.Duration*1000
		if diff < 0 {
			diff = -diff
		}
		if diff > 30000 {
			return false
		}
	}

	return true
}

// LookupDeezerISRC searches Deezer for an exact verified track+artist match and
// returns its ISRC for cross-referencing in MusicBrainz. Results (including misses)
// are cached in memory.
func (s *Service) LookupDeezerISRC(ctx context.Context, trackName, artistName string, durationMs int64) (string, error) {
	trackName = strings.TrimSpace(trackName)
	artistName = strings.TrimSpace(artistName)
	if trackName == "" || artistName == "" {
		return "", nil
	}

	cacheKey := "deezer:" + normalizeTitleForMatch(artistName) + "\x00" + normalizeTitleForMatch(trackName)
	if cached, found := s.getArtistCacheEntry(cacheKey); found {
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
		s.setArtistCacheEntry(cacheKey, "")
		return "", nil
	}

	detailEndpoint := "https://api.deezer.com/track/" + strconv.FormatInt(matchedID, 10)
	var detail deezerTrackDetail
	if err := s.fetchDeezerJSON(ctx, detailEndpoint, &detail); err != nil {
		return "", err
	}

	isrc := strings.TrimSpace(detail.ISRC)
	s.setArtistCacheEntry(cacheKey, isrc)
	return isrc, nil
}
