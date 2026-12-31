package spotify

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spf13/viper"
	"github.com/teal-fm/piper/db"
	"github.com/teal-fm/piper/models"
	atprotoauth "github.com/teal-fm/piper/oauth/atproto"
	atprotoservice "github.com/teal-fm/piper/service/atproto"
	"github.com/teal-fm/piper/service/musicbrainz"
	"github.com/teal-fm/piper/session"
)

// Maximum delta time to add per poll cycle (prevents spurious accumulation if polling is delayed)
const maxDeltaMs int64 = 30000

// Maximum delta time that can be skipped upon first appearance of a track.
const maxSkipDeltaMs int64 = 30000

const (
	tokenURL            = "https://accounts.spotify.com/api/token"
	currentlyPlayingURL = "https://api.spotify.com/v1/me/player/currently-playing"
	tracksURL           = "https://api.spotify.com/v1/tracks/"
)

// defaultRateLimitWait is used when a 429 has no usable Retry-After. Spotify
// counts requests over a rolling 30 second window.
const defaultRateLimitWait = 30 * time.Second

// maxRateLimitWait caps Retry-After, so a bad value can't stop polling for good.
const maxRateLimitWait = 24 * time.Hour

// errRateLimited is returned while Spotify has asked us to wait.
var errRateLimited = errors.New("spotify rate limit in effect")

// userPlayState tracks the listening state for a user, including accumulated
// listening time per track
type userPlayState struct {
	track         *models.Track // Full track info for now-playing and stamping
	accumulatedMs int64         // Accumulated listening time in ms
	lastPollTime  time.Time     // When we last polled (for delta calculation)
	hasStamped    bool          // Whether we've stamped this "play cycle"
	isPaused      bool          // Whether currently paused
}

// SpotifyTrackResponse contains track info and playback state from Spotify
type SpotifyTrackResponse struct {
	Track     *models.Track
	IsPlaying bool
}

// stateAction describes what external actions to take after state computation
type stateAction struct {
	clearNowPlaying   bool
	publishNowPlaying bool
	stampTrack        bool
	track             *models.Track
	accumulatedMs     int64
}

type Service struct {
	DB                 *db.DB
	atprotoAuthService *atprotoauth.AuthService // Added field
	mb                 *musicbrainz.Service     // Added field
	playingNowService  interface {
		PublishPlayingNow(ctx context.Context, userID int64, track *models.Track) error
		ClearPlayingNow(ctx context.Context, userID int64) error
	} // Added field for playing now service
	userPlayStates map[int64]*userPlayState
	userTokens     map[int64]string
	// When each endpoint may be called again after a 429. The limit is on the
	// app rather than the user, but some endpoints also have their own.
	rateLimitedUntil map[string]time.Time
	httpClient       *http.Client
	mu               sync.RWMutex
	logger           *log.Logger
}

func NewSpotifyService(database *db.DB, atprotoAuthService *atprotoauth.AuthService, musicBrainzService *musicbrainz.Service, playingNowService interface {
	PublishPlayingNow(ctx context.Context, userID int64, track *models.Track) error
	ClearPlayingNow(ctx context.Context, userID int64) error
}) *Service {
	logger := log.New(os.Stdout, "spotify: ", log.LstdFlags|log.Lmsgprefix)

	return &Service{
		DB:                 database,
		atprotoAuthService: atprotoAuthService,
		mb:                 musicBrainzService,
		playingNowService:  playingNowService,
		userPlayStates:     make(map[int64]*userPlayState),
		userTokens:         make(map[int64]string),
		rateLimitedUntil:   make(map[string]time.Time),
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
		logger: logger,
	}
}

func (s *Service) SetAccessToken(token string, refreshToken string, userId int64) (int64, error) {
	userID, err := s.identifyAndStoreUser(token, refreshToken, userId)
	if err != nil {
		s.logger.Printf("Error identifying and storing user: %v", err)
		return 0, err
	}
	return userID, nil
}

