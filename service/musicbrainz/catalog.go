package musicbrainz

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

type releaseSearchResponse struct {
	Releases []Release `json:"releases"`
}

type releaseLookupResponse struct {
	Release
	Media []struct {
		Tracks []struct {
			Title        string         `json:"title"`
			Length       int            `json:"length,omitempty"`
			ArtistCredit []ArtistCredit `json:"artist-credit,omitempty"`
			Recording    Recording      `json:"recording"`
		} `json:"tracks"`
	} `json:"media"`
}

func (s *Service) pickBestReleaseForTracklist(releases []Release, album string) *Release {
	if len(releases) == 0 {
		return nil
	}
	expectedNorm := normalizeTitleForMatch(album)
	cleaned, _ := s.cleaner.CleanRelease(album)
	cleanedNorm := normalizeTitleForMatch(cleaned)

	for i := range releases {
		r := &releases[i]
		if r.Status == "Official" && matchesExpectedAlbum(r.Title, expectedNorm, cleanedNorm, &s.cleaner) {
			return r
		}
	}
	for i := range releases {
		r := &releases[i]
		if r.Status == "Official" {
			return r
		}
	}
	return &releases[0]
}

func (s *Service) pickBestPhoneticRelease(releases []Release, album string) *Release {
	bestIdx := -1
	bestSim := 0.0
	for i := range releases {
		r := &releases[i]
		sim := matchTitlePhonetically(album, r.Title, &s.cleaner)
		if sim < 0.78 {
			continue
		}
		if bestIdx == -1 || sim > bestSim+0.02 {
			bestIdx = i
			bestSim = sim
			continue
		}
		if sim >= bestSim-0.02 {
			cur := &releases[bestIdx]
			rOfficial := isOfficialAlbum(r)
			curOfficial := isOfficialAlbum(cur)
			if rOfficial != curOfficial {
				if rOfficial {
					bestIdx = i
					bestSim = sim
				}
				continue
			}
			if r.Date != "" && (cur.Date == "" || r.Date < cur.Date) {
				bestIdx = i
				bestSim = sim
			}
		}
	}
	if bestIdx == -1 {
		return nil
	}
	return &releases[bestIdx]
}

func (s *Service) lookupRelease(ctx context.Context, releaseID string) (*releaseLookupResponse, error) {
	lookupURL := fmt.Sprintf("https://musicbrainz.org/ws/2/release/%s?fmt=json&inc=recordings+artist-credits+isrcs", url.PathEscape(releaseID))
	lookupResp, err := s.doRequestWithRetry(ctx, lookupURL)
	if err != nil {
		return nil, err
	}
	defer lookupResp.Body.Close()

	if lookupResp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("MusicBrainz release lookup to %s returned status %d", lookupURL, lookupResp.StatusCode)
	}

	var rel releaseLookupResponse
	if err := json.NewDecoder(lookupResp.Body).Decode(&rel); err != nil {
		return nil, fmt.Errorf("failed to decode release lookup response: %w", err)
	}
	return &rel, nil
}

