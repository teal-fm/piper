package lastfm

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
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
	lastfmAPIBaseURL = "https://ws.audioscrobbler.com/2.0/"
	downloadLimit    = 200
	noTimestampLimit = 5
	// catchUpBudget bounds how long one poll spends saving a backlog for an account.
	catchUpBudget = 20 * time.Second
	// "large" is 174px, which stays sharp on a retina screen in the nav.
	avatarSize = "large"
)

type Service struct {
	db                 *db.DB
	httpClient         *http.Client
	limiter            *rate.Limiter
	apiKey             string
	Usernames          []string
	musicBrainzService *musicbrainz.Service
	atprotoService     *atprotoauth.AuthService
	playingNowService  interface {
		PublishPlayingNow(ctx context.Context, userID int64, track *models.Track) error
		ClearPlayingNow(ctx context.Context, userID int64) error
	}
	lastSeenNowPlaying map[string]Track
	catchUpBudget      time.Duration
	mu                 sync.Mutex
	logger             *log.Logger
}

// FetchUserInfo looks up a Last.fm account's public profile (user.getinfo).
func (l *Service) FetchUserInfo(ctx context.Context, username string) (*UserInfo, error) {
	if username == "" {
		return nil, fmt.Errorf("username cannot be empty")
	}

	params := url.Values{}
	params.Set("method", "user.getinfo")
	params.Set("user", username)
	params.Set("api_key", l.apiKey)
	params.Set("format", "json")

	if err := l.limiter.Wait(ctx); err != nil {
		return nil, fmt.Errorf("rate limiter error: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, lastfmAPIBaseURL+"?"+params.Encode(), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request for %s: %w", username, err)
	}

	resp, err := l.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch user info for %s: %w", username, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("last.fm API error for %s: status %d, body: %s", username, resp.StatusCode, string(bodyBytes))
	}

	var userInfoResp UserInfoResponse
	if err := json.NewDecoder(resp.Body).Decode(&userInfoResp); err != nil {
		return nil, fmt.Errorf("failed to decode user info for %s: %w", username, err)
	}

	return &userInfoResp.User, nil
}

// FetchAvatarURL returns the account's avatar, or an empty string when it has none.
func (l *Service) FetchAvatarURL(ctx context.Context, username string) (string, error) {
	info, err := l.FetchUserInfo(ctx, username)
	if err != nil {
		return "", err
	}
	return info.AvatarURL(avatarSize), nil
}

func NewLastFMService(db *db.DB, apiKey string, musicBrainzService *musicbrainz.Service, atprotoService *atprotoauth.AuthService, playingNowService interface {
	PublishPlayingNow(ctx context.Context, userID int64, track *models.Track) error
	ClearPlayingNow(ctx context.Context, userID int64) error
}) *Service {
	logger := log.New(os.Stdout, "lastfm: ", log.LstdFlags|log.Lmsgprefix)

	return &Service{
		db: db,
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
		// Last.fm unofficial rate limit is ~5 requests per second
		limiter:            rate.NewLimiter(rate.Every(200*time.Millisecond), 1),
		apiKey:             apiKey,
		Usernames:          make([]string, 0),
		atprotoService:     atprotoService,
		musicBrainzService: musicBrainzService,
		playingNowService:  playingNowService,
		lastSeenNowPlaying: make(map[string]Track),
		catchUpBudget:      catchUpBudget,
		mu:                 sync.Mutex{},
		logger:             logger,
	}
}