func (s *Service) identifyAndStoreUser(token string, refreshToken string, userId int64) (int64, error) {
	userProfile, err := s.fetchSpotifyProfile(token)
	if err != nil {
		s.logger.Printf("Error fetching Spotify profile: %v", err)
		return 0, err
	}

	s.logger.Printf("uid: %d", userId)

	user, err := s.DB.GetUserBySpotifyID(userProfile.ID)
	if err != nil {
		// This error might mean DB connection issue, not just user not found.
		s.logger.Printf("Error checking for user by Spotify ID %s: %v", userProfile.ID, err)
		return 0, err
	}

	tokenExpiryTime := time.Now().UTC().Add(1 * time.Hour) // Spotify tokens last ~1 hour

	// We don't intend users to log in via spotify!
	if user == nil {
		if userId == 0 {
			s.logger.Printf("User does not seem to exist")
			return 0, fmt.Errorf("user does not seem to exist")
		}

		// overwrite prev user
		user, err = s.DB.AddSpotifySession(userId, userProfile.DisplayName, userProfile.Email, userProfile.ID, token, refreshToken, tokenExpiryTime)
		if err != nil {
			s.logger.Printf("Error adding Spotify session for user ID %d: %v", userId, err)
			return 0, err
		}
	} else {
		err = s.DB.UpdateUserToken(user.ID, token, refreshToken, tokenExpiryTime)
		if err != nil {
			s.logger.Printf("Error updating user token for user ID %d: %v", user.ID, err)
			return 0, err
		}
		s.logger.Printf("Updated token for existing user: %s (ID: %d)", *user.Username, user.ID)
	}
	if user == nil {
		return 0, fmt.Errorf("user does not seem to exist")
	}

	user.AccessToken = &token
	user.TokenExpiry = &tokenExpiryTime

	s.mu.Lock()
	s.userTokens[user.ID] = token
	s.mu.Unlock()

	s.logger.Printf("User authenticated via Spotify: %s (ID: %d)", *user.Username, user.ID)
	return user.ID, nil
}

type spotifyProfile struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	Email       string `json:"email"`
}

func (s *Service) LoadAllUsers() error {
	users, err := s.DB.GetAllActiveUsers()
	if err != nil {
		return fmt.Errorf("error loading users: %v", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	count := 0
	for _, user := range users {
		// load users with valid tokens
		if user.AccessToken != nil && user.TokenExpiry.After(time.Now().UTC()) {
			s.userTokens[user.ID] = *user.AccessToken
			count++
		} else {
			// Unlock so the refreshTokenForUser method can lock to refresh tokens if needed
			s.mu.Unlock()
			//We do not need to use the output of refreshTokenForUser since it is added to the list inside the function
			_, err := s.refreshTokenForUser(user)
			if err != nil {
				//Probably should remove the access token and refresh in long run?
				s.logger.Printf("Error refreshing token for user %d: %v", user.ID, err)
				s.mu.Lock()
				continue
			}
			count++
			s.mu.Lock()
		}
	}
	s.logger.Printf("Loaded %d active users with valid tokens", count)
	return nil
}

func (s *Service) UnloadAllUsers() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.userTokens = make(map[int64]string)
	return nil
}

// UnloadUser drops a single user's cached token and play state.
func (s *Service) UnloadUser(userID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.userTokens, userID)
	delete(s.userPlayStates, userID)
}

// refreshTokenInner handles the actual Spotify token refresh logic.
// It returns the new access token or an error.
func (s *Service) refreshTokenInner(userID int64) (string, error) {
	user, err := s.DB.GetUserByID(userID)
	if err != nil {
		return "", fmt.Errorf("error loading user %d for refresh: %w", userID, err)
	}

	if user == nil {
		return "", fmt.Errorf("user %d not found for refresh", userID)
	}

	return s.refreshTokenForUser(user)
}

