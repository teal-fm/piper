package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/teal-fm/piper/db"
	"github.com/teal-fm/piper/db/apikey"
	"github.com/teal-fm/piper/models"
	atprotoauth "github.com/teal-fm/piper/oauth/atproto"
	"github.com/teal-fm/piper/pages"
	"github.com/teal-fm/piper/service/applemusic"
	atprotoservice "github.com/teal-fm/piper/service/atproto"
	"github.com/teal-fm/piper/service/bsky"
	"github.com/teal-fm/piper/service/lastfm"
	"github.com/teal-fm/piper/service/listenbrainz"
	"github.com/teal-fm/piper/service/musicbrainz"
	"github.com/teal-fm/piper/service/playingnow"
	"github.com/teal-fm/piper/service/spotify"
	"github.com/teal-fm/piper/session"
)

type HomeParams struct {
	LoginError  string
	LoginHandle string
	NavBar      pages.NavBar
	BuildTime   time.Time
	Agent       string
}

func home(database *db.DB, pg *pages.Pages, lastfmService *lastfm.Service, atprotoService *atprotoauth.AuthService, buildTime time.Time) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {

		w.Header().Set("Content-Type", "text/html")

		userID, isLoggedIn := session.GetUserID(r.Context())

		var user *models.User
		if isLoggedIn {
			var err error
			user, err = database.GetUserByID(userID)
			if err != nil {
				log.Printf("Error fetching user %d details for home page: %v", userID, err)
			}
			user = backfillProfile(r.Context(), database, atprotoService, user)
			user = backfillLastFMAvatar(r.Context(), database, lastfmService, user)
		}

		params := HomeParams{
			NavBar:      withLastPlays(database, userID, pages.NewNavBar(user, isLoggedIn)),
			BuildTime:   buildTime,
			Agent:       models.SubmissionAgent,
			LoginError:  pages.LoginErrorMessage(r.URL.Query().Get("login_error")),
			LoginHandle: r.URL.Query().Get("handle"),
		}
		err := pg.Execute("home", w, params)
		if err != nil {
			log.Printf("Error executing template: %v", err)
		}
	}
}

// withLastPlays adds when the linked services that stopped working, or that the
// server no longer offers, last recorded a play. Best-effort: the card leaves the date out when it isn't known.
func withLastPlays(database *db.DB, userID int64, nav pages.NavBar) pages.NavBar {
	lastPlay := func(source db.TrackSource) time.Time {
		track, err := database.GetLatestTrackForService(userID, source)
		if err != nil {
			log.Printf("Error fetching latest %s track for user %d: %v", source, userID, err)
		}
		if track == nil {
			return time.Time{}
		}
		return track.Timestamp
	}

	if nav.SpotifyNeedsReconnect || nav.SpotifyConnected && !nav.SpotifyEnabled {
		nav.SpotifyLastPlay = lastPlay(db.SourceSpotify)
	}
	if nav.AppleMusicNeedsReconnect || nav.AppleMusicConnected && !nav.AppleMusicEnabled {
		nav.AppleMusicLastPlay = lastPlay(db.SourceAppleMusic)
	}
	return nav
}

// backfillProfile caches the handle and avatar for users who logged in before
// piper started storing them. Best-effort: the nav bar falls back to a placeholder.
func backfillProfile(ctx context.Context, database *db.DB, atprotoService *atprotoauth.AuthService, user *models.User) *models.User {
	if user == nil || user.ATProtoDID == nil || user.ProfileFetchedAt != nil {
		return user
	}

	profile, err := bsky.FetchProfile(ctx, nil, *user.ATProtoDID)
	if err != nil {
		log.Printf("Error fetching profile for DID %s: %v", *user.ATProtoDID, err)
		return user
	}

	// If a user has a fm.teal.actor.profile record, use that one instead of Bluesky
	displayName, avatar := profile.DisplayName, profile.Avatar
	if user.MostRecentAtProtoSessionID != nil {
		tealProfile, err := atprotoService.TealProfile(ctx, *user.ATProtoDID, *user.MostRecentAtProtoSessionID)
		if err != nil {
			log.Printf("Error reading teal.fm profile for DID %s: %v", *user.ATProtoDID, err)
		}
		if tealProfile.DisplayName != "" {
			displayName = tealProfile.DisplayName
		}
		if tealProfile.AvatarURL != "" {
			avatar = tealProfile.AvatarURL
		}
	}

	if err := database.SaveATProtoProfile(*user.ATProtoDID, profile.Handle, displayName, avatar); err != nil {
		log.Printf("Error saving profile for DID %s: %v", *user.ATProtoDID, err)
		return user
	}

	user.Handle = &profile.Handle
	user.DisplayName = &displayName
	user.AvatarURL = &avatar
	return user
}