func (l *Service) loadUsernames() error {
	u, err := l.db.GetAllUsersWithLastFM()
	if err != nil {
		l.logger.Printf("Error loading users with Last.fm from DB: %v", err)
		return fmt.Errorf("failed to load users from database: %w", err)
	}
	usernames := make([]string, len(u))
	for i, user := range u {
		// print out user stuff
		if user.LastFMUsername != nil { // Check if the username is set
			usernames[i] = *user.LastFMUsername
		} else {
			l.logger.Printf("User ID %d has Last.fm enabled but no username set", user.ID)
		}
	}

	// filter empty usernames (shouldn't happen?)
	filteredUsernames := make([]string, 0, len(usernames))
	for _, name := range usernames {
		if name != "" {
			filteredUsernames = append(filteredUsernames, name)
		}
	}

	l.Usernames = filteredUsernames
	l.logger.Printf("Loaded %d Last.fm usernames", len(l.Usernames))

	// prune now-playing state for users no longer tracked
	current := make(map[string]struct{}, len(filteredUsernames))
	for _, name := range filteredUsernames {
		current[name] = struct{}{}
	}
	l.mu.Lock()
	for name := range l.lastSeenNowPlaying {
		if _, ok := current[name]; !ok {
			delete(l.lastSeenNowPlaying, name)
		}
	}
	l.mu.Unlock()

	return nil
}

// getRecentTracks fetches the most recent tracks for a given Last.fm user.
func (l *Service) getRecentTracks(ctx context.Context, username string) (*RecentTracksResponse, error) {
	if username == "" {
		return nil, fmt.Errorf("username cannot be empty")
	}

	if l.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}

	user, err := l.db.GetUserByLastFM(username)
	if err != nil {
		return nil, fmt.Errorf("failed to get user ID for %s: %w", username, err)
	}

	lastKnownTimestamp, err := l.db.GetLastKnownTimestamp(user.ID, db.SourceLastfm)
	if err != nil {
		return nil, fmt.Errorf("failed to get last scrobble timestamp for %s: %w", username, err)
	}

	params := url.Values{}
	params.Set("method", "user.getrecenttracks")
	params.Set("user", username)
	params.Set("api_key", l.apiKey)
	params.Set("format", "json")

	if lastKnownTimestamp == nil {
		// If no timestamp, then just get the {noTimestampLimit} most recent tracks
		l.logger.Printf("no previous scrobble timestamp found for user %s. retrieving last 5 tracks", username)
		params.Set("limit", strconv.Itoa(noTimestampLimit))
	} else {
		// As last.fm returns tracks >= from, this will always return at leastthe user's most recent track, but should
		// cover the (extremely remote) edge case where a user scrobbles multiple tracks within a single second
		l.logger.Printf("retrieving all tracks for %s since last timestamp %s", username, lastKnownTimestamp.Format(time.RFC3339))
		params.Set("limit", strconv.Itoa(downloadLimit))
		params.Set("from", strconv.FormatInt(lastKnownTimestamp.Unix(), 10))
	}

	apiURL := lastfmAPIBaseURL + "?" + params.Encode()

	if err := l.limiter.Wait(ctx); err != nil {
		return nil, fmt.Errorf("rate limiter error: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request for %s: %w", username, err)
	}

	l.logger.Printf("Fetching recent tracks for user: %s", username)
	resp, err := l.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch recent tracks for %s: %w", username, err)
	}
	defer func(Body io.ReadCloser) {
		err := Body.Close()
		if err != nil {
			l.logger.Printf("Error closing response body for %s: %v", username, err)
		}
	}(resp.Body)

	if resp.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(resp.Body)
		// Handle specific Last.fm error codes if necessary
		// e.g., {"error": 6, "message": "User not found"}
		return nil, fmt.Errorf("last.fm API error for %s: status %d, body: %s", username, resp.StatusCode, string(bodyBytes))
	}

	var recentTracksResp RecentTracksResponse
	bodyBytes, err := io.ReadAll(resp.Body) // Read body first for potential decoding errors
	if err != nil {
		return nil, fmt.Errorf("failed to read response body for %s: %w", username, err)
	}
	if err := json.Unmarshal(bodyBytes, &recentTracksResp); err != nil {
		// Log the body content that failed to decode
		l.logger.Printf("Failed to decode response body for %s: %s", username, string(bodyBytes))
		return nil, fmt.Errorf("failed to decode response for %s: %w", username, err)
	}

	if len(recentTracksResp.RecentTracks.Tracks) > 0 {
		l.logger.Printf("Fetched %d tracks for %s. Most recent: %s - %s",
			len(recentTracksResp.RecentTracks.Tracks),
			username,
			recentTracksResp.RecentTracks.Tracks[0].Artist.Text,
			recentTracksResp.RecentTracks.Tracks[0].Name)
	} else {
		l.logger.Printf("No recent tracks found for %s", username)
	}

	return &recentTracksResp, nil
}