// refreshTokenForUser refreshes the Spotify token for an already-loaded user.
// It returns the new access token or an error.
func (s *Service) refreshTokenForUser(user *models.User) (string, error) {
	userID := user.ID

	if user.RefreshToken == nil || *user.RefreshToken == "" {
		// If no refresh token, remove potentially stale access token from cache and return error
		s.mu.Lock()
		delete(s.userTokens, userID)
		s.mu.Unlock()
		return "", fmt.Errorf("no refresh token available for user %d", userID)
	}

	clientID := viper.GetString("spotify.client_id")
	clientSecret := viper.GetString("spotify.client_secret")
	if clientID == "" || clientSecret == "" {
		return "", errors.New("spotify client ID or secret not configured")
	}

	data := url.Values{}
	data.Set("grant_type", "refresh_token")
	data.Set("refresh_token", *user.RefreshToken)

	if wait := s.rateLimitWait(tokenURL); wait > 0 {
		s.mu.Lock()
		delete(s.userTokens, userID)
		s.mu.Unlock()
		return "", fmt.Errorf("%w for another %s", errRateLimited, wait.Round(time.Second))
	}
	req, err := http.NewRequest("POST", tokenURL, strings.NewReader(data.Encode()))
	if err != nil {
		return "", fmt.Errorf("failed to create refresh request: %w", err)
	}

	authHeader := base64.StdEncoding.EncodeToString([]byte(clientID + ":" + clientSecret))
	req.Header.Set("Authorization", "Basic "+authHeader)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("failed to execute refresh request: %w", err)
	}
	defer func(Body io.ReadCloser) {
		err := Body.Close()
		if err != nil {
			s.logger.Printf("Failed to close refresh response body: %v", err)
		}
	}(resp.Body)

	if resp.StatusCode == http.StatusTooManyRequests {
		s.setRateLimit(tokenURL, parseRetryAfter(resp.Header.Get("Retry-After")))
		s.mu.Lock()
		delete(s.userTokens, userID)
		s.mu.Unlock()
		return "", errRateLimited
	}
	body, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return "", fmt.Errorf("failed to read refresh response body: %w", readErr)
	}

	if resp.StatusCode != http.StatusOK {
		// If refresh fails (e.g., bad refresh token), remove tokens from cache
		s.mu.Lock()
		delete(s.userTokens, userID)
		s.mu.Unlock()

		// Only discard the refresh token when Spotify says it is genuinely dead.
		if isRefreshTokenRejected(resp.StatusCode, body) {
			if updateErr := s.DB.ClearUserSpotifyTokens(userID); updateErr != nil {
				s.logger.Printf("Failed to clear bad refresh token for user %d: %v", userID, updateErr)
			}
			return "", fmt.Errorf("spotify refresh token rejected for user %d (%d): %s", userID, resp.StatusCode, string(body))
		}

		return "", fmt.Errorf("spotify token refresh failed (%d): %s", resp.StatusCode, string(body))
	}

	var tokenResponse struct {
		AccessToken  string `json:"access_token"`
		TokenType    string `json:"token_type"`
		Scope        string `json:"scope"`
		ExpiresIn    int    `json:"expires_in"`              // Seconds
		RefreshToken string `json:"refresh_token,omitempty"` // Spotify might issue a new refresh token
	}

	if err := json.Unmarshal(body, &tokenResponse); err != nil {
		return "", fmt.Errorf("failed to decode refresh response: %w", err)
	}

	newExpiry := time.Now().UTC().Add(time.Duration(tokenResponse.ExpiresIn) * time.Second)
	newRefreshToken := *user.RefreshToken // Default to old one
	if tokenResponse.RefreshToken != "" {
		newRefreshToken = tokenResponse.RefreshToken // Use new one if provided
	}

	// Update DB
	if err := s.DB.UpdateUserToken(userID, tokenResponse.AccessToken, newRefreshToken, newExpiry); err != nil {
		// Log error but continue, as we have the token in memory
		s.logger.Printf("Error updating user token in DB for user %d after refresh: %v", userID, err)
	}

	// Update in-memory cache
	s.mu.Lock()
	s.userTokens[userID] = tokenResponse.AccessToken
	s.mu.Unlock()

	s.logger.Printf("Successfully refreshed token for user %d", userID)
	return tokenResponse.AccessToken, nil
}

// isRefreshTokenRejected reports whether Spotify permanently rejected the
// refresh token, as opposed to failing for a transient reason.
func isRefreshTokenRejected(statusCode int, body []byte) bool {
	if statusCode != http.StatusBadRequest {
		return false
	}

	var errorResponse struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &errorResponse); err != nil {
		return false
	}

	return errorResponse.Error == "invalid_grant"
}

