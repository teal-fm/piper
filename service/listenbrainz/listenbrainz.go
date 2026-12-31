package listenbrainz

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/teal-fm/piper/db"
	"github.com/teal-fm/piper/models"
	atprotoauth "github.com/teal-fm/piper/oauth/atproto"
	atprotoservice "github.com/teal-fm/piper/service/atproto"
	"github.com/teal-fm/piper/service/musicbrainz"
	"golang.org/x/time/rate"
)

const (
	defaultAPIURL    = "https://api.listenbrainz.org"
	initialSyncLimit = 25
	updateSyncLimit  = 1000
)

type playingNowPublisher interface {
	PublishPlayingNowWithCID(ctx context.Context, userID int64, track *models.Track) (string, error)
	ClearPlayingNowIfCurrent(ctx context.Context, userID int64, expectedCID string) error
}

type playingNowPublication struct {
	signature string
	cid       string
}

type Service struct {
	db                 *db.DB
	httpClient         *http.Client
	limiter            *rate.Limiter
	apiURL             string
	userAgent          string
	musicBrainzService *musicbrainz.Service
	hydrateTrack       func(context.Context, models.Track) (*models.Track, error)
	atprotoService     *atprotoauth.AuthService
	playingNowService  playingNowPublisher

	mu                 sync.Mutex
	lastSeenNowPlaying map[int64]playingNowPublication
	logger             *log.Logger
}

type listensResponse struct {
	Payload struct {
		Count      int                          `json:"count"`
		UserID     string                       `json:"user_id"`
		PlayingNow bool                         `json:"playing_now"`
		Listens    []models.ListenBrainzPayload `json:"listens"`
	} `json:"payload"`
}

type tokenValidationResponse struct {
	Code     int    `json:"code"`
	Message  string `json:"message"`
	Valid    bool   `json:"valid"`
	UserName string `json:"user_name"`
}

func NewService(database *db.DB, apiURL, userAgent string, musicBrainzService *musicbrainz.Service, atprotoService *atprotoauth.AuthService, playingNowService playingNowPublisher) *Service {
	apiURL = strings.TrimRight(strings.TrimSpace(apiURL), "/")
	if apiURL == "" {
		apiURL = defaultAPIURL
	}
	if strings.TrimSpace(userAgent) == "" {
		userAgent = models.SubmissionAgent + " (https://teal.fm)"
	}

	service := &Service{
		db: database,
		httpClient: &http.Client{
			Timeout: 15 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		// ListenBrainz asks unauthenticated and authenticated clients to stay at
		// or below one API request per second.
		limiter:            rate.NewLimiter(rate.Every(time.Second), 1),
		apiURL:             apiURL,
		userAgent:          userAgent,
		musicBrainzService: musicBrainzService,
		atprotoService:     atprotoService,
		playingNowService:  playingNowService,
		lastSeenNowPlaying: make(map[int64]playingNowPublication),
		logger:             log.New(os.Stdout, "listenbrainz: ", log.LstdFlags|log.Lmsgprefix),
	}
	if musicBrainzService != nil {
		service.hydrateTrack = func(ctx context.Context, track models.Track) (*models.Track, error) {
			return musicbrainz.HydrateTrackContext(ctx, musicBrainzService, track)
		}
	}
	return service
}

// ValidateToken verifies a ListenBrainz token and returns its MusicBrainz ID.
func (s *Service) ValidateToken(ctx context.Context, token string) (string, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return "", errors.New("token cannot be empty")
	}

	var validation tokenValidationResponse
	if err := s.getJSON(ctx, "/1/validate-token", token, nil, &validation); err != nil {
		return "", fmt.Errorf("validating ListenBrainz token: %w", err)
	}
	if !validation.Valid || validation.UserName == "" {
		return "", errors.New("ListenBrainz token is invalid")
	}
	return validation.UserName, nil
}

// StartListeningTracker polls all linked accounts until the process exits.
func (s *Service) StartListeningTracker(interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}

	s.logger.Printf("ListenBrainz listening tracker started with interval %v", interval)
	s.syncAllUsers(context.Background())
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for range ticker.C {
		s.syncAllUsers(context.Background())
	}
}

