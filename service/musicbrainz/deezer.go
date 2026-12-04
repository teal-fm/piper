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

func (s *Service) matchesDeezerCandidate(item deezerSearchTrack, trackName, artistName, cleanedArtist string, durationMs int64) bool {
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