// RefreshToken attempts to refresh the token for a given user ID.
// It's less commonly needed now refreshTokenInner handles fetching the user.
func (s *Service) RefreshToken(userID int64) error {
	_, err := s.refreshTokenInner(userID)
	return err
}

// RefreshExpiredTokens attempt to refresh expired tokens
func (s *Service) RefreshExpiredTokens() {
	users, err := s.DB.GetUsersWithExpiredTokens()
	if err != nil {
		s.logger.Printf("Error fetching users with expired tokens: %v", err)
		return
	}

	refreshed := 0
	for _, user := range users {
		// skip users without refresh tokens
		if user.RefreshToken == nil {
			continue
		}

		_, err := s.refreshTokenForUser(user)

		if err != nil {
			// just print out errors here for now
			s.logger.Printf("Error from service/spotify/spotify.go when refreshing tokens: %s", err.Error())
			continue
		}

		refreshed++
	}

	if refreshed > 0 {
		s.logger.Printf("Refreshed tokens for %d users", refreshed)
	}
}

func (s *Service) fetchSpotifyProfile(token string) (*spotifyProfile, error) {
	req, err := http.NewRequest("GET", "https://api.spotify.com/v1/me", nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func(Body io.ReadCloser) {
		err := Body.Close()
		if err != nil {
			s.logger.Printf("Failed to close spotify profile response body: %v", err)
		}
	}(resp.Body)

	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("spotify API error (%d): %s", resp.StatusCode, body)
	}

	var profile spotifyProfile
	if err := json.NewDecoder(resp.Body).Decode(&profile); err != nil {
		return nil, err
	}

	return &profile, nil
}

func (s *Service) HandleCurrentTrack(w http.ResponseWriter, r *http.Request) {
	userID, ok := session.GetUserID(r.Context())
	if !ok {
		http.Error(w, "User not authenticated", http.StatusUnauthorized)
		return
	}

	s.mu.RLock()
	state, exists := s.userPlayStates[userID]
	s.mu.RUnlock()

	if !exists || state == nil || state.track == nil {
		_, err := fmt.Fprintf(w, "No track currently playing")
		if err != nil {
			s.logger.Printf("Error writing response: %v", err)
			return
		}
		return
	}

	w.Header().Set("Content-Type", "application/json")
	err := json.NewEncoder(w).Encode(state.track)
	if err != nil {
		s.logger.Printf("Error encoding response: %v", err)
		return
	}
}

