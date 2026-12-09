package musicbrainz

import (
	"cmp"
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/teal-fm/piper/models"
)

const maxExploratoryMBRequests = 22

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

type hydrateSession struct {
	parentCtx          context.Context
	ctx                context.Context
	mb                 *Service
	track              models.Track
	artistArray        []string
	joinedArtists      string
	hasPrimaryArtist   bool
	displayTitle       string
	rankTrack          models.Track
	bestResult         *Recording
	fallbackCandidates []Recording
	lastErr            error
	arids              []string
	artistLookedUp     bool
	mbStopped          bool
	deezerISRC         string
}

func newHydrateSession(parentCtx, ctx context.Context, mb *Service, track models.Track) *hydrateSession {
	artistArray := make([]string, len(track.Artist))
	for i, a := range track.Artist {
		artistArray[i] = a.Name
	}

	displayTitle := track.Name
	if isYouTubeSource(track) {
		if stripped, ok := mb.cleaner.StripTrailingRomanization(track.Name); ok {
			displayTitle = stripped
		}
	}

	rankTrack := track
	rankTrack.Name = displayTitle

	return &hydrateSession{
		parentCtx:        parentCtx,
		ctx:              ctx,
		mb:               mb,
		track:            track,
		artistArray:      artistArray,
		joinedArtists:    strings.Join(artistArray, ", "),
		hasPrimaryArtist: len(artistArray) > 0 && strings.TrimSpace(artistArray[0]) != "",
		displayTitle:     displayTitle,
		rankTrack:        rankTrack,
	}
}

func (s *hydrateSession) canContinueMB() bool {
	return s.ctx.Err() == nil && !s.mbStopped && s.bestResult == nil
}

func (s *hydrateSession) handleError(err error, contextFmt string, args ...any) {
	if err == nil {
		return
	}
	if errors.Is(err, errMBBudgetExhausted) {
		s.mbStopped = true
		return
	}
	if errors.Is(err, errMBLimiterDeadline) {
		s.mbStopped = true
		s.lastErr = err
		return
	}
	s.lastErr = err
	if contextFmt != "" {
		s.mb.logger.Printf(contextFmt+": %v", append(args, err)...)
	}
}

func (s *hydrateSession) addFallbackCandidate(cand *Recording) {
	if cand == nil {
		return
	}
	for i := range s.fallbackCandidates {
		if s.fallbackCandidates[i].ID == cand.ID {
			return
		}
	}
	s.fallbackCandidates = append(s.fallbackCandidates, *cand)
}

func (s *hydrateSession) acceptCandidate(candidate *Recording, checkTrack models.Track, hydrate bool) {
	if candidate == nil {
		return
	}
	if hydrate && len(candidate.Releases) == 0 {
		fullRec, err := s.mb.LookupRecordingByID(s.ctx, candidate.ID)
		if err != nil {
			s.handleError(err, "Recording rid lookup failed for %s", candidate.ID)
			return
		}
		if fullRec == nil {
			return
		}
		candidate = fullRec
	}

	s.lastErr = nil
	if isLowConfidenceRecording(candidate, checkTrack, &s.mb.cleaner) {
		s.addFallbackCandidate(candidate)
		return
	}
	s.bestResult = candidate
}

func (s *hydrateSession) runSearch(ctx context.Context, params SearchParams, checkTrack models.Track) {
	if ctx.Err() != nil {
		return
	}
	res, err := s.mb.SearchMusicBrainz(ctx, params)
	if err != nil {
		s.handleError(err, "MusicBrainz search failed (%+v)", params)
		return
	}
	s.lastErr = nil
	if candidate := selectBestRecording(res, checkTrack, &s.mb.cleaner); candidate != nil {
		s.acceptCandidate(candidate, checkTrack, false)
	}
}

func (s *hydrateSession) trySearch(params SearchParams, checkTrack models.Track, hasExplicitVariant bool) {
	if !s.canContinueMB() {
		return
	}
	if hasExplicitVariant && params.Track != "" {
		rawParams := params
		rawParams.RawTrack = true
		s.runSearch(s.ctx, rawParams, checkTrack)
		if !s.canContinueMB() {
			return
		}
	}
	s.runSearch(s.ctx, params, checkTrack)
}

func (s *hydrateSession) ensureArtistMBIDs() {
	if !s.hasPrimaryArtist || s.artistLookedUp || !s.canContinueMB() {
		return
	}
	resolvedIDs, err := s.mb.SearchArtistMBIDs(s.ctx, s.artistArray[0])
	if err != nil {
		s.handleError(err, "Artist alias lookup failed for %q", s.artistArray[0])
		return
	}
	s.arids = resolvedIDs
	s.artistLookedUp = true
}