// GetReleaseRecordingsByArtistAndAlbum finds the best matching MusicBrainz
// release for artistID+album and returns its track recordings, cached in memory.
func (s *Service) GetReleaseRecordingsByArtistAndAlbum(ctx context.Context, artistID, album string) ([]Recording, error) {
	artistID = strings.TrimSpace(artistID)
	cleanedAlbum, _ := s.cleaner.CleanRelease(album)
	cleanedAlbum = strings.TrimSpace(cleanedAlbum)
	if artistID == "" || cleanedAlbum == "" {
		return nil, nil
	}

	cacheKey := "reltracks:" + artistID + "\x00" + normalizeTitleForMatch(cleanedAlbum)
	if recs, found := s.getCacheEntry(cacheKey); found {
		return recs, nil
	}

	query := fmt.Sprintf(`release:"%s" AND arid:%s`, escapeLuceneQuoted(cleanedAlbum), artistID)
	searchURL := fmt.Sprintf("https://musicbrainz.org/ws/2/release?query=%s&fmt=json&limit=5", url.QueryEscape(query))

	resp, err := s.doRequestWithRetry(ctx, searchURL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("MusicBrainz release search to %s returned status %d", searchURL, resp.StatusCode)
	}

	var searchRes releaseSearchResponse
	if err := json.NewDecoder(resp.Body).Decode(&searchRes); err != nil {
		return nil, fmt.Errorf("failed to decode release search response: %w", err)
	}

	picked := s.pickBestReleaseForTracklist(searchRes.Releases, album)
	if picked == nil {
		browseURL := fmt.Sprintf("https://musicbrainz.org/ws/2/release?artist=%s&type=%s&status=official&limit=100&fmt=json&inc=release-groups",
			url.QueryEscape(artistID), url.QueryEscape("album|ep|single"))
		browseResp, browseErr := s.doRequestWithRetry(ctx, browseURL)
		if browseErr == nil {
			defer browseResp.Body.Close()
			if browseResp.StatusCode == http.StatusOK {
				var browseRes releaseSearchResponse
				if decErr := json.NewDecoder(browseResp.Body).Decode(&browseRes); decErr == nil {
					picked = s.pickBestPhoneticRelease(browseRes.Releases, album)
				}
			}
		}
	}
	if picked == nil {
		s.setCacheEntry(cacheKey, nil)
		return nil, nil
	}

	rel, err := s.lookupRelease(ctx, picked.ID)
	if err != nil {
		return nil, err
	}

	relMeta := Release{
		ID:             cmp.Or(rel.ID, picked.ID),
		Title:          cmp.Or(rel.Title, picked.Title),
		Status:         cmp.Or(rel.Status, picked.Status),
		Date:           cmp.Or(rel.Date, picked.Date),
		Country:        cmp.Or(rel.Country, picked.Country),
		Disambiguation: cmp.Or(rel.Disambiguation, picked.Disambiguation),
		ReleaseGroup:   picked.ReleaseGroup,
	}

	var recs []Recording
	for _, m := range rel.Media {
		for _, t := range m.Tracks {
			rec := t.Recording
			if rec.ID == "" {
				continue
			}
			rec.Title = cmp.Or(rec.Title, t.Title)
			rec.Length = cmp.Or(rec.Length, t.Length)
			if len(rec.ArtistCredit) == 0 {
				rec.ArtistCredit = t.ArtistCredit
			}
			if len(rec.Releases) == 0 {
				rec.Releases = []Release{relMeta}
			}
			recs = append(recs, rec)
		}
	}

	s.setCacheEntry(cacheKey, recs)
	return recs, nil
}