func (s *Service) HandleTrackHistory(w http.ResponseWriter, r *http.Request) {
	userID, ok := session.GetUserID(r.Context())
	if !ok {
		http.Error(w, "User not authenticated", http.StatusUnauthorized)
		return
	}

	tracks, err := s.DB.GetRecentTracks(userID, 20)
	if err != nil {
		http.Error(w, "Error retrieving track history", http.StatusInternalServerError)
		s.logger.Printf("Error retrieving track history: %v", err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	err = json.NewEncoder(w).Encode(tracks)
	if err != nil {
		s.logger.Printf("Error encoding response: %v", err)
		return
	}
}

func generateLocalHash(track *models.Track) string {
	input := track.Name + track.Album + getFirstArtist(track)
	hash := sha256.Sum256([]byte(input))
	return fmt.Sprintf("sp_local_%x", hash)
}

// parseRetryAfter reads a Retry-After value in seconds.
func parseRetryAfter(value string) time.Duration {
	seconds, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || seconds <= 0 {
		return defaultRateLimitWait
	}
	if seconds > int(maxRateLimitWait/time.Second) {
		return maxRateLimitWait
	}
	return time.Duration(seconds) * time.Second
}

// rateLimitWait returns how long is left before endpoint may be called again,
// or 0 when it isn't rate limited.
func (s *Service) rateLimitWait(endpoint string) time.Duration {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return max(time.Until(s.rateLimitedUntil[endpoint]), 0)
}

func (s *Service) setRateLimit(endpoint string, wait time.Duration) {
	s.mu.Lock()
	if s.rateLimitedUntil == nil {
		s.rateLimitedUntil = make(map[string]time.Time)
	}
	s.rateLimitedUntil[endpoint] = time.Now().Add(wait)
	s.mu.Unlock()

	s.logger.Printf("Spotify rate limited %s, waiting %s before calling it again", endpoint, wait)
}

// makeSpotifyRequest calls endpoint, with id appended when there is one. The
// two are separate so a rate limit on one track applies to all of them.
func (s *Service) makeSpotifyRequest(endpoint, id string, userID int64, result any) error {
	if wait := s.rateLimitWait(endpoint); wait > 0 {
		return fmt.Errorf("%w for another %s", errRateLimited, wait.Round(time.Second))
	}

	s.mu.RLock()
	token, exists := s.userTokens[userID]
	s.mu.RUnlock()

	if !exists || token == "" {
		return fmt.Errorf("no access token for user %d", userID)
	}

	req, err := http.NewRequest("GET", endpoint+id, nil)

	if err != nil {
		return err
	}

	req.Header.Set("Authorization", "Bearer "+token)
	var resp *http.Response

	// Retry logic: try once, if 401, refresh and try again
	for attempt := range 2 {
		// We need to be able to re-read the body if the request is retried,
		// but since this is a GET request with no body, we don't need to worry about it.
		resp, err = s.httpClient.Do(req) // Use = instead of := inside loop
		if err != nil {
			// Network or other client error, don't retry
			return fmt.Errorf("failed to execute spotify request on attempt %d: %w", attempt+1, err)
		}
		// Defer close inside the loop IF we continue, otherwise close after the loop
		// Simplified: Always defer close, it's idempotent for nil resp.Body
		// defer resp.Body.Close() // Moved defer outside loop to avoid potential issues

		// oops, token expired or other client error
		if resp.StatusCode == 401 && attempt == 0 { // Only refresh on 401 on the first attempt
			s.logger.Printf("Spotify token potentially expired for user %d, attempting refresh...", userID)
			newAccessToken, refreshErr := s.refreshTokenInner(userID)
			if refreshErr != nil {
				s.logger.Printf("Token refresh failed for user %d: %v", userID, refreshErr)
				// No point retrying if refresh failed
				return fmt.Errorf("spotify token expired or invalid for user %d and refresh failed: %w", userID, refreshErr)
			}
			s.logger.Printf("Token refreshed for user %d, retrying request...", userID)
			token = newAccessToken                           // Update token for the next attempt
			req.Header.Set("Authorization", "Bearer "+token) // Update header for retry
			continue                                         // Go to next attempt in the loop
		}

		if resp.StatusCode == http.StatusTooManyRequests {
			wait := parseRetryAfter(resp.Header.Get("Retry-After"))
			resp.Body.Close()
			s.setRateLimit(endpoint, wait)
			return fmt.Errorf("%w for another %s", errRateLimited, wait)
		}

		// If it's not 200 or 204, or if it's 401 on the second attempt, break and return error
		if resp.StatusCode != 200 && resp.StatusCode != 204 {
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()

			return fmt.Errorf("spotify API error (%d) for user %d after %d attempts: %s", resp.StatusCode, userID, attempt+1, string(body))
		}

		// If status is 200 or 204, break the loop, we have a valid response (or no content)
		break
	} // End of retry loop

	// Ensure body is closed regardless of loop outcome
	if resp != nil && resp.Body != nil {
		defer func(Body io.ReadCloser) {
			err := Body.Close()
			if err != nil {
				s.logger.Printf("Failed to close spotify response body: %v", err)
			}
		}(resp.Body)
	}

	// Handle final response after loop
	if resp == nil {
		// This should ideally not happen if client.Do succeeded but we check defensively
		return fmt.Errorf("spotify request failed with no response after retries")
	}

	if resp.StatusCode == 204 {
		return nil // Nothing playing
	}

	// Read body now that we know it's a successful 200
	bodyBytes, err := io.ReadAll(resp.Body) // Read the already fetched successful response body

	if err != nil {
		return fmt.Errorf("failed to read successful spotify response body: %w", err)
	}

	err = json.Unmarshal(bodyBytes, result) // Use bodyBytes here

	if err != nil {
		return fmt.Errorf("failed to unmarshal spotify response: %w", err)
	}

	return nil
}

func (s *Service) FetchCurrentTrack(userID int64) (*SpotifyTrackResponse, error) {
	var response struct {
		Item struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Artists []struct {
				Name string `json:"name"`
				ID   string `json:"id"`
			} `json:"artists"`
			Album struct {
				Name string `json:"name"`
			} `json:"album"`
			ExternalIDs struct {
				ISRC string `json:"isrc"`
			} `json:"external_ids"`
			ExternalURLs struct {
				Spotify string `json:"spotify"`
			} `json:"external_urls"`
			DurationMs int `json:"duration_ms"`
		} `json:"item"`
		ProgressMS int  `json:"progress_ms"`
		IsPlaying  bool `json:"is_playing"`
	}

	if err := s.makeSpotifyRequest(currentlyPlayingURL, "", userID, &response); err != nil {
		return nil, err
	}

	var artists []models.Artist
	for _, artist := range response.Item.Artists {
		artists = append(artists, models.Artist{
			Name: artist.Name,
			ID:   artist.ID,
		})
	}

	// ignore tracks with no artists (podcasts, audiobooks, etc)
	if len(artists) == 0 {
		return &SpotifyTrackResponse{Track: nil, IsPlaying: response.IsPlaying}, nil
	}

	isrc := response.Item.ExternalIDs.ISRC

	// Local files have no Spotify ID, so there is nothing to look up.
	if isrc == "" && response.Item.ID != "" {
		isrc = s.cachedISRC(userID, response.Item.ExternalURLs.Spotify)

		if isrc == "" {
			isrc = s.getTrackISRC(response.Item.ID, userID)
		}
	}

	// assemble Track
	track := &models.Track{
		Name:           response.Item.Name,
		Artist:         artists,
		Album:          response.Item.Album.Name,
		URL:            response.Item.ExternalURLs.Spotify,
		DurationMs:     int64(response.Item.DurationMs),
		ProgressMs:     int64(response.ProgressMS),
		ServiceBaseUrl: "open.spotify.com",
		ISRC:           isrc,
		HasStamped:     false,
		Timestamp:      time.Now().UTC(),
	}

	// Local files have no URL. We hash the song name, album name, and
	// artist name to form a consistent URL.
	if track.URL == "" {
		track.URL = generateLocalHash(track)
	}

	return &SpotifyTrackResponse{Track: track, IsPlaying: response.IsPlaying}, nil
}

func getFirstArtist(track *models.Track) string {
	if track != nil && len(track.Artist) > 0 {
		return track.Artist[0].Name
	}
	return "Unknown Artist"
}

// cachedISRC returns the ISRC already resolved for the user's current track,
// so the catalog lookup runs once per track instead of on every poll.
func (s *Service) cachedISRC(userID int64, url string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if state := s.userPlayStates[userID]; state != nil && state.track != nil && state.track.URL == url {
		return state.track.ISRC
	}

	return ""
}

// getTrackISRC looks up a track's ISRC from the catalog. A failed lookup is
// logged and returns "" so it doesn't fail the whole poll.
func (s *Service) getTrackISRC(id string, userID int64) string {
	var response struct {
		ExternalIDs struct {
			ISRC string `json:"isrc"`
		} `json:"external_ids"`
	}

	if err := s.makeSpotifyRequest(tracksURL, id, userID, &response); err != nil {
		s.logger.Printf("Could not look up ISRC for track %s for user %d: %v", id, userID, err)
		return ""
	}

	return response.ExternalIDs.ISRC
}

// computeStateUpdate holds the lock, updates user play state based on the
// Spotify response, and returns the actions that should be taken after
// releasing the lock. This separates state computation from external I/O.
// More importantly, this allows for holding a lock while doing early returns
// through the use of defer.
func (s *Service) computeStateUpdate(userID int64, resp *SpotifyTrackResponse) stateAction {
	now := time.Now()
	var action stateAction

	s.mu.Lock()
	defer s.mu.Unlock()

	state := s.userPlayStates[userID]

	// No track from Spotify (nothing playing, not even paused)
	if resp == nil || resp.Track == nil {
		// If the user already has some state, pause it
		if state != nil {
			state.isPaused = true
			action.clearNowPlaying = true
		}
		return action
	}

	track := resp.Track
	action.track = track

	// Track is paused
	if !resp.IsPlaying {
		if state != nil && state.track != nil && state.track.URL == track.URL {
			// Same song paused - preserve state, mark paused
			state.isPaused = true
		} else {
			// Different song paused or no prior state - create new state but paused
			//
			// We use the track's progress rather than 0 to account
			// for time missed due to polling latency. A cap is
			// used to prevent instant skips past the stamping point
			s.userPlayStates[userID] = &userPlayState{
				track:         track,
				accumulatedMs: min(track.ProgressMs, maxSkipDeltaMs),
				lastPollTime:  now,
				hasStamped:    false,
				isPaused:      true,
			}
		}
		action.clearNowPlaying = true
		return action
	}

	// Track is playing

	isNewTrack := state == nil || state.track == nil || state.track.URL != track.URL
	if isNewTrack {
		// New song - reset state
		//
		// We use the track's progress rather than 0 to account
		// for time missed due to polling latency. A cap is
		// used to prevent instant skips past the stamping point
		s.userPlayStates[userID] = &userPlayState{
			track:         track,
			accumulatedMs: min(track.ProgressMs, maxSkipDeltaMs),
			lastPollTime:  now,
			hasStamped:    false,
			isPaused:      false,
		}
		state = s.userPlayStates[userID]
		action.publishNowPlaying = true
		s.logger.Printf("Track changed for user %d: %s by %s", userID, track.Name, getFirstArtist(track))
	} else {
		// Same song continuing
		state.track = track
		if state.isPaused {
			// Resuming from pause - just mark as playing, don't add delta yet
			//
			// This technically causes a loss of acc time due to
			// polling latency, but there isn't really a safe way
			// to fix this. If the user stops and starts the same
			// song many times, this would cause issues. That's
			// likely rare though.
			state.isPaused = false
			action.publishNowPlaying = true
		} else {
			// Was already playing - add delta time
			// (capped to prevent spurious large accumulation from server issues)
			deltaMs := min(now.Sub(state.lastPollTime).Milliseconds(), maxDeltaMs)
			state.accumulatedMs += deltaMs
		}
		state.lastPollTime = now
	}

	// Check for stamp threshold before wrapping on repeat so a poll that crosses
	// both the threshold and track duration does not drop the completed play.
	// We stamp a track iff we've played more than half or 30 seconds, whichever is greater
	stampThreshold := max(track.DurationMs/2, 30000)
	if (track.DurationMs <= 0 || track.DurationMs > stampThreshold) && state.accumulatedMs > stampThreshold && !state.hasStamped {
		state.hasStamped = true
		action.stampTrack = true
		action.accumulatedMs = state.accumulatedMs
	}

	// Check for song repeat (accumulated >= duration)
	if track.DurationMs > 0 && state.accumulatedMs >= track.DurationMs {
		// Subtract duration rather than setting to 0 to account for
		// polling latency (leaves acc > 0 after in many cases).
		state.accumulatedMs -= track.DurationMs
		state.hasStamped = false
		s.logger.Printf(
			"Song repeat detected for user %d: %s (acc: %dms, dur: %dms)",
			userID, track.Name, state.accumulatedMs, state.track.DurationMs,
		)
	}

	return action
}

// fetchTrackForUser fetches the current track from Spotify, computes the
// state update, and executes any required external actions.
func (s *Service) fetchTrackForUser(ctx context.Context, userID int64) {
	// Fetch from Spotify
	resp, err := s.FetchCurrentTrack(userID)
	if err != nil {
		s.logger.Printf("Error fetching track for user %d: %v", userID, err)
		return
	}

	// Compute state changes (holds lock internally)
	action := s.computeStateUpdate(userID, resp)

	// Execute external calls based on computed actions (no lock held)
	if action.clearNowPlaying && s.playingNowService != nil {
		if err := s.playingNowService.ClearPlayingNow(ctx, userID); err != nil {
			s.logger.Printf("Error clearing playing now for user %d: %v", userID, err)
		}
	}

	if action.publishNowPlaying && s.playingNowService != nil {
		if err := s.playingNowService.PublishPlayingNow(ctx, userID, action.track); err != nil {
			s.logger.Printf("Error publishing playing now for user %d: %v", userID, err)
		}
	}

	if action.stampTrack {
		s.logger.Printf(
			"User %d stamped track: %s by %s (acc: %dms, dur: %dms)",
			userID, action.track.Name, getFirstArtist(action.track),
			action.accumulatedMs, action.track.DurationMs,
		)
		s.stampTrack(ctx, userID, action.track)
	}
}

func (s *Service) fetchAllUserTracks(ctx context.Context) {
	// evict play states that have been idle for over a day; states must
	// survive across poll cycles, so only long-stale entries are removed
	staleCutoff := time.Now().Add(-24 * time.Hour)
	s.mu.Lock()
	for userID, state := range s.userPlayStates {
		if state == nil || state.lastPollTime.Before(staleCutoff) {
			delete(s.userPlayStates, userID)
		}
	}
	s.mu.Unlock()

	// copy userIDs to avoid holding the lock too long
	s.mu.RLock()
	userIDs := make([]int64, 0, len(s.userTokens))
	for userID := range s.userTokens {
		userIDs = append(userIDs, userID)
	}
	s.mu.RUnlock()

	for _, userID := range userIDs {
		if ctx.Err() != nil {
			s.logger.Printf("Context cancelled before starting fetch for user id %d.", userID)
			break // Exit loop if context is cancelled
		}

		// The remaining users would be refused too, and asking anyway can
		// extend the limit. They're picked up again once it has passed.
		if wait := s.rateLimitWait(currentlyPlayingURL); wait > 0 {
			s.logger.Printf("Skipping Spotify polling for another %s (rate limited)", wait.Round(time.Second))
			break
		}

		s.fetchTrackForUser(ctx, userID)
	}
}

// stampTrack handles MusicBrainz hydration, DB save, and PDS submission for a stamped track.
func (s *Service) stampTrack(ctx context.Context, userID int64, track *models.Track) {
	track.HasStamped = true

	trackToSubmit := track
	if s.mb != nil {
		hydratedTrack, err := musicbrainz.HydrateTrackContext(ctx, s.mb, *track)
		if err != nil {
			s.logger.Printf("User %d: Error hydrating track '%s' with MusicBrainz: %v", userID, track.Name, err)
		} else {
			s.logger.Printf("User %d: Successfully hydrated track '%s'", userID, track.Name)
			trackToSubmit = hydratedTrack
		}
	}

	// Save the track now that it is stamped and hydrated
	if _, err := s.DB.SaveTrack(userID, db.SourceSpotify, trackToSubmit); err != nil {
		s.logger.Printf("Error saving track for user %d: %v", userID, err)
		return
	}

	if err := atprotoservice.PublishStoredPlay(ctx, s.DB, userID, trackToSubmit.PlayID, s.atprotoAuthService); err != nil {
		s.logger.Printf("User %d: Error submitting to PDS: %v", userID, err)
	}
}

func (s *Service) StartListeningTracker(interval time.Duration) {
	ticker := time.NewTicker(interval)

	go func() {
		if err := s.LoadAllUsers(); err != nil {
			s.logger.Printf("Error loading spotify users: %v", err)
		}

		if len(s.userTokens) > 0 {
			s.fetchAllUserTracks(context.Background())
		} else {
			s.logger.Printf("No users to fetch tracks for.")
		}

		//unloading users to save memory and make sure we get new signups
		err := s.UnloadAllUsers()
		if err != nil {
			log.Printf("Error loading spotify users: %v", err)
		}

		for range ticker.C {
			s.logger.Printf("Fetching tracks...")
			err := s.LoadAllUsers()
			if err != nil {
				s.logger.Printf("Error loading spotify users: %v", err)
				continue
			}
			if len(s.userTokens) > 0 {
				s.fetchAllUserTracks(context.Background())
			} else {
				s.logger.Printf("No users to fetch tracks for.")
				continue
			}
			//unloading users to save memory and make sure we get new signups
			err = s.UnloadAllUsers()
			if err != nil {
				log.Printf("Error loading spotify users: %v", err)
			}
			s.logger.Printf("Finished fetch cycle suscessfully.")

		}
	}()

}