// backfillLastFMAvatar caches the linked Last.fm account's picture. Best-effort;
// accounts with no picture cache an empty string so we stop asking.
func backfillLastFMAvatar(ctx context.Context, database *db.DB, lastfmService *lastfm.Service, user *models.User) *models.User {
	if user == nil || lastfmService == nil || user.LastFMUsername == nil || user.LastFMAvatarURL != nil {
		return user
	}

	avatarURL, err := lastfmService.FetchAvatarURL(ctx, *user.LastFMUsername)
	if err != nil {
		log.Printf("Error fetching Last.fm avatar for %s: %v", *user.LastFMUsername, err)
		return user
	}

	if err := database.SaveLastFMAvatarURL(user.ID, avatarURL); err != nil {
		log.Printf("Error saving Last.fm avatar for %s: %v", *user.LastFMUsername, err)
		return user
	}

	user.LastFMAvatarURL = &avatarURL
	return user
}

func handleLinkLastfmForm(database *db.DB, pg *pages.Pages) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, authenticated := session.GetUserID(r.Context())
		if r.Method == http.MethodPost {
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Failed to parse form", http.StatusBadRequest)
				return
			}

			lastfmUsername := r.FormValue("lastfm_username")
			if lastfmUsername == "" {
				http.Error(w, "Last.fm username cannot be empty", http.StatusBadRequest)
				return
			}

			err := database.AddLastFMUsername(userID, lastfmUsername)
			if err != nil {
				log.Printf("Error saving Last.fm username for user %d: %v", userID, err)
				http.Error(w, "Failed to save Last.fm username", http.StatusInternalServerError)
				return
			}

			log.Printf("Successfully linked Last.fm username '%s' for user ID %d", lastfmUsername, userID)

			http.Redirect(w, r, "/", http.StatusSeeOther)
		}

		currentUser, err := database.GetUserByID(userID)
		currentUsername := ""
		if err == nil && currentUser != nil && currentUser.LastFMUsername != nil {
			currentUsername = *currentUser.LastFMUsername
		} else if err != nil {
			log.Printf("Error fetching user %d for Last.fm form: %v", userID, err)
			// Don't fail, just show an empty form
		}

		w.Header().Set("Content-Type", "text/html")

		pageParams := struct {
			NavBar          pages.NavBar
			CurrentUsername string
		}{
			NavBar:          pages.NewNavBar(currentUser, authenticated).WithBreadcrumb("Last.fm"),
			CurrentUsername: currentUsername,
		}
		err = pg.Execute("lastFMForm", w, pageParams)
		if err != nil {
			log.Printf("Error executing template: %v", err)
		}
	}
}

func handleLinkLastfmSubmit(database *db.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, _ := session.GetUserID(r.Context()) // Auth middleware ensures this exists

		if err := r.ParseForm(); err != nil {
			http.Error(w, "Failed to parse form", http.StatusBadRequest)
			return
		}

		lastfmUsername := r.FormValue("lastfm_username")
		if lastfmUsername == "" {
			http.Error(w, "Last.fm username cannot be empty", http.StatusBadRequest)
			return
		}

		err := database.AddLastFMUsername(userID, lastfmUsername)
		if err != nil {
			log.Printf("Error saving Last.fm username for user %d: %v", userID, err)
			http.Error(w, "Failed to save Last.fm username", http.StatusInternalServerError)
			return
		}

		log.Printf("Successfully linked Last.fm username '%s' for user ID %d", lastfmUsername, userID)

		http.Redirect(w, r, "/", http.StatusSeeOther)
	}
}