func (l *Service) StartListeningTracker(interval time.Duration) {
	if err := l.loadUsernames(); err != nil {
		l.logger.Printf("Failed to perform initial username load: %v", err)
		// Decide if we should proceed without initial load or return error
	}

	if len(l.Usernames) == 0 {
		l.logger.Println("No Last.fm users configured. Tracker will run but fetch cycles will be skipped until users are added.")
	} else {
		l.logger.Printf("Found %d Last.fm users.", len(l.Usernames))
	}

	ticker := time.NewTicker(interval)
	go func() {
		// Initial fetch immediately
		if len(l.Usernames) > 0 {
			l.fetchAllUserTracks(context.Background())
		} else {
			l.logger.Println("Skipping initial fetch cycle as no users are configured.")
		}

		for {
			select {
			case <-ticker.C:
				// refresh usernames periodically from db
				if err := l.loadUsernames(); err != nil {
					l.logger.Printf("Error reloading usernames in ticker: %v", err)
					// Continue ticker loop even if reload fails? Or log and potentially stop?
					continue // Continue for now
				}
				if len(l.Usernames) > 0 {
					l.fetchAllUserTracks(context.Background())
				} else {
					l.logger.Println("No Last.fm users configured. Skipping fetch cycle.")
				}
				// TODO: Implement graceful shutdown using context cancellation
				// case <-ctx.Done():
				//  l.logger.Println("Stopping Last.fm listening tracker.")
				//	ticker.Stop()
				//  return
			}
		}
	}()

	l.logger.Printf("Last.fm Listening Tracker started with interval %v", interval)
}

// fetchAllUserTracks iterates through users and fetches their tracks.
func (l *Service) fetchAllUserTracks(ctx context.Context) {
	l.logger.Printf("Starting fetch cycle for %d users...", len(l.Usernames))
	var wg sync.WaitGroup                             // Use WaitGroup to fetch concurrently (optional)
	fetchErrors := make(chan error, len(l.Usernames)) // Channel for errors

	for _, username := range l.Usernames {
		if ctx.Err() != nil {
			l.logger.Printf("Context cancelled before starting fetch for user %s.", username)
			break // Exit loop if context is cancelled
		}

		wg.Add(1)
		go func(uname string) { // Launch fetch and process in a goroutine per user
			defer wg.Done()
			if ctx.Err() != nil {
				l.logger.Printf("Context cancelled during fetch cycle for user %s.", uname)
				return // Exit goroutine if context is cancelled
			}

			// Fetch slightly more than 1 track to better handle edge cases
			// where the latest is 'now playing' or duplicates exist.
			recentTracks, err := l.getRecentTracks(ctx, uname)
			if err != nil {
				l.logger.Printf("Error fetching tracks for %s: %v", uname, err)
				fetchErrors <- fmt.Errorf("fetch failed for %s: %w", uname, err) // Report error
				return
			}

			if recentTracks == nil || len(recentTracks.RecentTracks.Tracks) == 0 {
				l.logger.Printf("No tracks returned for user %s", uname)
				return
			}

			// Process the fetched tracks
			if err := l.processTracks(ctx, uname, recentTracks.RecentTracks.Tracks); err != nil {
				l.logger.Printf("Error processing tracks for %s: %v", uname, err)
				fetchErrors <- fmt.Errorf("process failed for %s: %w", uname, err) // Report error
			}
		}(username)
	}

	wg.Wait()          // Wait for all goroutines to complete
	close(fetchErrors) // Close the error channel

	// Log any errors that occurred during the fetch cycle
	errorCount := 0
	for err := range fetchErrors {
		l.logger.Printf("Fetch cycle error: %v", err)
		errorCount++
	}

	if errorCount > 0 {
		l.logger.Printf("Finished fetch cycle with %d errors.", errorCount)
	} else {
		l.logger.Println("Finished fetch cycle successfully.")
	}
}