func (s *Service) syncAllUsers(ctx context.Context) {
	users, err := s.db.GetAllUsersWithListenBrainz()
	if err != nil {
		s.logger.Printf("Could not load linked users: %v", err)
		return
	}

	for _, user := range users {
		if err := s.SyncUser(ctx, user); err != nil {
			s.logger.Printf("Could not sync user %d: %v", user.ID, err)
		}
	}
	s.forgetUnlinked(users)
}

// forgetUnlinked drops transient state for accounts that are no longer linked.
func (s *Service) forgetUnlinked(users []*models.User) {
	linked := make(map[int64]struct{}, len(users))
	for _, user := range users {
		linked[user.ID] = struct{}{}
	}

	s.mu.Lock()
	for userID := range s.lastSeenNowPlaying {
		if _, ok := linked[userID]; !ok {
			delete(s.lastSeenNowPlaying, userID)
		}
	}
	s.mu.Unlock()
}

// SyncUser fetches the account's current listen and all new completed listens.
func (s *Service) SyncUser(ctx context.Context, user *models.User) error {
	if user == nil || user.ListenBrainzUsername == nil || user.ListenBrainzToken == nil {
		return errors.New("user does not have a linked ListenBrainz account")
	}

	var syncErrors []error
	if err := s.syncPlayingNow(ctx, user); err != nil {
		syncErrors = append(syncErrors, err)
	}
	if err := s.syncListens(ctx, user); err != nil {
		syncErrors = append(syncErrors, err)
	}
	return errors.Join(syncErrors...)
}

// UnloadUser drops transient state after an account is unlinked.
func (s *Service) UnloadUser(userID int64) {
	s.mu.Lock()
	delete(s.lastSeenNowPlaying, userID)
	s.mu.Unlock()
}

func (s *Service) syncPlayingNow(ctx context.Context, user *models.User) error {
	if s.playingNowService == nil {
		return nil
	}
	path := "/1/user/" + url.PathEscape(*user.ListenBrainzUsername) + "/playing-now"
	var response listensResponse
	if err := s.getJSON(ctx, path, *user.ListenBrainzToken, nil, &response); err != nil {
		return fmt.Errorf("fetching playing-now listen for %s: %w", *user.ListenBrainzUsername, err)
	}

	if len(response.Payload.Listens) == 0 {
		s.mu.Lock()
		publication, published := s.lastSeenNowPlaying[user.ID]
		s.mu.Unlock()
		if !published {
			return nil
		}
		if err := s.playingNowService.ClearPlayingNowIfCurrent(ctx, user.ID, publication.cid); err != nil {
			s.mu.Lock()
			if s.lastSeenNowPlaying[user.ID] == publication {
				// Retry the clear on an empty poll and republish if the song resumes.
				s.lastSeenNowPlaying[user.ID] = playingNowPublication{cid: publication.cid}
			}
			s.mu.Unlock()
			return fmt.Errorf("clearing playing-now listen for %s: %w", *user.ListenBrainzUsername, err)
		}
		s.mu.Lock()
		if s.lastSeenNowPlaying[user.ID] == publication {
			delete(s.lastSeenNowPlaying, user.ID)
		}
		s.mu.Unlock()
		return nil
	}

	return s.publishPlayingNow(ctx, user, &response.Payload.Listens[0])
}

// publishPlayingNow puts a playing-now listen on the user's profile, unless it's
// the one already there.
func (s *Service) publishPlayingNow(ctx context.Context, user *models.User, listen *models.ListenBrainzPayload) error {
	track := syncedTrack(listen)
	s.enrichTrack(ctx, &track)
	track.HasStamped = false
	signature := nowPlayingSignature(&track)

	s.mu.Lock()
	unchanged := s.lastSeenNowPlaying[user.ID].signature == signature
	s.mu.Unlock()
	if unchanged {
		return nil
	}
	if err := s.db.CheckListenBrainzLink(user); err != nil {
		return err
	}
	cid, err := s.playingNowService.PublishPlayingNowWithCID(ctx, user.ID, &track)
	if err != nil {
		return fmt.Errorf("publishing playing-now listen for %s: %w", *user.ListenBrainzUsername, err)
	}
	s.mu.Lock()
	s.lastSeenNowPlaying[user.ID] = playingNowPublication{signature: signature, cid: cid}
	s.mu.Unlock()
	return nil
}