// handleUnlinkSpotify logs the user out of Spotify. The application is still
// authorised on the Spotify end!
func handleUnlinkSpotify(database *db.DB, spotifyService *spotify.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		userID, _ := session.GetUserID(r.Context()) // Auth middleware ensures this exists

		if err := database.ClearSpotifySession(userID); err != nil {
			log.Printf("Error unlinking Spotify for user %d: %v", userID, err)
			http.Error(w, "Failed to unlink Spotify", http.StatusInternalServerError)
			return
		}

		if spotifyService != nil {
			spotifyService.UnloadUser(userID)
		}

		log.Printf("Successfully unlinked Spotify for user ID %d", userID)

		http.Redirect(w, r, "/", http.StatusSeeOther)
	}
}

func handleAppleMusicLink(database *db.DB, pg *pages.Pages, am *applemusic.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")

		// The service is nil when Apple Music is enabled but its credentials are missing.
		if am == nil {
			http.Error(w, "Apple Music is not configured on this server", http.StatusServiceUnavailable)
			return
		}

		devToken, _, errTok := am.GenerateDeveloperToken()
		if errTok != nil {
			log.Printf("Error generating Apple Music developer token: %v", errTok)
			http.Error(w, "Failed to prepare Apple Music", http.StatusInternalServerError)
			return
		}

		userID, authenticated := session.GetUserID(r.Context())
		user, err := database.GetUserByID(userID)
		if err != nil {
			log.Printf("Error fetching user %d for Apple Music link page: %v", userID, err)
		}

		data := struct {
			NavBar   pages.NavBar
			DevToken string
		}{
			DevToken: devToken,
			NavBar:   pages.NewNavBar(user, authenticated).WithBreadcrumb("Apple Music"),
		}
		err = pg.Execute("applemusic_link", w, data)
		if err != nil {
			log.Printf("Error executing template: %v", err)
		}
	}
}

// handleUnlinkLastfm unlinks the Last.fm account from the home page.
func handleUnlinkLastfm(database *db.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		userID, _ := session.GetUserID(r.Context()) // Auth middleware ensures this exists

		if err := database.ClearLastFMUsername(userID); err != nil {
			log.Printf("Error unlinking Last.fm for user %d: %v", userID, err)
			http.Error(w, "Failed to unlink Last.fm", http.StatusInternalServerError)
			return
		}

		log.Printf("Successfully unlinked Last.fm for user ID %d", userID)

		http.Redirect(w, r, "/", http.StatusSeeOther)
	}
}

// handleUnlinkAppleMusic drops piper's copy of the MusicKit user token. The
// browser stays authorised with Apple.
func handleUnlinkAppleMusic(database *db.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		userID, _ := session.GetUserID(r.Context()) // Auth middleware ensures this exists

		if err := database.ClearAppleMusicUserToken(userID); err != nil {
			log.Printf("Error unlinking Apple Music for user %d: %v", userID, err)
			http.Error(w, "Failed to unlink Apple Music", http.StatusInternalServerError)
			return
		}

		log.Printf("Successfully unlinked Apple Music for user ID %d", userID)

		http.Redirect(w, r, "/", http.StatusSeeOther)
	}
}

func apiCurrentTrack(spotifyService *spotify.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := session.GetUserID(r.Context())
		if !ok {
			jsonResponse(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized"})
			return
		}

		tracks, err := spotifyService.DB.GetRecentTracks(userID, 1)
		if err != nil {
			jsonResponse(w, http.StatusInternalServerError, map[string]string{"error": "Failed to get current track: " + err.Error()})
			return
		}

		if len(tracks) == 0 {
			jsonResponse(w, http.StatusOK, nil)
			return
		}

		jsonResponse(w, http.StatusOK, tracks[0])
	}
}

func apiTrackHistory(spotifyService *spotify.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := session.GetUserID(r.Context())
		if !ok {
			jsonResponse(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized"})
			return
		}

		limitStr := r.URL.Query().Get("limit")
		limit := 50 // Default limit
		if limitStr != "" {
			if l, err := strconv.Atoi(limitStr); err == nil && l > 0 {
				limit = l
			}
		}
		if limit > 200 {
			limit = 200
		}

		tracks, err := spotifyService.DB.GetRecentTracks(userID, limit)
		if err != nil {
			jsonResponse(w, http.StatusInternalServerError, map[string]string{"error": "Failed to get track history: " + err.Error()})
			return
		}

		jsonResponse(w, http.StatusOK, tracks)
	}
}