func (s *hydrateSession) searchByArtistIDs(title string, maxArids int, includeRelease, hasExplicitVariant bool, checkTrack models.Track) {
	if !s.canContinueMB() || len(s.arids) == 0 {
		return
	}
	limit := min(maxArids, len(s.arids))
	for _, aid := range s.arids[:limit] {
		if !s.canContinueMB() {
			break
		}
		if includeRelease && s.track.Album != "" {
			s.trySearch(SearchParams{
				Track:    title,
				ArtistID: aid,
				Release:  s.track.Album,
			}, checkTrack, hasExplicitVariant)
		}
		if s.canContinueMB() {
			s.trySearch(SearchParams{
				Track:    title,
				ArtistID: aid,
			}, checkTrack, hasExplicitVariant)
		}
		if s.bestResult != nil {
			break
		}
	}
}

func (s *hydrateSession) searchTiers2To4(title string, fullAridScan bool) {
	checkTrack := s.track
	checkTrack.Name = title

	cleanedTitle, _ := s.mb.cleaner.CleanRecording(title)
	hasExplicitVariant := unwantedVariantRegexp.MatchString(normalizeTitleForMatch(title)) &&
		normalizeTitleForMatch(cleanedTitle) != normalizeTitleForMatch(title)

	// Tier 2: full search query with track, artist, and release.
	s.trySearch(SearchParams{
		Track:   title,
		Artist:  s.joinedArtists,
		Release: s.track.Album,
	}, checkTrack, hasExplicitVariant)

	// Tier 3: retry without release when album metadata differs (e.g. Deluxe/Remastered/compilation).
	if s.canContinueMB() && s.track.Album != "" {
		s.trySearch(SearchParams{
			Track:  title,
			Artist: s.joinedArtists,
		}, checkTrack, hasExplicitVariant)
	}

	// Tier 4: resolve artist MBID(s) via alias lookup and search by arid.
	if s.canContinueMB() && s.hasPrimaryArtist {
		s.ensureArtistMBIDs()
		aridLimit := 2
		if fullAridScan {
			aridLimit = len(s.arids)
		}
		s.searchByArtistIDs(title, aridLimit, fullAridScan, hasExplicitVariant, checkTrack)
	}
}

func (s *hydrateSession) alternateSearchTitles() []string {
	var titles []string
	add := func(t string) {
		t = strings.TrimSpace(t)
		if t != "" && !strings.EqualFold(t, s.displayTitle) && !slices.Contains(titles, t) {
			titles = append(titles, t)
		}
	}

	if native, ok := s.mb.cleaner.StripTrailingLatinParen(s.displayTitle); ok {
		add(native)
	}
	if native, ok := s.mb.cleaner.StripTrailingRomanization(s.displayTitle); ok {
		add(native)
	}
	if native, ok := s.mb.cleaner.ExtractTrailingNativeTitle(s.displayTitle); ok {
		add(native)
	}
	if m := untitledSubtitleRegexp.FindStringSubmatch(s.displayTitle); len(m) == 2 {
		add(m[1])
	}
	return titles
}

func (s *hydrateSession) searchPhoneticCatalogTier() {
	if !s.canContinueMB() || len(s.arids) == 0 || !isMostlyLatin(s.displayTitle) {
		return
	}
	for _, aid := range s.arids {
		if !s.canContinueMB() {
			break
		}
		if s.track.Album != "" {
			relRecs, err := s.mb.GetReleaseRecordingsByArtistAndAlbum(s.ctx, aid, s.track.Album)
			if err != nil {
				s.handleError(err, "Release tracklist lookup failed for arid=%s album=%q", aid, s.track.Album)
			} else if candidate := matchRecordingPhonetically(relRecs, s.rankTrack, &s.mb.cleaner); candidate != nil {
				s.acceptCandidate(candidate, s.rankTrack, true)
			}
		}
		if s.canContinueMB() {
			artRecs, err := s.mb.BrowseArtistRecordings(s.ctx, aid)
			if err != nil {
				s.handleError(err, "Artist recordings browse failed for arid=%s", aid)
			} else if candidate := matchRecordingPhonetically(artRecs, s.rankTrack, &s.mb.cleaner); candidate != nil {
				s.acceptCandidate(candidate, s.rankTrack, true)
			}
		}
		if s.bestResult != nil {
			break
		}
	}
}

func (s *hydrateSession) searchWorkAliasTier() {
	if !s.canContinueMB() || len(s.arids) == 0 || !isMostlyLatin(s.displayTitle) {
		return
	}
	nativeTitles, err := s.mb.SearchWorkNativeTitles(s.ctx, s.displayTitle)
	if err != nil {
		s.handleError(err, "Work alias lookup failed for %q", s.displayTitle)
		return
	}
	for _, nt := range nativeTitles {
		if !s.canContinueMB() {
			break
		}
		workRankTrack := s.track
		workRankTrack.Name = nt
		s.searchByArtistIDs(nt, 2, true, false, workRankTrack)
		if s.bestResult != nil {
			break
		}
	}
}

