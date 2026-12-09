package musicbrainz

import (
	"cmp"
	"context"
	"fmt"
	"io"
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
	matcher := newAlbumMatcher(album, &s.cleaner)
	for _, requireOfficial := range []bool{true, false} {
		for i := range releases {
			r := &releases[i]
			if requireOfficial && r.Status != "Official" {
				continue
			}
			if !requireOfficial && r.Status != "" {
				continue
			}
			if matcher.matches(r.Title) {
				return r
			}
		}
	}
	return nil
}

func (s *Service) pickBestPhoneticRelease(releases []Release, album string) *Release {
	queries := buildPhoneticQueries(album, &s.cleaner, true)
	if len(queries) == 0 {
		return nil
	}
	type scoredRelease struct {
		idx      int
		sim      float64
		official bool
		date     string
	}
	var candidates []scoredRelease
	maxSim := 0.0
	for i := range releases {
		r := &releases[i]
		sim, threshold := scorePhoneticTitleMatch(queries, r.Title, &s.cleaner, true)
		if sim < threshold || sim < 0.78 {
			continue
		}
		if sim > maxSim {
			maxSim = sim
		}
		candidates = append(candidates, scoredRelease{
			idx:      i,
			sim:      sim,
			official: isOfficialAlbum(r),
			date:     r.Date,
		})
	}
	if len(candidates) == 0 {
		return nil
	}

	best := candidates[0]
	found := false
	for _, c := range candidates {
		if c.sim < maxSim-0.02 {
			continue
		}
		if !found {
			best = c
			found = true
			continue
		}
		if c.official != best.official {
			if c.official {
				best = c
			}
			continue
		}
		if c.date != best.date {
			if c.date != "" && (best.date == "" || c.date < best.date) {
				best = c
			}
			continue
		}
		if c.sim > best.sim {
			best = c
		}
	}
	return &releases[best.idx]
}

func (s *Service) lookupRelease(ctx context.Context, releaseID string) (*releaseLookupResponse, error) {
	lookupURL := fmt.Sprintf("https://musicbrainz.org/ws/2/release/%s?fmt=json&inc=recordings+artist-credits+isrcs", url.PathEscape(releaseID))
	var rel releaseLookupResponse
	if err := s.fetchMBJSON(ctx, lookupURL, &rel); err != nil {
		return nil, err
	}
	return &rel, nil
}

func collectReleaseTracks(rel *releaseLookupResponse, attachMeta *Release, preferTrackTitle bool) []Recording {
	var recs []Recording
	for _, m := range rel.Media {
		for _, t := range m.Tracks {
			rec := t.Recording
			if rec.ID == "" {
				continue
			}
			if preferTrackTitle {
				rec.Title = cmp.Or(t.Title, rec.Title)
			} else {
				rec.Title = cmp.Or(rec.Title, t.Title)
			}
			rec.Length = cmp.Or(rec.Length, t.Length)
			if len(rec.ArtistCredit) == 0 {
				rec.ArtistCredit = t.ArtistCredit
			}
			if attachMeta != nil {
				if len(rec.Releases) == 0 {
					rec.Releases = []Release{*attachMeta}
				}
			} else {
				// Clear releases so acceptCandidate hydrates canonical Official releases via rid lookup.
				rec.Releases = nil
			}
			recs = append(recs, rec)
		}
	}
	return recs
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
	if recs, found := s.catalogCache.get(cacheKey); found {
		return slices.Clone(recs), nil
	}

	query := fmt.Sprintf(`release:"%s" AND %s`, escapeLuceneQuoted(cleanedAlbum), formatLuceneTerm("arid", artistID))
	searchURL := fmt.Sprintf("https://musicbrainz.org/ws/2/release?query=%s&fmt=json&limit=5", url.QueryEscape(query))

	var searchRes releaseSearchResponse
	if err := s.fetchMBJSON(ctx, searchURL, &searchRes); err != nil {
		return nil, err
	}

	picked := s.pickBestReleaseForTracklist(searchRes.Releases, album)
	if picked == nil {
		browseURL := fmt.Sprintf("https://musicbrainz.org/ws/2/release?artist=%s&type=%s&status=official&limit=100&fmt=json&inc=release-groups",
			url.QueryEscape(artistID), url.QueryEscape("album|ep|single"))
		var browseRes releaseSearchResponse
		if err := s.fetchMBJSON(ctx, browseURL, &browseRes); err != nil {
			return nil, err
		}
		picked = s.pickBestPhoneticRelease(browseRes.Releases, album)
	}
	if picked == nil {
		s.catalogCache.set(cacheKey, nil)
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

	recs := collectReleaseTracks(rel, &relMeta, false)
	s.catalogCache.set(cacheKey, slices.Clone(recs))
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
	if recs, found := s.catalogCache.get(cacheKey); found {
		return slices.Clone(recs), nil
	}

	query := fmt.Sprintf(`release:"%s" AND %s AND status:"Pseudo-Release"`, escapeLuceneQuoted(cleanedAlbum), formatLuceneTerm("arid", artistID))
	searchURL := fmt.Sprintf("https://musicbrainz.org/ws/2/release?query=%s&fmt=json&limit=5", url.QueryEscape(query))

	var searchRes releaseSearchResponse
	if err := s.fetchMBJSON(ctx, searchURL, &searchRes); err != nil {
		return nil, err
	}

	matcher := newAlbumMatcher(album, &s.cleaner)
	var picked []*Release
	for i := range searchRes.Releases {
		r := &searchRes.Releases[i]
		if r.Status == "Pseudo-Release" && matcher.matches(r.Title) {
			picked = append(picked, r)
			if len(picked) >= 2 {
				break
			}
		}
	}
	if len(picked) == 0 {
		s.catalogCache.set(cacheKey, nil)
		return nil, nil
	}

	var recs []Recording
	for _, p := range picked {
		rel, err := s.lookupRelease(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		recs = append(recs, collectReleaseTracks(rel, nil, true)...)
	}

	s.catalogCache.set(cacheKey, slices.Clone(recs))
	return recs, nil
}

// BrowseArtistRecordings fetches up to 100 recordings for a known artist MBID,
// cached in memory.
func (s *Service) BrowseArtistRecordings(ctx context.Context, artistID string) ([]Recording, error) {
	artistID = strings.TrimSpace(artistID)
	if artistID == "" {
		return nil, nil
	}

	cacheKey := "artrecs:" + artistID
	if recs, found := s.catalogCache.get(cacheKey); found {
		return slices.Clone(recs), nil
	}

	endpoint := fmt.Sprintf("https://musicbrainz.org/ws/2/recording?artist=%s&limit=100&fmt=json&inc=artist-credits+isrcs", url.QueryEscape(artistID))
	var result SearchResponse
	if err := s.fetchMBJSON(ctx, endpoint, &result); err != nil {
		return nil, err
	}

	s.catalogCache.set(cacheKey, slices.Clone(result.Recordings))
	return result.Recordings, nil
}

func cleanMBID(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) >= 5 && strings.EqualFold(s[:5], "mbid:") {
		s = strings.TrimSpace(s[5:])
	}
	if len(s) >= 2 && s[0] == '{' && s[len(s)-1] == '}' {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}

func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < 36; i++ {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
			if !isHex {
				return false
			}
		}
	}
	return true
}