func (l *Service) processTracks(ctx context.Context, username string, tracks []Track) error {
	if l.db == nil {
		return fmt.Errorf("database connection is nil")
	}

	user, err := l.db.GetUserByLastFM(username)
	if err != nil {
		return fmt.Errorf("failed to get user ID for %s: %w", username, err)
	}

	lastKnownTimestamp, err := l.db.GetLastKnownTimestamp(user.ID, db.SourceLastfm)
	if err != nil {
		return fmt.Errorf("failed to get last scrobble timestamp for %s: %w", username, err)
	}

	if lastKnownTimestamp == nil {
		l.logger.Printf("no previous scrobble timestamp found for user %s. processing latest track.", username)
	} else {
		l.logger.Printf("last known scrobble for %s was at %s", username, lastKnownTimestamp.Format(time.RFC3339))
	}

	// handle now playing track separately
	if len(tracks) > 0 && tracks[0].Attr != nil && tracks[0].Attr.NowPlaying == "true" {
		nowPlayingTrack := tracks[0]
		l.logger.Printf("now playing track for %s: %s - %s", username, nowPlayingTrack.Artist.Text, nowPlayingTrack.Name)
		l.mu.Lock()
		lastSeen, existed := l.lastSeenNowPlaying[username]
		changed := !existed || lastSeen.Album != nowPlayingTrack.Album || lastSeen.Name != nowPlayingTrack.Name || lastSeen.Artist != nowPlayingTrack.Artist
		if changed {
			l.lastSeenNowPlaying[username] = nowPlayingTrack
		}
		l.mu.Unlock()

		if !changed {
			l.logger.Printf("current track matches last seen track for %s", username)
		} else {
			l.logger.Printf("current track does not match last seen track for %s", username)
			if l.playingNowService != nil {
				piperTrack := l.convertLastFMTrackToModelsTrack(nowPlayingTrack)
				if err := l.playingNowService.PublishPlayingNow(ctx, user.ID, piperTrack); err != nil {
					l.logger.Printf("Error publishing playing now for user %s: %v", username, err)
				}
			}
		}
	} else {
		// No now playing track - clear playing now status
		l.mu.Lock()
		delete(l.lastSeenNowPlaying, username)
		l.mu.Unlock()
		if l.playingNowService != nil {
			if err := l.playingNowService.ClearPlayingNow(ctx, user.ID); err != nil {
				l.logger.Printf("Error clearing playing now for user %s: %v", username, err)
			}
		}
	}

	// Last.fm lists newest first. Collect dated scrobbles at or after the
	// watermark, then save them oldest first so the watermark only advances
	// past listens that were stored.
	var pending []Track
	for _, track := range tracks {
		if track.Attr != nil && track.Attr.NowPlaying == "true" {
			continue
		}
		if track.Date == nil {
			l.logger.Printf("skipping track without timestamp for %s: %s - %s", username, track.Artist.Text, track.Name)
			continue
		}
		if lastKnownTimestamp != nil && track.Date.Time.Before(*lastKnownTimestamp) {
			break
		}
		pending = append(pending, track)
		// The first sync only imports the latest scrobble.
		if lastKnownTimestamp == nil {
			break
		}
	}

	if len(pending) == 0 {
		l.logger.Printf("no non-now-playing tracks found for user %s.", username)
		return nil
	}

	// Long catch-ups stop after the budget and resume from the new watermark
	// on the next poll, so one account can't hold up the whole cycle.
	budgetCtx, cancel := context.WithTimeout(ctx, l.catchUpBudget)
	defer cancel()

	var (
		processedCount      int
		latestProcessedTime time.Time
	)
	for i := len(pending) - 1; i >= 0; i-- {
		track := pending[i]
		trackTime := track.Date.Time
		identity := lastFMSourceIdentity(track)

		exists, err := l.db.HasLastFMListen(user.ID, identity, track.Name, trackTime)
		if err != nil {
			return fmt.Errorf("failed to check existing scrobble for %s: %w", username, err)
		}
		if exists {
			continue
		}

		if processedCount > 0 && budgetCtx.Err() != nil {
			l.logger.Printf("catch-up budget reached for user %s; %d older scrobble(s) saved, resuming next poll", username, processedCount)
			break
		}

		baseTrack := models.Track{
			Name:           track.Name,
			URL:            track.URL,
			ServiceBaseUrl: "last.fm",
			Album:          track.Album.Text,
			Timestamp:      trackTime,
			Artist: []models.Artist{
				{
					Name: track.Artist.Text,
				},
			},
			// this is submitted after the track has been scrobbled on LFM
			HasStamped: true,
		}

		hydratedTrack := &baseTrack
		if l.musicBrainzService != nil {
			hydrateCtx := budgetCtx
			if processedCount == 0 {
				// Always make progress on the oldest scrobble.
				hydrateCtx = ctx
			}
			var err error
			hydratedTrack, err = musicbrainz.HydrateTrackContext(hydrateCtx, l.musicBrainzService, baseTrack)
			if err != nil {
				if processedCount > 0 && budgetCtx.Err() != nil {
					l.logger.Printf("catch-up budget reached while hydrating for user %s; resuming next poll", username)
					break
				}
				l.logger.Printf("error hydrating track for user %s: %s - %s: %v", username, track.Artist.Text, track.Name, err)
				// we can use the track without MBIDs, it's still valid
				hydratedTrack = &baseTrack
			}
		}
		_, err = l.db.SaveLastFMTrack(user.ID, identity, hydratedTrack)
		if err != nil {
			return err
		}
		l.logger.Printf("Submitting track")
		err = atprotoservice.PublishStoredPlay(ctx, l.db, user.ID, hydratedTrack.PlayID, l.atprotoService)
		if err != nil {
			l.logger.Printf("error submitting track for user %s: %s - %s: %v", username, track.Artist.Text, track.Name, err)
		}
		processedCount++
		latestProcessedTime = trackTime
	}

	if processedCount > 0 {
		l.logger.Printf("processed %d new track(s) for user %s. latest timestamp: %s",
			processedCount, username, latestProcessedTime.Format(time.RFC3339))
	} else {
		l.logger.Printf("no new tracks to process for user %s.", username)
	}

	return nil
}