func (s *hydrateSession) searchPseudoReleaseTier() {
	if !s.canContinueMB() || len(s.arids) == 0 || s.track.Album == "" || !isMostlyLatin(s.displayTitle) {
		return
	}
	for _, aid := range s.arids[:min(2, len(s.arids))] {
		if !s.canContinueMB() {
			break
		}
		pseudoRecs, err := s.mb.GetPseudoReleaseRecordingsByArtistAndAlbum(s.ctx, aid, s.track.Album)
		if err != nil {
			s.handleError(err, "Pseudo-release tracklist lookup failed for arid=%s album=%q", aid, s.track.Album)
			continue
		}
		if candidate := matchRecordingPhonetically(pseudoRecs, s.rankTrack, &s.mb.cleaner); candidate != nil {
			s.acceptCandidate(candidate, s.rankTrack, true)
		}
		if s.bestResult != nil {
			break
		}
	}
}

func (s *hydrateSession) searchReleaseScopedTier() {
	if !s.canContinueMB() || s.track.Album == "" || (s.hasPrimaryArtist && !s.artistLookedUp) {
		return
	}
	cleanedAlbum, _ := s.mb.cleaner.CleanRelease(s.track.Album)
	if isGenericAlbumName(cleanedAlbum) {
		return
	}
	relRes, err := s.mb.SearchMusicBrainz(s.ctx, SearchParams{
		Track:   s.displayTitle,
		Release: s.track.Album,
	})
	if err != nil {
		s.handleError(err, "Release-scoped search failed for track=%q release=%q", s.displayTitle, s.track.Album)
		return
	}
	if cand := qualifiesReleaseScopedCandidate(relRes, s.rankTrack, &s.mb.cleaner); cand != nil {
		s.bestResult = cand
		s.lastErr = nil
	}
}

func (s *hydrateSession) lookupByISRC(isrc string) (*Recording, error) {
	isrcRes, err := s.mb.SearchMusicBrainz(withMBBudgetBypass(s.ctx), SearchParams{ISRC: isrc})
	if err != nil {
		return nil, err
	}
	return selectBestRecording(isrcRes, s.rankTrack, &s.mb.cleaner), nil
}

func (s *hydrateSession) searchDeezerISRCTier() {
	if s.bestResult != nil || s.ctx.Err() != nil || s.track.ISRC != "" || s.displayTitle == "" || !s.hasPrimaryArtist {
		return
	}
	isrc, err := s.mb.lookupDeezerISRC(s.ctx, s.displayTitle, s.joinedArtists, s.track.Album, s.track.DurationMs)
	if err != nil {
		s.mb.logger.Printf("Deezer ISRC lookup failed for %q - %q: %v", s.joinedArtists, s.displayTitle, err)
		return
	}
	if isrc == "" {
		return
	}
	s.deezerISRC = isrc
	candidate, err := s.lookupByISRC(s.deezerISRC)
	if err != nil {
		s.mb.logger.Printf("MusicBrainz ISRC lookup (via Deezer %s) failed: %v", s.deezerISRC, err)
		return
	}
	if candidate != nil {
		s.bestResult = candidate
		s.lastErr = nil
	}
}

func allArtistsHaveMBID(artists []models.Artist) bool {
	if len(artists) == 0 {
		return false
	}
	for _, a := range artists {
		if a.MBID == nil || cleanMBID(*a.MBID) == "" {
			return false
		}
	}
	return true
}

// NeedsHydration reports whether a track is missing MusicBrainz identifiers or duration.
func NeedsHydration(track models.Track) bool {
	if track.RecordingMBID == nil || cleanMBID(*track.RecordingMBID) == "" {
		return true
	}
	if track.ReleaseMBID == nil || cleanMBID(*track.ReleaseMBID) == "" {
		return true
	}
	if track.DurationMs <= 0 {
		return true
	}
	return !allArtistsHaveMBID(track.Artist)
}