func (s *Service) lookupRecordingDirect(ctx context.Context, recordingID string) (*Recording, error) {
	endpoint := "https://musicbrainz.org/ws/2/recording/" + url.PathEscape(recordingID) + "?fmt=json&inc=artist-credits+releases+release-groups+isrcs"
	resp, err := s.doRequestWithRetry(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		return nil, nil
	}
	var recording Recording
	if err := decodeBoundedJSON(resp, endpoint, "MusicBrainz", &recording); err != nil {
		return nil, err
	}
	if recording.ID == "" {
		return nil, nil
	}
	return &recording, nil
}

// LookupRecordingByID fetches full search metadata (including releases) for an
// exact recording MBID, cached in memory including negative misses.
func (s *Service) LookupRecordingByID(ctx context.Context, recordingID string) (*Recording, error) {
	return s.lookupRecordingByMBID(ctx, recordingID, false)
}

// LookupRecordingByMBID resolves a client-supplied MBID that may identify either
// a recording (rid) or a release track (tid), falling back to a direct recording
// lookup for merged UUIDs.
func (s *Service) LookupRecordingByMBID(ctx context.Context, mbid string) (*Recording, error) {
	return s.lookupRecordingByMBID(ctx, mbid, true)
}

func (s *Service) lookupRecordingByMBID(ctx context.Context, recordingID string, includeTrackID bool) (*Recording, error) {
	recordingID = cleanMBID(recordingID)
	if recordingID == "" {
		return nil, nil
	}
	uuid := isUUID(recordingID)
	if uuid {
		recordingID = strings.ToLower(recordingID)
	}
	cachePrefix := "rid:"
	if includeTrackID {
		cachePrefix = "mbid:"
	}
	cacheKey := cachePrefix + recordingID
	if rec, found := s.recordingCache.get(cacheKey); found {
		if rec == nil {
			return nil, nil
		}
		copied := *rec
		return &copied, nil
	}

	query := formatLuceneTerm("rid", recordingID)
	if includeTrackID {
		query += " OR " + formatLuceneTerm("tid", recordingID)
	}
	endpoint := buildSearchEndpoint(query)
	var result SearchResponse
	if err := s.fetchMBJSON(ctx, endpoint, &result); err != nil {
		return nil, err
	}
	if len(result.Recordings) > 0 {
		picked := result.Recordings[0]
		for i := range result.Recordings {
			if strings.EqualFold(result.Recordings[i].ID, recordingID) {
				picked = result.Recordings[i]
				break
			}
		}
		stored := picked
		s.recordingCache.set(cacheKey, &stored)
		ret := picked
		return &ret, nil
	}
	if uuid {
		rec, err := s.lookupRecordingDirect(ctx, recordingID)
		if err != nil {
			return nil, err
		}
		if rec != nil {
			stored := *rec
			s.recordingCache.set(cacheKey, &stored)
			ret := *rec
			return &ret, nil
		}
	}
	s.recordingCache.set(cacheKey, nil)
	return nil, nil
}

type workSearchResponse struct {
	Works []struct {
		ID    string `json:"id"`
		Title string `json:"title"`
		Score *int   `json:"score"`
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
	if cached, found := s.workTitleCache.get(cacheKey); found {
		return slices.Clone(cached), nil
	}

	escaped := escapeLuceneQuoted(cleaned)
	query := fmt.Sprintf(`work:"%s" OR alias:"%s"`, escaped, escaped)
	endpoint := fmt.Sprintf("https://musicbrainz.org/ws/2/work?query=%s&fmt=json&limit=5", url.QueryEscape(query))

	var result workSearchResponse
	if err := s.fetchMBJSON(ctx, endpoint, &result); err != nil {
		return nil, err
	}

	var titles []string
	for _, w := range result.Works {
		t := strings.TrimSpace(w.Title)
		if t == "" || (w.Score != nil && *w.Score < 75) || !hasPhoneticNonLatin(t) {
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

	s.workTitleCache.set(cacheKey, slices.Clone(titles))
	return titles, nil
}