// GetPseudoReleaseRecordingsByArtistAndAlbum queries MusicBrainz Pseudo-Releases
// for artistID+album and returns tracklist recordings using the localized/translated
// track titles mapped to canonical recording IDs.
func (s *Service) GetPseudoReleaseRecordingsByArtistAndAlbum(ctx context.Context, artistID, album string) ([]Recording, error) {
	artistID = strings.TrimSpace(artistID)
	cleanedAlbum, _ := s.cleaner.CleanRelease(album)
	cleanedAlbum = strings.TrimSpace(cleanedAlbum)
	if artistID == "" || cleanedAlbum == "" {
		return nil, nil
	}

	cacheKey := "pseudorel:" + artistID + "\x00" + normalizeTitleForMatch(cleanedAlbum)
	if recs, found := s.getCacheEntry(cacheKey); found {
		return recs, nil
	}

	query := fmt.Sprintf(`release:"%s" AND arid:%s AND status:"Pseudo-Release"`, escapeLuceneQuoted(cleanedAlbum), artistID)
	searchURL := fmt.Sprintf("https://musicbrainz.org/ws/2/release?query=%s&fmt=json&limit=5", url.QueryEscape(query))

	resp, err := s.doRequestWithRetry(ctx, searchURL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("MusicBrainz pseudo-release search to %s returned status %d", searchURL, resp.StatusCode)
	}

	var searchRes releaseSearchResponse
	if err := json.NewDecoder(resp.Body).Decode(&searchRes); err != nil {
		return nil, fmt.Errorf("failed to decode pseudo-release search response: %w", err)
	}

	expectedNorm := normalizeTitleForMatch(album)
	cleanedNorm := normalizeTitleForMatch(cleanedAlbum)
	var picked []*Release
	for i := range searchRes.Releases {
		r := &searchRes.Releases[i]
		if r.Status == "Pseudo-Release" && matchesExpectedAlbum(r.Title, expectedNorm, cleanedNorm, &s.cleaner) {
			picked = append(picked, r)
			if len(picked) >= 2 {
				break
			}
		}
	}
	if len(picked) == 0 {
		s.setCacheEntry(cacheKey, nil)
		return nil, nil
	}

	var recs []Recording
	for _, p := range picked {
		rel, err := s.lookupRelease(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		for _, m := range rel.Media {
			for _, t := range m.Tracks {
				rec := t.Recording
				if rec.ID == "" {
					continue
				}
				rec.Title = cmp.Or(t.Title, rec.Title)
				rec.Length = cmp.Or(rec.Length, t.Length)
				if len(rec.ArtistCredit) == 0 {
					rec.ArtistCredit = t.ArtistCredit
				}
				// Clear releases so acceptCandidate hydrates canonical Official releases via rid lookup.
				rec.Releases = nil
				recs = append(recs, rec)
			}
		}
	}

	s.setCacheEntry(cacheKey, recs)
	return recs, nil
}

// BrowseArtistRecordings fetches up to 100 recordings for a known artist MBID,
// cached in memory. Note: MusicBrainz's recording browse endpoint does not
// support inc=releases, so callers that match a recording should look up its
// releases separately if needed.
func (s *Service) BrowseArtistRecordings(ctx context.Context, artistID string) ([]Recording, error) {
	artistID = strings.TrimSpace(artistID)
	if artistID == "" {
		return nil, nil
	}

	cacheKey := "artrecs:" + artistID
	if recs, found := s.getCacheEntry(cacheKey); found {
		return recs, nil
	}

	endpoint := fmt.Sprintf("https://musicbrainz.org/ws/2/recording?artist=%s&limit=100&fmt=json&inc=artist-credits+isrcs", url.QueryEscape(artistID))
	resp, err := s.doRequestWithRetry(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("MusicBrainz artist recordings browse to %s returned status %d", endpoint, resp.StatusCode)
	}

	result, err := decodeResponse(resp, endpoint)
	if err != nil {
		return nil, err
	}

	s.setCacheEntry(cacheKey, result.Recordings)
	return result.Recordings, nil
}

// LookupRecordingByID fetches full search metadata (including releases) for an
// exact recording MBID, cached via searchCache.
func (s *Service) LookupRecordingByID(ctx context.Context, recordingID string) (*Recording, error) {
	recordingID = strings.TrimSpace(recordingID)
	if recordingID == "" {
		return nil, nil
	}
	cacheKey := "rid:" + recordingID
	if recs, found := s.getCacheEntry(cacheKey); found && len(recs) > 0 {
		r := recs[0]
		return &r, nil
	}

	endpoint := buildSearchEndpoint("rid:" + recordingID)
	resp, err := s.doRequestWithRetry(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("MusicBrainz recording rid lookup to %s returned status %d", endpoint, resp.StatusCode)
	}

	result, err := decodeResponse(resp, endpoint)
	if err != nil {
		return nil, err
	}
	if len(result.Recordings) == 0 {
		s.setCacheEntry(cacheKey, nil)
		return nil, nil
	}
	s.setCacheEntry(cacheKey, result.Recordings[:1])
	r := result.Recordings[0]
	return &r, nil
}

type workSearchResponse struct {
	Works []struct {
		ID    string `json:"id"`
		Title string `json:"title"`
		Score int    `json:"score"`
	} `json:"works"`
}

// SearchWorkNativeTitles queries MusicBrainz works (and their aliases) for
// translated Latin titles and returns up to 2 high-scoring non-Latin canonical work titles.
func (s *Service) SearchWorkNativeTitles(ctx context.Context, title string) ([]string, error) {
	cleaned, _ := s.cleaner.CleanRecording(title)
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" {
		return nil, nil
	}

	cacheKey := "work:" + normalizeTitleForMatch(cleaned)
	if cached, found := s.getArtistCacheEntry(cacheKey); found {
		if cached == "" {
			return nil, nil
		}
		return strings.Split(cached, "\x00"), nil
	}

	escaped := escapeLuceneQuoted(cleaned)
	query := fmt.Sprintf(`work:"%s" OR alias:"%s"`, escaped, escaped)
	endpoint := fmt.Sprintf("https://musicbrainz.org/ws/2/work?query=%s&fmt=json&limit=5", url.QueryEscape(query))

	resp, err := s.doRequestWithRetry(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("MusicBrainz work search to %s returned status %d", endpoint, resp.StatusCode)
	}

	var result workSearchResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode work search response from %s: %w", endpoint, err)
	}

	var titles []string
	for _, w := range result.Works {
		t := strings.TrimSpace(w.Title)
		if t == "" || (w.Score > 0 && w.Score < 75) || !hasPhoneticNonLatin(t) {
			continue
		}
		if slices.Contains(titles, t) {
			continue
		}
		titles = append(titles, t)
		if len(titles) >= 2 {
			break
		}
	}

	s.setArtistCacheEntry(cacheKey, strings.Join(titles, "\x00"))
	return titles, nil
}