// lastFMSourceIdentity identifies a scrobble by its second and submitted
// metadata, so distinct tracks sharing a timestamp are both kept.
func lastFMSourceIdentity(track Track) string {
	identity := fmt.Sprintf("%d\x00%s\x00%s\x00%s", track.Date.Time.Unix(), track.Artist.Text, track.Name, track.Album.Text)
	return fmt.Sprintf("lastfm:v1:%x", sha256.Sum256([]byte(identity)))
}

// convertLastFMTrackToModelsTrack converts a Last.fm Track to models.Track format
func (l *Service) convertLastFMTrackToModelsTrack(track Track) *models.Track {
	// Create artist array
	artists := []models.Artist{
		{
			Name: track.Artist.Text,
			// Note: Last.fm doesn't provide MBID in now playing, would need separate lookup
		},
	}

	// Set timestamp to current time for now playing
	timestamp := time.Now()

	piperTrack := &models.Track{
		Name:           track.Name,
		Artist:         artists,
		Album:          track.Album.Text, // Album is a struct with Text field
		Timestamp:      timestamp,
		ServiceBaseUrl: "lastfm",
		HasStamped:     false, // Playing now tracks aren't stamped yet
	}

	// Add URL if available
	if track.URL != "" {
		piperTrack.URL = track.URL
	}

	// Try to extract MBID if available (Last.fm sometimes provides this)
	if track.MBID != "" { // MBID is capitalized
		piperTrack.RecordingMBID = &track.MBID
	}

	return piperTrack
}