func (s *Service) syncListens(ctx context.Context, user *models.User) error {
	lastKnown := user.ListenBrainzSyncedAt

	query := url.Values{}
	if lastKnown == nil {
		query.Set("count", strconv.Itoa(initialSyncLimit))
	} else {
		query.Set("count", strconv.Itoa(updateSyncLimit))
		// min_ts is exclusive. Moving the watermark back one second lets us
		// collect another listen that shares the latest stored timestamp.
		query.Set("min_ts", strconv.FormatInt(lastKnown.Unix()-1, 10))
	}

	path := "/1/user/" + url.PathEscape(*user.ListenBrainzUsername) + "/listens"
	var response listensResponse
	if err := s.getJSON(ctx, path, *user.ListenBrainzToken, query, &response); err != nil {
		return fmt.Errorf("fetching listens for %s: %w", *user.ListenBrainzUsername, err)
	}

	listens := response.Payload.Listens
	// Initial linking intentionally imports only the latest 25 listens. For
	// subsequent polls, collect every page before advancing the watermark.
	if lastKnown != nil {
		page := response.Payload.Listens
		var previousOldest int64
		for len(page) >= updateSyncLimit {
			oldest := int64(0)
			for _, listen := range page {
				if listen.ListenedAt != nil && (oldest == 0 || *listen.ListenedAt < oldest) {
					oldest = *listen.ListenedAt
				}
			}
			if oldest == 0 || (previousOldest != 0 && oldest >= previousOldest) {
				return errors.New("ListenBrainz pagination made no progress; keeping sync watermark")
			}
			if oldest < lastKnown.Unix() {
				break
			}
			previousOldest = oldest
			// Include the boundary second again to avoid dropping tied listens.
			query.Del("min_ts")
			query.Set("max_ts", strconv.FormatInt(oldest+1, 10))
			var next listensResponse
			if err := s.getJSON(ctx, path, *user.ListenBrainzToken, query, &next); err != nil {
				return err
			}
			page = next.Payload.Listens
			listens = append(listens, page...)
		}
	}
	sort.SliceStable(listens, func(i, j int) bool {
		if listens[i].ListenedAt == nil {
			return false
		}
		if listens[j].ListenedAt == nil {
			return true
		}
		return *listens[i].ListenedAt < *listens[j].ListenedAt
	})

	// Reserve pre-upgrade keys for explicit listens before matching inferred ones.
	submittedKeys := make(map[string]struct{})
	mappedKeys := make(map[string]struct{})
	inferredMSIDs := make(map[string]string)
	for i := range listens {
		listen := &listens[i]
		if listen.ListenedAt == nil {
			continue
		}
		id := submittedRecordingID(listen)
		if id == "" {
			if listen.RecordingMSID != "" {
				group := listenIdentity(listen, "")
				if previous, exists := inferredMSIDs[group]; !exists {
					inferredMSIDs[group] = listen.RecordingMSID
				} else if previous != listen.RecordingMSID {
					// Distinct MSIDs share this pre-upgrade group.
					inferredMSIDs[group] = ""
				}
			}
			continue
		}
		submittedKeys[listenIdentity(listen, id)] = struct{}{}
		info, mapping := listen.TrackMetadata.AdditionalInfo, listen.TrackMetadata.MBIDMapping
		if info != nil && info.RecordingMSID != nil && *info.RecordingMSID == "" && mapping != nil && mapping.RecordingMBID != "" {
			mappedKeys[listenIdentity(listen, mapping.RecordingMBID)] = struct{}{}
		}
	}

	var newest time.Time
	for i := range listens {
		listen := &listens[i]
		if listen.ListenedAt == nil || listen.TrackMetadata.TrackName == "" || listen.TrackMetadata.ArtistName == "" {
			continue
		}

		track := syncedTrack(listen)
		sourceIdentity := listenSourceIdentity(listen)
		if lastKnown != nil && track.Timestamp.Before(*lastKnown) {
			continue
		}
		if track.Timestamp.After(newest) {
			newest = track.Timestamp
		}

		exists, err := s.hasImportedListen(user.ID, listen, &track, sourceIdentity, submittedKeys, mappedKeys, inferredMSIDs)
		if err != nil {
			return err
		}
		if exists {
			continue
		}

		artistName := ""
		if len(track.Artist) > 0 {
			artistName = track.Artist[0].Name
		}
		if track.RecordingMBID == nil && s.hydrateTrack != nil {
			hydrated, err := s.hydrateTrack(ctx, track)
			if err != nil {
				s.logger.Printf("Could not hydrate %s by %s: %v", track.Name, artistName, err)
			} else if hydrated != nil {
				track = *hydrated
				if len(track.Artist) > 0 {
					artistName = track.Artist[0].Name
				}
			}
		}

		s.enrichTrack(ctx, &track)
		trackID, err := s.db.SaveListenBrainzTrack(user, sourceIdentity, &track)
		if err != nil {
			return fmt.Errorf("saving %s by %s: %w", track.Name, artistName, err)
		}
		if user.ATProtoDID != nil && user.MostRecentAtProtoSessionID != nil && s.atprotoService != nil {
			if err := atprotoservice.PublishStoredPlay(ctx, s.db, user.ID, trackID, s.atprotoService); err != nil {
				s.logger.Printf("Could not submit %s by %s for user %d: %v", track.Name, artistName, user.ID, err)
			}
		}
	}
	if !newest.IsZero() {
		if err := s.db.SaveListenBrainzSyncTimestamp(user, newest); err != nil {
			return err
		}
		advanceUserCursor(user, newest)
	}
	return nil
}