func (s *hydrateSession) buildResult() (*models.Track, error) {
	if s.bestResult == nil && s.parentCtx.Err() != nil {
		return nil, s.parentCtx.Err()
	}

	if s.bestResult == nil && len(s.fallbackCandidates) > 0 && s.parentCtx.Err() == nil {
		if bestFallback := selectBestRecording(s.fallbackCandidates, s.rankTrack, &s.mb.cleaner); bestFallback != nil {
			s.bestResult = bestFallback
			s.lastErr = nil
		}
	}

	if s.bestResult == nil {
		if s.ctx.Err() != nil {
			return nil, s.ctx.Err()
		}
		if s.lastErr != nil {
			return nil, s.lastErr
		}
		return nil, errors.New("no results found")
	}

	firstResultAlbum := s.mb.GetBestRelease(s.bestResult.Releases, s.bestResult.Title, s.track.Album)

	var firstISRC string
	if len(s.bestResult.ISRCs) > 0 {
		firstISRC = s.bestResult.ISRCs[0]
	}

	var artists []models.Artist
	if len(s.bestResult.ArtistCredit) > 0 {
		artists = make([]models.Artist, len(s.bestResult.ArtistCredit))
		for i, a := range s.bestResult.ArtistCredit {
			artists[i] = models.Artist{
				Name: a.Name,
				ID:   a.Artist.ID,
				MBID: &a.Artist.ID,
			}
		}
	} else {
		artists = slices.Clone(s.track.Artist)
	}

	resTrack := models.Track{
		HasStamped:     s.track.HasStamped,
		PlayID:         s.track.PlayID,
		Name:           s.displayTitle,
		URL:            s.track.URL,
		ServiceBaseUrl: s.track.ServiceBaseUrl,
		RecordingMBID:  &s.bestResult.ID,
		ISRC:           cmp.Or(s.track.ISRC, firstISRC, s.deezerISRC),
		Timestamp:      s.track.Timestamp,
		ProgressMs:     s.track.ProgressMs,
		DurationMs:     cmp.Or(s.track.DurationMs, int64(s.bestResult.Length)),
		Artist:         artists,
	}

	if s.track.ReleaseMBID != nil {
		if explicitRelease := cleanMBID(*s.track.ReleaseMBID); explicitRelease != "" {
			resTrack.ReleaseMBID = &explicitRelease
			resTrack.Album = s.track.Album
			if resTrack.Album == "" && firstResultAlbum != nil {
				resTrack.Album = firstResultAlbum.Title
			}
			return &resTrack, nil
		}
	}
	if firstResultAlbum != nil {
		resTrack.Album = firstResultAlbum.Title
		resTrack.ReleaseMBID = &firstResultAlbum.ID
	} else {
		resTrack.Album = s.track.Album
	}

	return &resTrack, nil
}

// HydrateTrack enriches track metadata from MusicBrainz (and Deezer as a last resort).
func HydrateTrack(mb *Service, track models.Track) (*models.Track, error) {
	return HydrateTrackContext(context.Background(), mb, track)
}

// HydrateTrackContext enriches track metadata from MusicBrainz while honoring caller cancellation.
func HydrateTrackContext(parentCtx context.Context, mb *Service, track models.Track) (*models.Track, error) {
	if mb == nil {
		return nil, errors.New("musicbrainz service is nil")
	}
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	if err := parentCtx.Err(); err != nil {
		return nil, err
	}

	timeout := mb.hydrateTimeout
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	budgetCtx := withMBRequestBudget(parentCtx, maxExploratoryMBRequests)
	ctx, cancel := context.WithTimeout(budgetCtx, timeout)
	defer cancel()

	s := newHydrateSession(parentCtx, ctx, mb, track)

	// Tier 0: Direct MBID lookup when a caller supplied one (for example, Last.fm
	// submissions whose mbid may be either a recording MBID or a track MBID and
	// still lack artist/release MBIDs).
	if track.RecordingMBID != nil {
		if recID := cleanMBID(*track.RecordingMBID); recID != "" {
			cand, err := mb.LookupRecordingByMBID(ctx, recID)
			if err != nil {
				s.handleError(err, "Recording MBID lookup failed for %s", recID)
			} else if cand != nil {
				s.bestResult = cand
				s.lastErr = nil
			}
		}
	}

	// Tier 1: ISRC-only lookup (ISRCs uniquely identify recordings regardless of script/language).
	if s.canContinueMB() && track.ISRC != "" {
		cand, err := s.lookupByISRC(track.ISRC)
		if err != nil {
			mb.logger.Printf("ISRC lookup failed for %s, falling back to full query: %v", track.ISRC, err)
		} else if cand != nil {
			s.bestResult = cand
		}
	}

	if s.canContinueMB() {
		s.searchTiers2To4(s.displayTitle, true)
	}

	for _, altTitle := range s.alternateSearchTitles() {
		if !s.canContinueMB() {
			break
		}
		s.searchTiers2To4(altTitle, false)
	}

	s.searchPhoneticCatalogTier()
	s.searchWorkAliasTier()
	s.searchPseudoReleaseTier()
	s.searchReleaseScopedTier()
	s.searchDeezerISRCTier()

	return s.buildResult()
}