func clampQueryParam(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes])
	}
	return s
}

func apiMusicBrainzSearch(mbService *musicbrainz.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if mbService == nil {
			jsonResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "MusicBrainz service is not available"})
			return
		}

		params := musicbrainz.SearchParams{
			Track:   clampQueryParam(r.URL.Query().Get("track"), 256),
			Artist:  clampQueryParam(r.URL.Query().Get("artist"), 256),
			Release: clampQueryParam(r.URL.Query().Get("release"), 256),
		}

		if params.Track == "" && params.Artist == "" && params.Release == "" {
			jsonResponse(w, http.StatusBadRequest, map[string]string{"error": "At least one query parameter (track, artist, release) is required"})
			return
		}

		recordings, err := mbService.SearchMusicBrainz(r.Context(), params)
		if err != nil {
			log.Printf("Error searching MusicBrainz: %v", err) // Log the error
			jsonResponse(w, http.StatusInternalServerError, map[string]string{"error": "Failed to search MusicBrainz"})
			return
		}

		jsonResponse(w, http.StatusOK, recordings)
	}
}

func apiMeHandler(database *db.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, authenticated := session.GetUserID(r.Context())
		if !authenticated {
			jsonResponse(w, http.StatusUnauthorized, map[string]any{"authenticated": false, "error": "Unauthorized"})
			return
		}

		user, err := database.GetUserByID(userID)
		if err != nil {
			log.Printf("apiMeHandler: Error fetching user %d: %v", userID, err)
			jsonResponse(w, http.StatusInternalServerError, map[string]string{"error": "Failed to retrieve user information"})
			return
		}
		if user == nil {
			jsonResponse(w, http.StatusNotFound, map[string]string{"error": "User not found"})
			return
		}

		lastfmUsername := ""
		if user.LastFMUsername != nil {
			lastfmUsername = *user.LastFMUsername
		}

		spotifyConnected := user.SpotifyID != nil

		response := map[string]any{
			"authenticated":         true,
			"user_id":               user.ID,
			"did":                   user.ATProtoDID,
			"lastfm_username":       lastfmUsername,
			"spotify_connected":     spotifyConnected,
			"listenbrainz_username": user.ListenBrainzUsername,
		}
		// do not send Apple token value; just whether present
		response["applemusic_linked"] = user.AppleMusicUserToken != nil && *user.AppleMusicUserToken != ""
		if user.LastFMUsername == nil {
			response["lastfm_username"] = nil
		}

		jsonResponse(w, http.StatusOK, response)
	}
}

type listenBrainzLinkParams struct {
	NavBar          pages.NavBar
	CurrentUsername string
	Error           string
}

func handleLinkListenBrainz(database *db.DB, pg *pages.Pages, service *listenbrainz.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if service == nil {
			http.Error(w, "ListenBrainz is not configured on this server", http.StatusServiceUnavailable)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		userID, authenticated := session.GetUserID(r.Context())
		user, err := database.GetUserByID(userID)
		if err != nil || user == nil {
			http.Error(w, "Failed to retrieve user information", http.StatusInternalServerError)
			return
		}

		params := listenBrainzLinkParams{
			NavBar: pages.NewNavBar(user, authenticated).WithBreadcrumb("ListenBrainz"),
		}
		if user.ListenBrainzUsername != nil {
			params.CurrentUsername = *user.ListenBrainzUsername
		}

		if r.Method == http.MethodPost {
			if err := r.ParseForm(); err != nil {
				params.Error = "Could not read the form."
			} else {
				token := strings.TrimSpace(r.FormValue("listenbrainz_token"))
				username, err := linkListenBrainz(r.Context(), database, service, userID, token)
				if err != nil {
					log.Printf("Could not link ListenBrainz for user %d: %v", userID, err)
					params.Error = "That ListenBrainz token could not be verified."
				} else {
					log.Printf("Linked ListenBrainz user %q to Piper user %d", username, userID)
					http.Redirect(w, r, "/", http.StatusSeeOther)
					return
				}
			}
		}

		w.Header().Set("Content-Type", "text/html")
		if err := pg.Execute("listenbrainz_link", w, params); err != nil {
			log.Printf("Error executing ListenBrainz template: %v", err)
		}
	}
}