func listenSourceIdentity(listen *models.ListenBrainzPayload) string {
	recording := listen.RecordingMSID
	if recording == "" {
		recording = submittedRecordingID(listen)
	}
	return "v2:" + listenIdentity(listen, recording)
}

func (s *Service) hasImportedListen(userID int64, listen *models.ListenBrainzPayload, track *models.Track, key string, submittedKeys, mappedKeys map[string]struct{}, inferredMSIDs map[string]string) (bool, error) {
	submittedID := submittedRecordingID(listen)
	emptyKey := listenIdentity(listen, "")
	if msid, grouped := inferredMSIDs[emptyKey]; submittedID == "" && listen.RecordingMSID != "" && grouped && msid == "" {
		// An older inferred key can't identify which of these source records
		// was imported. Use the source keys and leave the old row alone.
		return s.db.HasListenBrainzTrack(userID, key, "", "")
	}
	legacySubmittedID := submittedID
	// Older builds let an empty MSID override the submitted recording MBID.
	if info := listen.TrackMetadata.AdditionalInfo; info != nil && info.RecordingMSID != nil {
		legacySubmittedID = *info.RecordingMSID
	}
	legacyKey := listenIdentity(listen, legacySubmittedID)
	if mapping := listen.TrackMetadata.MBIDMapping; legacySubmittedID == "" && mapping != nil {
		legacyKey = listenIdentity(listen, mapping.RecordingMBID)
		_, reservedSubmitted := submittedKeys[legacyKey]
		_, reservedMapping := mappedKeys[legacyKey]
		if reservedSubmitted || (reservedMapping && submittedID == "") {
			legacyKey = ""
		}
	}
	if submittedID != "" && legacyKey == emptyKey {
		legacyKey = ""
	}
	exists, err := s.db.HasListenBrainzTrack(userID, key, listenIdentity(listen, submittedID), legacyKey)
	if err != nil || exists {
		return exists, err
	}
	if legacySubmittedID != "" {
		return false, nil
	}

	// A legacy key may contain a mapping that has changed since import. Only
	// reuse it when the stored recording reconstructs the exact source key.
	legacy, err := s.db.ListenBrainzLegacyIdentities(userID, track)
	if err != nil {
		return false, err
	}
	for _, identity := range legacy {
		if _, reserved := submittedKeys[identity.Key]; reserved {
			continue
		}
		if _, reserved := mappedKeys[identity.Key]; reserved {
			continue
		}
		// An empty key alone doesn't identify a submitted recording.
		if identity.Key == emptyKey && submittedID != "" {
			if identity.RecordingMBID == submittedID {
				return true, nil
			}
			continue
		}
		if identity.Key == listenIdentity(listen, identity.RecordingMBID) {
			return true, nil
		}
	}
	return false, nil
}

func submittedRecordingID(listen *models.ListenBrainzPayload) string {
	if info := listen.TrackMetadata.AdditionalInfo; info != nil {
		if info.RecordingMSID != nil && *info.RecordingMSID != "" {
			return *info.RecordingMSID
		}
		if info.RecordingMBID != nil {
			return *info.RecordingMBID
		}
	}
	return ""
}

func listenIdentity(listen *models.ListenBrainzPayload, recording string) string {
	timestamp := int64(0)
	if listen.ListenedAt != nil {
		timestamp = *listen.ListenedAt
	}
	release := ""
	if listen.TrackMetadata.ReleaseName != nil {
		release = *listen.TrackMetadata.ReleaseName
	}
	identity := fmt.Sprintf("%d\x00%s\x00%s\x00%s\x00%s", timestamp, listen.TrackMetadata.ArtistName, listen.TrackMetadata.TrackName, release, recording)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(identity)))
}

// Synced metadata can identify streaming catalog entries without proving where
// playback occurred. Attribute these listens to the account we fetched them from.
func syncedTrack(listen *models.ListenBrainzPayload) models.Track {
	track := listen.ConvertToTrack()
	track.ServiceBaseUrl = "listenbrainz.org"
	track.URL = ""
	setTrackURL(&track)
	return track
}

func setTrackURL(track *models.Track) {
	if track.RecordingMBID != nil && *track.RecordingMBID != "" {
		track.URL = "https://listenbrainz.org/track/" + url.PathEscape(*track.RecordingMBID) + "/"
	}
}

func (s *Service) enrichTrack(ctx context.Context, track *models.Track) {
	setTrackURL(track)
	if s.musicBrainzService == nil || track.RecordingMBID == nil || *track.RecordingMBID == "" || (track.DurationMs > 0 && track.ISRC != "") {
		return
	}
	recording, err := s.musicBrainzService.RecordingMetadata(ctx, *track.RecordingMBID)
	if err != nil {
		s.logger.Printf("Could not enrich recording %s: %v", *track.RecordingMBID, err)
		return
	}
	if track.DurationMs <= 0 {
		track.DurationMs = int64(recording.Length)
	}
	// Multiple ISRCs can identify different releases of a recording. Do not
	// arbitrarily claim which one was played.
	if track.ISRC == "" && len(recording.ISRCs) == 1 {
		track.ISRC = recording.ISRCs[0]
	}
}

func (s *Service) getJSON(ctx context.Context, path, token string, query url.Values, target any) error {
	if err := ValidateAPIURL(s.apiURL); err != nil {
		return err
	}
	if err := s.limiter.Wait(ctx); err != nil {
		return err
	}

	requestURL := s.apiURL + path
	if len(query) > 0 {
		requestURL += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", s.userAgent)
	if token != "" {
		req.Header.Set("Authorization", "Token "+token)
	}

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("ListenBrainz returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if err := json.NewDecoder(resp.Body).Decode(target); err != nil {
		return fmt.Errorf("decoding ListenBrainz response: %w", err)
	}
	return nil
}

// ValidateAPIURL prevents credentials being sent over plaintext connections.
func ValidateAPIURL(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("ListenBrainz API URL must be an HTTPS URL without credentials, query, or fragment")
	}
	return nil
}

func nowPlayingSignature(track *models.Track) string {
	artist := ""
	if len(track.Artist) > 0 {
		artist = track.Artist[0].Name
	}
	return artist + "\x00" + track.Album + "\x00" + track.Name
}

func advanceUserCursor(user *models.User, timestamp time.Time) {
	if user.ListenBrainzSyncedAt == nil || timestamp.After(*user.ListenBrainzSyncedAt) {
		value := timestamp
		user.ListenBrainzSyncedAt = &value
	}
}