func handleUnlinkListenBrainz(database *db.DB, service *listenbrainz.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		userID, _ := session.GetUserID(r.Context())
		if err := database.ClearListenBrainz(userID); err != nil {
			http.Error(w, "Failed to unlink ListenBrainz", http.StatusInternalServerError)
			return
		}
		if service != nil {
			service.UnloadUser(userID)
		}
		http.Redirect(w, r, "/", http.StatusSeeOther)
	}
}

func apiGetListenBrainzHandler(database *db.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			jsonResponse(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
			return
		}
		userID, _ := session.GetUserID(r.Context())
		user, err := database.GetUserByID(userID)
		if err != nil {
			jsonResponse(w, http.StatusInternalServerError, map[string]string{"error": "Failed to retrieve user information"})
			return
		}
		if user == nil {
			jsonResponse(w, http.StatusNotFound, map[string]string{"error": "User not found"})
			return
		}
		jsonResponse(w, http.StatusOK, map[string]*string{"listenbrainz_username": user.ListenBrainzUsername})
	}
}

func apiLinkListenBrainzHandler(database *db.DB, service *listenbrainz.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			jsonResponse(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
			return
		}
		if service == nil {
			jsonResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "ListenBrainz is not configured on this server"})
			return
		}
		var body struct {
			Token string `json:"token"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			jsonResponse(w, http.StatusBadRequest, map[string]string{"error": "Invalid request body"})
			return
		}
		userID, _ := session.GetUserID(r.Context())
		username, err := linkListenBrainz(r.Context(), database, service, userID, body.Token)
		if err != nil {
			log.Printf("Could not link ListenBrainz for user %d: %v", userID, err)
			jsonResponse(w, http.StatusBadRequest, map[string]string{"error": "ListenBrainz token could not be verified"})
			return
		}
		jsonResponse(w, http.StatusOK, map[string]string{"listenbrainz_username": username})
	}
}

func apiUnlinkListenBrainzHandler(database *db.DB, service *listenbrainz.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			jsonResponse(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
			return
		}
		userID, _ := session.GetUserID(r.Context())
		if err := database.ClearListenBrainz(userID); err != nil {
			jsonResponse(w, http.StatusInternalServerError, map[string]string{"error": "Failed to unlink ListenBrainz"})
			return
		}
		if service != nil {
			service.UnloadUser(userID)
		}
		jsonResponse(w, http.StatusOK, map[string]string{"status": "ok"})
	}
}

func linkListenBrainz(ctx context.Context, database *db.DB, service *listenbrainz.Service, userID int64, token string) (string, error) {
	username, err := service.ValidateToken(ctx, token)
	if err != nil {
		return "", err
	}
	if err := database.LinkListenBrainz(userID, username, strings.TrimSpace(token)); err != nil {
		return "", err
	}
	return username, nil
}

func apiGetLastfmUserHandler(database *db.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, _ := session.GetUserID(r.Context()) // Auth middleware ensures user is present
		user, err := database.GetUserByID(userID)
		if err != nil {
			log.Printf("apiGetLastfmUserHandler: Error fetching user %d: %v", userID, err)
			jsonResponse(w, http.StatusInternalServerError, map[string]string{"error": "Failed to retrieve user information"})
			return
		}
		if user == nil {
			jsonResponse(w, http.StatusNotFound, map[string]string{"error": "User not found"})
			return
		}

		var lastfmUsername *string
		if user.LastFMUsername != nil {
			lastfmUsername = user.LastFMUsername
		}
		jsonResponse(w, http.StatusOK, map[string]*string{"lastfm_username": lastfmUsername})
	}
}

func apiLinkLastfmHandler(database *db.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, _ := session.GetUserID(r.Context())

		var reqBody struct {
			LastFMUsername string `json:"lastfm_username"`
		}
		if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
			jsonResponse(w, http.StatusBadRequest, map[string]string{"error": "Invalid request body: " + err.Error()})
			return
		}

		if reqBody.LastFMUsername == "" {
			jsonResponse(w, http.StatusBadRequest, map[string]string{"error": "Last.fm username cannot be empty"})
			return
		}

		err := database.AddLastFMUsername(userID, reqBody.LastFMUsername)
		if err != nil {
			log.Printf("apiLinkLastfmHandler: Error saving Last.fm username for user %d: %v", userID, err)
			jsonResponse(w, http.StatusInternalServerError, map[string]string{"error": "Failed to save Last.fm username"})
			return
		}
		log.Printf("API: Successfully linked Last.fm username '%s' for user ID %d", reqBody.LastFMUsername, userID)
		jsonResponse(w, http.StatusOK, map[string]string{"message": "Last.fm username updated successfully"})
	}
}

func apiUnlinkLastfmHandler(database *db.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, _ := session.GetUserID(r.Context())

		err := database.ClearLastFMUsername(userID)
		if err != nil {
			log.Printf("apiUnlinkLastfmHandler: Error unlinking Last.fm username for user %d: %v", userID, err)
			jsonResponse(w, http.StatusInternalServerError, map[string]string{"error": "Failed to unlink Last.fm username"})
			return
		}
		log.Printf("API: Successfully unlinked Last.fm username for user ID %d", userID)
		jsonResponse(w, http.StatusOK, map[string]string{"message": "Last.fm username unlinked successfully"})
	}
}

// apiAppleMusicAuthorize stores a MusicKit user token for the current user
func apiAppleMusicAuthorize(database *db.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, authenticated := session.GetUserID(r.Context())
		if !authenticated {
			jsonResponse(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized"})
			return
		}
		if r.Method != http.MethodPost {
			jsonResponse(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
			return
		}

		var req struct {
			UserToken string `json:"userToken"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			jsonResponse(w, http.StatusBadRequest, map[string]string{"error": "Invalid request body"})
			return
		}
		if req.UserToken == "" {
			jsonResponse(w, http.StatusBadRequest, map[string]string{"error": "userToken is required"})
			return
		}

		if err := database.UpdateAppleMusicUserToken(userID, req.UserToken); err != nil {
			log.Printf("apiAppleMusicAuthorize: failed to save token for user %d: %v", userID, err)
			jsonResponse(w, http.StatusInternalServerError, map[string]string{"error": "Failed to save token"})
			return
		}

		jsonResponse(w, http.StatusOK, map[string]any{"status": "ok"})
	}
}

// apiAppleMusicUnlink clears the MusicKit user token for the current user
func apiAppleMusicUnlink(database *db.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, authenticated := session.GetUserID(r.Context())
		if !authenticated {
			jsonResponse(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized"})
			return
		}
		if r.Method != http.MethodPost {
			jsonResponse(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
			return
		}

		if err := database.ClearAppleMusicUserToken(userID); err != nil {
			log.Printf("apiAppleMusicUnlink: failed to clear token for user %d: %v", userID, err)
			jsonResponse(w, http.StatusInternalServerError, map[string]string{"error": "Failed to unlink Apple Music"})
			return
		}

		jsonResponse(w, http.StatusOK, map[string]any{"status": "ok"})
	}
}

// apiSubmitListensHandler handles ListenBrainz-compatible submissions.
func apiSubmitListensHandler(database *db.DB, atprotoService *atprotoauth.AuthService, playingNowService *playingnow.Service, mbService *musicbrainz.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, authenticated := session.GetUserID(r.Context())
		if !authenticated {
			jsonResponse(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized"})
			return
		}

		if r.Method != http.MethodPost {
			jsonResponse(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
			return
		}

		// Bound request body size (4 MiB) before decoding batch ListenBrainz payloads.
		r.Body = http.MaxBytesReader(w, r.Body, 4<<20)

		// Parse the ListenBrainz submission
		var submission models.ListenBrainzSubmission
		if err := json.NewDecoder(r.Body).Decode(&submission); err != nil {
			log.Printf("apiSubmitListensHandler: Error decoding submission for user %d: %v", userID, err)
			jsonResponse(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON format"})
			return
		}

		// Validate listen_type
		validListenTypes := map[string]bool{
			"single":      true,
			"import":      true,
			"playing_now": true,
		}
		if !validListenTypes[submission.ListenType] {
			jsonResponse(w, http.StatusBadRequest, map[string]string{
				"error": "Invalid listen_type. Must be 'single', 'import', or 'playing_now'",
			})
			return
		}

		// Validate payload
		if len(submission.Payload) == 0 {
			jsonResponse(w, http.StatusBadRequest, map[string]string{"error": "Payload cannot be empty"})
			return
		}

		// Get user for PDS submission
		user, err := database.GetUserByID(userID)
		if err != nil {
			log.Printf("apiSubmitListensHandler: Error getting user %d: %v", userID, err)
			jsonResponse(w, http.StatusInternalServerError, map[string]string{"error": "Failed to get user"})
			return
		}

		// Process each listen in the payload
		var processedTracks []models.Track
		var savedListens []savedListen
		var errors []string

		for i, listen := range submission.Payload {
			// Stop if the client is gone (e.g. proxy timeout); anything saved
			// past this point would be resaved on the client's retry
			if r.Context().Err() != nil {
				log.Printf("apiSubmitListensHandler: request cancelled for user %d after %d listens, stopping", userID, len(processedTracks))
				return
			}

			// Validate required fields
			if listen.TrackMetadata.ArtistName == "" {
				errors = append(errors, fmt.Sprintf("payload[%d]: artist_name is required", i))
				continue
			}
			if listen.TrackMetadata.TrackName == "" {
				errors = append(errors, fmt.Sprintf("payload[%d]: track_name is required", i))
				continue
			}

			// mbid_mapping is output-only in the ListenBrainz API. Ignore it on
			// Piper's compatible submission endpoint so clients cannot present
			// their own identifiers as server-resolved metadata.
			listen.TrackMetadata.MBIDMapping = nil

			// Convert to internal Track format
			track := listen.ConvertToTrack()

			// For 'playing_now' type, publish to PDS as actor status
			// (PublishPlayingNow hydrates with MusicBrainz internally)
			if submission.ListenType == "playing_now" {
				artistName := ""
				if len(track.Artist) > 0 {
					artistName = track.Artist[0].Name
				}
				log.Printf("Received playing_now listen for user %d: %s - %s", userID, artistName, track.Name)

				if user.ATProtoDID != nil && playingNowService != nil {
					if err := playingNowService.PublishPlayingNow(r.Context(), userID, &track); err != nil {
						log.Printf("apiSubmitListensHandler: Error publishing playing_now to PDS for user %d: %v", userID, err)
						// Don't fail the request, just log the error
					}
				}
				continue
			}

			// Skip listens we already stored so client retries stay idempotent
			exists, err := database.HasTrackListen(userID, db.SourceListenBrainz, track.Name, track.Timestamp)
			if err != nil {
				log.Printf("apiSubmitListensHandler: Error checking for existing listen for user %d: %v", userID, err)
			} else if exists {
				processedTracks = append(processedTracks, track)
				continue
			}

			// Store the track
			trackID, err := database.SaveTrack(userID, db.SourceListenBrainz, &track)
			if err != nil {
				log.Printf("apiSubmitListensHandler: Error saving track for user %d: %v", userID, err)
				errors = append(errors, fmt.Sprintf("payload[%d]: failed to save track", i))
				continue
			}

			savedListens = append(savedListens, savedListen{trackID: trackID, track: track})
			processedTracks = append(processedTracks, track)
		}

		// Hydrate and submit to the PDS in the background: MusicBrainz
		// lookups are rate limited to 1/s, so doing them before responding
		// can outlast the proxy timeout and trap clients in a retry loop
		if len(savedListens) > 0 {
			go hydrateAndSubmitListens(database, atprotoService, mbService, userID, savedListens)
		}

		// Prepare response
		response := map[string]interface{}{
			"status":    "ok",
			"processed": len(processedTracks),
		}

		if len(errors) > 0 {
			response["errors"] = errors
			if len(processedTracks) == 0 {
				jsonResponse(w, http.StatusBadRequest, response)
				return
			}
		}

		log.Printf("Successfully processed %d ListenBrainz submissions for user %d (type: %s)",
			len(processedTracks), userID, submission.ListenType)

		jsonResponse(w, http.StatusOK, response)
	}
}

// savedListen pairs a stored track row with the track data submitted for it
type savedListen struct {
	trackID int64
	track   models.Track
}

// hydrateAndSubmitListens hydrates saved listens with MusicBrainz data and
// submits them to the PDS. It runs detached from the request that saved them,
// on its own context, since both steps can far outlast the client connection.
func hydrateAndSubmitListens(database *db.DB, atprotoService *atprotoauth.AuthService, mbService *musicbrainz.Service, userID int64, listens []savedListen) {
	hydrateAndSubmitTracks(database, atprotoService, mbService, userID, db.SourceListenBrainz, listens)
}

var backgroundHydrateSem = make(chan struct{}, 2)

func hydrateTrackBounded(batchCtx context.Context, mbService *musicbrainz.Service, track models.Track) (hydrated *models.Track, err error) {
	select {
	case backgroundHydrateSem <- struct{}{}:
	case <-batchCtx.Done():
		return nil, batchCtx.Err()
	}
	defer func() {
		<-backgroundHydrateSem
		if r := recover(); r != nil {
			err = fmt.Errorf("hydration panic: %v", r)
		}
	}()

	trackCtx, cancel := context.WithTimeout(batchCtx, time.Minute)
	defer cancel()
	return musicbrainz.HydrateTrackContext(trackCtx, mbService, track)
}

// hydrateAndSubmitTracks hydrates and publishes listens from any source that
// stores tracks before they are sent to the PDS.
func hydrateAndSubmitTracks(database *db.DB, atprotoService *atprotoauth.AuthService, mbService *musicbrainz.Service, userID int64, source db.TrackSource, listens []savedListen) {
	hydrationCtx, cancelHydration := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancelHydration()

	hydrateAndSubmitTracksWithCtx(hydrationCtx, database, atprotoService, mbService, userID, source, listens)
}

func hydrateAndSubmitTracksWithCtx(hydrationCtx context.Context, database *db.DB, atprotoService *atprotoauth.AuthService, mbService *musicbrainz.Service, userID int64, source db.TrackSource, listens []savedListen) {
	for _, saved := range listens {
		track := saved.track

		if mbService != nil && musicbrainz.NeedsHydration(track) && hydrationCtx.Err() == nil {
			hydratedTrack, err := hydrateTrackBounded(hydrationCtx, mbService, track)
			if err != nil {
				log.Printf("hydrateAndSubmitTracks: Could not hydrate track with MusicBrainz for user %d: %v (continuing with original data)", userID, err)
			} else if hydratedTrack != nil {
				track = *hydratedTrack
				if err := database.UpdateTrack(saved.trackID, source, &track); err != nil {
					log.Printf("hydrateAndSubmitTracks: Error updating hydrated track for user %d: %v", userID, err)
				}
			}
		}

		pubCtx, cancelPub := context.WithTimeout(context.Background(), 30*time.Second)
		err := atprotoservice.PublishStoredPlay(pubCtx, database, userID, saved.trackID, atprotoService)
		cancelPub()
		if err != nil {
			log.Printf("hydrateAndSubmitTracks: Error submitting play to PDS for user %d: %v", userID, err)
		}
	}
}

// apiMbTokenValidateHandler handles ListenBrainz token validation requests
func apiMbTokenValidateHandler(sm *session.Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		apiKeyStr, apiKeyErr := apikey.ExtractApiKey(r)

		if apiKeyErr != nil || apiKeyStr == "" {
			jsonResponse(w, http.StatusBadRequest, map[string]any{
				"code":    400,
				"message": "you need to specify a token",
				"valid":   false,
			})
			return
		}

		key, valid := sm.ApiKeyMgr.GetApiKey(apiKeyStr)
		if !valid {
			jsonResponse(w, http.StatusUnauthorized, map[string]any{
				"code":    401,
				"message": "invalid token",
				"valid":   false,
			})
			return
		}

		jsonResponse(w, http.StatusOK, map[string]any{
			"code":      200,
			"message":   "token valid",
			"valid":     true,
			"user_name": key.Name, // this is required to be set for pano scrobbler
		})
	}
}
