package db

import (
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	_ "github.com/mattn/go-sqlite3"
	"github.com/teal-fm/piper/models"
)

type DB struct {
	*sql.DB
	logger *log.Logger
}

func New(dbPath string) (*DB, error) {
	dir := filepath.Dir(dbPath)
	if dir != "." && dir != "/" {
		err := os.MkdirAll(dir, 0755)
		if err != nil {
			fmt.Println("Failed to create directory for database:", err)
			return nil, err
		}
	}

	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		return nil, err
	}

	// SQLite has one writer; one connection also keeps :memory: databases consistent.
	db.SetMaxOpenConns(1)

	// Test the connection
	if err = db.Ping(); err != nil {
		return nil, err
	}
	logger := log.New(os.Stdout, "db: ", log.LstdFlags|log.Lmsgprefix)

	return &DB{db, logger}, nil
}

func (db *DB) Initialize() error {
	_, err := db.Exec(`
	CREATE TABLE IF NOT EXISTS users (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		username TEXT,                      -- Made nullable, might not have username initially
		email TEXT UNIQUE,                  -- Made nullable
		atproto_did TEXT UNIQUE,            -- Atproto DID (identifier)
		most_recent_at_session_id TEXT,     -- Most recent oAuth session id
		spotify_id TEXT UNIQUE,             -- Spotify specific ID
		access_token TEXT,                  -- Spotify access token
		refresh_token TEXT,                 -- Spotify refresh token
		token_expiry TIMESTAMP,             -- Spotify token expiry
		lastfm_username TEXT,               -- Last.fm username
		listenbrainz_username TEXT,          -- ListenBrainz / MusicBrainz username
		listenbrainz_token TEXT,             -- ListenBrainz user token
		listenbrainz_synced_at TIMESTAMP,     -- Latest ListenBrainz account sync cursor
		applemusic_user_token TEXT,         -- Apple Music MusicKit user token
		applemusic_rejected_at TIMESTAMP,   -- When Apple started refusing that token
		created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP, -- Use default
		updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP  -- Use default
	)`)
	if err != nil {
		return err
	}

	// Add missing columns to users table if they don't exist
	_, err = db.Exec(`ALTER TABLE users ADD COLUMN applemusic_user_token TEXT`)
	if err != nil && err.Error() != "duplicate column name: applemusic_user_token" {
		return err
	}

	// Cached ATProto public profile
	for _, column := range []string{
		"handle TEXT",
		"display_name TEXT",
		"avatar_url TEXT",
		"profile_fetched_at TIMESTAMP",
		"lastfm_avatar_url TEXT",
		"listenbrainz_username TEXT",
		"listenbrainz_token TEXT",
		"listenbrainz_synced_at TIMESTAMP",
		"applemusic_rejected_at TIMESTAMP",
	} {
		name := strings.Fields(column)[0]
		_, err = db.Exec(`ALTER TABLE users ADD COLUMN ` + column)
		if err != nil && err.Error() != "duplicate column name: "+name {
			return err
		}
	}
	if _, err := db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_users_listenbrainz_username ON users(listenbrainz_username COLLATE NOCASE) WHERE listenbrainz_username IS NOT NULL`); err != nil {
		return err
	}

	_, err = db.Exec(`
	CREATE TABLE IF NOT EXISTS tracks (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id INTEGER NOT NULL,
		name TEXT NOT NULL,
		submitted_name TEXT,
		recording_mbid TEXT, -- Added
		artist TEXT NOT NULL, -- should be JSONB in PostgreSQL if we ever switch
		album TEXT NOT NULL,
		release_mbid TEXT, -- Added
		url TEXT NOT NULL,
		timestamp TIMESTAMP,
		duration_ms INTEGER,
		progress_ms INTEGER,
		service_base_url TEXT,
		isrc TEXT,
		has_stamped BOOLEAN,
		source_identity TEXT,
		FOREIGN KEY (user_id) REFERENCES users(id)
	)`)
	if err != nil {
		return err
	}

	_, err = db.Exec(`CREATE INDEX IF NOT EXISTS idx_tracks_user_id_timestamp ON tracks(user_id, timestamp DESC)`)
	if err != nil {
		return err
	}

	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS atproto_state (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			state TEXT NOT NULL,
			authserver_url TEXT,
			account_did TEXT,
			scopes TEXT,
			request_uri TEXT,
			authserver_token_endpoint TEXT,
			authserver_revocation_endpoint TEXT,
			pkce_verifier TEXT,
			dpop_authserver_nonce TEXT,
			dpop_privatekey_multibase TEXT,
			created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
		);
	  CREATE INDEX IF NOT EXISTS atproto_state_state ON atproto_state(state);

`)
	if err != nil {
		return err
	}

	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS atproto_sessions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			look_up_key TEXT NOT NULL,
			account_did TEXT,
			session_id TEXT,
			host_url TEXT,
			authserver_url TEXT,
			authserver_token_endpoint TEXT,
			authserver_revocation_endpoint TEXT,
			scopes TEXT,
			access_token TEXT,
			refresh_token TEXT,
			dpop_authserver_nonce TEXT,
			dpop_host_nonce TEXT,
			dpop_privatekey_multibase TEXT,
			created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
		);
	CREATE INDEX IF NOT EXISTS idx_atproto_sessions_look_up_key ON atproto_sessions(look_up_key);
`)
	if err != nil {
		return err
	}

	// Add columns recording_mbid and release_mbid to tracks table if they don't exist
	_, err = db.Exec(`ALTER TABLE tracks ADD COLUMN recording_mbid TEXT`)
	if err != nil && err.Error() != "duplicate column name: recording_mbid" {
		// Handle errors other than 'duplicate column'
		return err
	}
	_, err = db.Exec(`ALTER TABLE tracks ADD COLUMN release_mbid TEXT`)
	if err != nil && err.Error() != "duplicate column name: release_mbid" {
		// Handle errors other than 'duplicate column'
		return err
	}

	// Apple Music developer token persistence
	_, err = db.Exec(`
    CREATE TABLE IF NOT EXISTS applemusic_token (
      token TEXT,
      expires_at TIMESTAMP
    )
	`)
	if err != nil {
		return err
	}

	// source marks the scrobble source.
	// Allows using the tracks table for watermarking plays without racing between sources
	_, err = db.Exec(`ALTER TABLE tracks ADD COLUMN source TEXT`)
	if err != nil && !strings.Contains(err.Error(), "duplicate column") {
		return err
	}
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_tracks_user_source_timestamp ON tracks(user_id, source, timestamp DESC)`); err != nil {
		return err
	}
	_, err = db.Exec(`ALTER TABLE tracks ADD COLUMN source_identity TEXT`)
	if err != nil && err.Error() != "duplicate column name: source_identity" {
		return err
	}
	if _, err := db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_tracks_source_identity ON tracks(user_id, source, source_identity) WHERE source_identity IS NOT NULL`); err != nil {
		return err
	}
	_, err = db.Exec(`ALTER TABLE tracks ADD COLUMN submitted_name TEXT`)
	if err != nil && err.Error() != "duplicate column name: submitted_name" {
		return err
	}

	if err := db.initializeSubmissions(); err != nil {
		return err
	}
	return db.backfillTrackSources()
}

// TrackSource identifies the integration that wrote a track row.
type TrackSource string

const (
	SourceAppleMusic   TrackSource = "applemusic"
	SourceLastfm       TrackSource = "lastfm"
	SourceLastfmCompat TrackSource = "lastfm-compat"
	SourceSpotify      TrackSource = "spotify"
	SourceListenBrainz TrackSource = "listenbrainz"

	externalSource TrackSource = "external"
)

func (s TrackSource) IsValid() bool {
	switch s {
	case SourceAppleMusic, SourceLastfm, SourceLastfmCompat, SourceSpotify, SourceListenBrainz:
		return true
	default:
		return false
	}
}

// Maps historical service_base_url values to their source. Remaining
// non-empty presentations are ListenBrainz by elimination.
var legacyIdentityByPresentation = []struct {
	presentation string
	source       TrackSource
}{
	{"music.apple.com", SourceAppleMusic},
	{"last.fm", SourceLastfm},
	{"lastfm", SourceLastfm},
	{"open.spotify.com", SourceSpotify},
	{"listenbrainz", SourceListenBrainz},
	{"spotify", SourceListenBrainz},
}

func (db *DB) backfillTrackSources() error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("backfilling track sources: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`UPDATE tracks SET source = ? WHERE source IS NULL`, externalSource); err != nil {
		return fmt.Errorf("backfilling track sources: %w", err)
	}
	for _, mapping := range legacyIdentityByPresentation {
		if _, err := tx.Exec(
			`UPDATE tracks SET source = ? WHERE source = ? AND service_base_url = ?`,
			mapping.source, externalSource, mapping.presentation); err != nil {
			return fmt.Errorf("backfilling track sources for %s: %w", mapping.source, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("backfilling track sources: %w", err)
	}
	return nil
}

func (db *DB) GetAppleMusicDeveloperToken() (string, time.Time, bool, error) {
	var token string
	var exp time.Time
	err := db.QueryRow(`SELECT token, expires_at FROM applemusic_token LIMIT 1`).Scan(&token, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return "", time.Time{}, false, nil
	}
	if err != nil {
		return "", time.Time{}, false, err
	}
	return token, exp, true, nil
}

func (db *DB) SaveAppleMusicDeveloperToken(token string, exp time.Time) error {
	// Replace existing single row
	_, err := db.Exec(`DELETE FROM applemusic_token`)
	if err != nil {
		return err
	}
	_, err = db.Exec(`INSERT INTO applemusic_token (token, expires_at) VALUES (?, ?)`, token, exp)
	return err
}

// CreateUser create user without spotify id
func (db *DB) CreateUser(user *models.User) (int64, error) {
	now := time.Now().UTC()

	result, err := db.Exec(`
	INSERT INTO users (username, email, created_at, updated_at)
	VALUES (?, ?, ?, ?)`,
		user.Username, user.Email, now, now)

	if err != nil {
		return 0, err
	}

	return result.LastInsertId()
}

// AddSpotifySession add spotify session to user, returning the updated user
func (db *DB) AddSpotifySession(userID int64, username, email, spotifyId, accessToken, refreshToken string, tokenExpiry time.Time) (*models.User, error) {
	now := time.Now().UTC()

	_, err := db.Exec(`
	UPDATE users SET username = ?, email = ?, spotify_id = ?, access_token = ?, refresh_token = ?, token_expiry = ?, created_at = ?, updated_at = ?
	WHERE id == ?
	`,
		username, email, spotifyId, accessToken, refreshToken, tokenExpiry, now, now, userID)
	if err != nil {
		return nil, err
	}

	user, err := db.GetUserByID(userID)
	if err != nil {
		return nil, err
	}

	return user, err
}

// ClearSpotifySession removes the user's Spotify link. Only Spotify sets
// username and email, so those go too.
func (db *DB) ClearSpotifySession(userID int64) error {
	_, err := db.Exec(`
	UPDATE users
	SET username = NULL,
	    email = NULL,
	    spotify_id = NULL,
	    access_token = NULL,
	    refresh_token = NULL,
	    token_expiry = NULL,
	    updated_at = ?
	WHERE id = ?`, time.Now().UTC(), userID)

	return err
}

func (db *DB) GetUserByID(ID int64) (*models.User, error) {
	user := &models.User{}

	err := db.QueryRow(`
    SELECT id, 
           username,
           email,
           atproto_did,
           most_recent_at_session_id,
           spotify_id,
           access_token,
           refresh_token,
           token_expiry,
           lastfm_username,
           lastfm_avatar_url,
		   listenbrainz_username,
		   listenbrainz_token,
		   listenbrainz_synced_at,
           applemusic_user_token,
           applemusic_rejected_at,
           handle,
           display_name,
           avatar_url,
           profile_fetched_at,
           created_at,
           updated_at
    FROM users WHERE id = ?`, ID).Scan(
		&user.ID, &user.Username, &user.Email, &user.ATProtoDID, &user.MostRecentAtProtoSessionID, &user.SpotifyID,
		&user.AccessToken, &user.RefreshToken, &user.TokenExpiry,
		&user.LastFMUsername, &user.LastFMAvatarURL,
		&user.ListenBrainzUsername, &user.ListenBrainzToken, &user.ListenBrainzSyncedAt,
		&user.AppleMusicUserToken, &user.AppleMusicRejectedAt,
		&user.Handle, &user.DisplayName, &user.AvatarURL, &user.ProfileFetchedAt,
		&user.CreatedAt, &user.UpdatedAt)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}

	if err != nil {
		return nil, err
	}

	return user, nil
}

func (db *DB) GetUserBySpotifyID(spotifyID string) (*models.User, error) {
	user := &models.User{}

	err := db.QueryRow(`
    SELECT id, username, email, spotify_id, access_token, refresh_token, token_expiry, lastfm_username, applemusic_user_token, created_at, updated_at
    FROM users WHERE spotify_id = ?`, spotifyID).Scan(
		&user.ID, &user.Username, &user.Email, &user.SpotifyID,
		&user.AccessToken, &user.RefreshToken, &user.TokenExpiry,
		&user.LastFMUsername, &user.AppleMusicUserToken,
		&user.CreatedAt, &user.UpdatedAt)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}

	if err != nil {
		return nil, err
	}

	return user, nil
}

func (db *DB) UpdateUserToken(userID int64, accessToken, refreshToken string, expiry time.Time) error {
	now := time.Now().UTC()

	_, err := db.Exec(`
	UPDATE users
	SET access_token = ?, refresh_token = ?, token_expiry = ?, updated_at = ?
	WHERE id = ?`,
		accessToken, refreshToken, expiry, now, userID)

	return err
}

// ClearUserSpotifyTokens removes the stored Spotify tokens for a user, so
// queries that look for usable tokens skip them.
func (db *DB) ClearUserSpotifyTokens(userID int64) error {
	now := time.Now().UTC()
	_, err := db.Exec(`
	UPDATE users
	SET access_token = NULL, refresh_token = NULL, token_expiry = NULL, updated_at = ?
	WHERE id = ?`,
		now, userID)

	return err
}

func (db *DB) UpdateAppleMusicUserToken(userID int64, userToken string) error {
	now := time.Now().UTC()
	_, err := db.Exec(`
    UPDATE users
    SET applemusic_user_token = ?, applemusic_rejected_at = NULL, updated_at = ?
    WHERE id = ?`,
		userToken, now, userID)
	return err
}

// ClearAppleMusicUserToken removes the stored Apple Music user token for a user
func (db *DB) ClearAppleMusicUserToken(userID int64) error {
	now := time.Now().UTC()
	_, err := db.Exec(`
        UPDATE users
        SET applemusic_user_token = NULL, applemusic_rejected_at = NULL, updated_at = ?
        WHERE id = ?`,
		now, userID)
	return err
}

// MarkAppleMusicTokenRejected records that Apple refuses userToken, keeping the
// first time it did. It does nothing if the user has linked again since.
func (db *DB) MarkAppleMusicTokenRejected(userID int64, userToken string) error {
	now := time.Now().UTC()
	_, err := db.Exec(`
        UPDATE users
        SET applemusic_rejected_at = ?, updated_at = ?
        WHERE id = ? AND applemusic_user_token = ? AND applemusic_rejected_at IS NULL`,
		now, now, userID, userToken)
	return err
}

// ClearAppleMusicTokenRejected records that Apple accepts the user's token again.
func (db *DB) ClearAppleMusicTokenRejected(userID int64, userToken string) error {
	_, err := db.Exec(`
        UPDATE users
        SET applemusic_rejected_at = NULL, updated_at = ?
        WHERE id = ? AND applemusic_user_token = ?`,
		time.Now().UTC(), userID, userToken)
	return err
}

// GetAllAppleMusicLinkedUsers returns users who have an Apple Music user token set
func (db *DB) GetAllAppleMusicLinkedUsers() ([]*models.User, error) {
	rows, err := db.Query(`
        SELECT id, username, email, atproto_did, most_recent_at_session_id,
               spotify_id, access_token, refresh_token, token_expiry,
               lastfm_username, applemusic_user_token, applemusic_rejected_at,
               created_at, updated_at
        FROM users
        WHERE applemusic_user_token IS NOT NULL AND applemusic_user_token != ''
        ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		err := rows.Close()
		if err != nil {
			log.Println(err)
		}
	}(rows)

	var users []*models.User
	for rows.Next() {
		u := &models.User{}
		if err := rows.Scan(
			&u.ID, &u.Username, &u.Email, &u.ATProtoDID, &u.MostRecentAtProtoSessionID,
			&u.SpotifyID, &u.AccessToken, &u.RefreshToken, &u.TokenExpiry,
			&u.LastFMUsername, &u.AppleMusicUserToken, &u.AppleMusicRejectedAt,
			&u.CreatedAt, &u.UpdatedAt,
		); err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return users, nil
}

func (db *DB) SaveTrack(userID int64, source TrackSource, track *models.Track) (int64, error) {
	return db.saveTrack(userID, source, track, nil, nil)
}

func (db *DB) saveTrack(userID int64, source TrackSource, track *models.Track, sourceIdentity *string, link *models.User) (int64, error) {
	if !source.IsValid() {
		return 0, fmt.Errorf("invalid source %q", source)
	}

	artistString := ""
	if len(track.Artist) > 0 {
		bytes, err := json.Marshal(track.Artist)
		if err != nil {
			return 0, err
		}

		artistString = string(bytes)
	}

	var trackID int64
	tx, err := db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// Check the account within this transaction so relinking can't race the insert.
	if link != nil {
		if err := checkListenBrainzLink(tx, link); err != nil {
			return 0, err
		}
	}
	err = tx.QueryRow(`
	INSERT INTO tracks (user_id, name, submitted_name, recording_mbid, artist, album, release_mbid, url, timestamp, duration_ms, progress_ms, service_base_url, isrc, has_stamped, source, source_identity)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	RETURNING id`,
		userID, track.Name, track.Name, track.RecordingMBID, artistString, track.Album, track.ReleaseMBID, track.URL, track.Timestamp,
		track.DurationMs, track.ProgressMs, track.ServiceBaseUrl, track.ISRC, track.HasStamped, source, sourceIdentity).Scan(&trackID)

	if err != nil {
		return 0, err
	}
	if track.HasStamped {
		var clockBytes [2]byte
		if _, err := rand.Read(clockBytes[:]); err != nil {
			return 0, err
		}
		rkey := syntax.NewTIDNow(uint(binary.BigEndian.Uint16(clockBytes[:]) & 1023)).String()
		if _, err := tx.Exec(`INSERT INTO play_submissions(track_id,rkey) VALUES (?,?)`, trackID, rkey); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	track.PlayID = trackID
	return trackID, nil
}

// HasTrackListen reports whether a listen with the same name and timestamp
// is already stored for the user, so resubmitted payloads stay idempotent.
func (db *DB) HasTrackListen(userID int64, source TrackSource, name string, timestamp time.Time) (bool, error) {
	if !source.IsValid() {
		return false, fmt.Errorf("invalid source %q", source)
	}
	var exists bool
	err := db.QueryRow(`
	SELECT EXISTS(
		SELECT 1 FROM tracks WHERE user_id = ? AND source = ? AND timestamp = ? AND (name = ? OR submitted_name = ?)
	)`, userID, source, timestamp, name, name).Scan(&exists)
	return exists, err
}

func (db *DB) UpdateTrack(trackID int64, source TrackSource, track *models.Track) error {
	if !source.IsValid() {
		return fmt.Errorf("invalid source %q", source)
	}

	artistString := ""
	if len(track.Artist) > 0 {
		bytes, err := json.Marshal(track.Artist)
		if err != nil {
			return err
		}

		artistString = string(bytes)
	}

	res, err := db.Exec(`
	UPDATE tracks
	SET name = ?,
	    recording_mbid = ?,
		artist = ?,
		album = ?,
		release_mbid = ?,
		url = ?,
		timestamp = ?,
		duration_ms = ?,
		progress_ms = ?,
		service_base_url = ?,
		isrc = ?,
		has_stamped = ?
	WHERE id = ? AND source = ?`,
		track.Name, track.RecordingMBID, artistString, track.Album, track.ReleaseMBID, track.URL, track.Timestamp,
		track.DurationMs, track.ProgressMs, track.ServiceBaseUrl, track.ISRC, track.HasStamped,
		trackID, source)
	if err != nil {
		return fmt.Errorf("updating track %d: %w", trackID, err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("updating track %d: %w", trackID, err)
	}

	if n == 0 {
		return fmt.Errorf("track %d not found for source %s", trackID, source)
	}

	return nil
}

func (db *DB) GetRecentTracks(userID int64, limit int) ([]*models.Track, error) {
	rows, err := db.Query(`
    SELECT id, name, recording_mbid, artist, album, release_mbid, url, timestamp, duration_ms, progress_ms, service_base_url, isrc, has_stamped
    FROM tracks
    WHERE user_id = ?
    ORDER BY timestamp DESC
    LIMIT ?`, userID, limit)

	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		err := rows.Close()
		if err != nil {
			log.Println(err)
		}
	}(rows)

	var tracks []*models.Track

	for rows.Next() {
		track, err := scanTrack(rows)
		if err != nil {
			return nil, err
		}

		tracks = append(tracks, track)
	}

	return tracks, rows.Err()
}

// rowScanner matches *sql.Row and *sql.Rows.
type rowScanner interface {
	Scan(dest ...any) error
}

// scanTrack scans one tracks-table row into a models.Track.
func scanTrack(row rowScanner) (*models.Track, error) {
	var (
		artistString string
		track        models.Track
	)
	if err := row.Scan(
		&track.PlayID,
		&track.Name,
		&track.RecordingMBID,
		&artistString,
		&track.Album,
		&track.ReleaseMBID,
		&track.URL,
		&track.Timestamp,
		&track.DurationMs,
		&track.ProgressMs,
		&track.ServiceBaseUrl,
		&track.ISRC,
		&track.HasStamped,
	); err != nil {
		return nil, err
	}

	var artists []models.Artist
	if err := json.Unmarshal([]byte(artistString), &artists); err != nil {
		// fallback to previous format
		artists = []models.Artist{{Name: artistString}}
	}

	track.Artist = artists

	return &track, nil
}

func (db *DB) GetLatestTrackForService(userID int64, source TrackSource) (*models.Track, error) {
	if !source.IsValid() {
		return nil, fmt.Errorf("invalid source %q", source)
	}

	track, err := scanTrack(db.QueryRow(`
    SELECT id, name, recording_mbid, artist, album, release_mbid, url, timestamp, duration_ms, progress_ms, service_base_url, isrc, has_stamped
    FROM tracks
    WHERE user_id = ? AND source = ?
    ORDER BY timestamp DESC
    LIMIT 1`, userID, source))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("failed to query latest %s track for user %d: %w", source, userID, err)
	}

	return track, nil
}

// SpotifyQueryMapping maps Spotify sql query results to user structs
func SpotifyQueryMapping(rows *sql.Rows) ([]*models.User, error) {

	var users []*models.User

	for rows.Next() {
		user := &models.User{}
		err := rows.Scan(
			&user.ID, &user.Username, &user.Email, &user.SpotifyID,
			&user.AccessToken, &user.RefreshToken, &user.TokenExpiry,
			&user.CreatedAt, &user.UpdatedAt)
		if err != nil {
			return nil, err
		}
		users = append(users, user)
	}

	return users, nil
}

func (db *DB) GetUsersWithExpiredTokens() ([]*models.User, error) {
	rows, err := db.Query(`
    SELECT id, username, email, spotify_id, access_token, refresh_token, token_expiry, created_at, updated_at
    FROM users
    WHERE refresh_token IS NOT NULL AND refresh_token != '' AND token_expiry < ?
    ORDER BY id`, time.Now().UTC())

	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		err := rows.Close()
		if err != nil {

		}
	}(rows)

	return SpotifyQueryMapping(rows)

}

func (db *DB) GetAllActiveUsers() ([]*models.User, error) {
	rows, err := db.Query(`
    SELECT id, username, email, spotify_id, access_token, refresh_token, token_expiry, created_at, updated_at
    FROM users
    WHERE access_token IS NOT NULL
    ORDER BY id`)

	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		err := rows.Close()
		if err != nil {

		}
	}(rows)

	return SpotifyQueryMapping(rows)
}

func (db *DB) GetAllActiveUsersWithUnExpiredTokens() ([]*models.User, error) {
	rows, err := db.Query(`
    SELECT id, username, email, spotify_id, access_token, refresh_token, token_expiry, created_at, updated_at
    FROM users
    WHERE access_token IS NOT NULL AND token_expiry > ?
    ORDER BY id`, time.Now().UTC())

	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		err := rows.Close()
		if err != nil {

		}
	}(rows)

	return SpotifyQueryMapping(rows)
}

// DebugViewUserInformation debug to view current user's information
// put everything in an 'any' type
func (db *DB) DebugViewUserInformation(userID int64) (map[string]any, error) {
	// Use Query instead of QueryRow to get access to column names and ensure only one row is processed
	rows, err := db.Query(`
				SELECT *
				FROM users
				WHERE id = ? LIMIT 1`, userID)
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}
	defer func(rows *sql.Rows) {
		err := rows.Close()
		if err != nil {

		}
	}(rows)

	// Get column names
	cols, err := rows.Columns()
	if err != nil {
		return nil, fmt.Errorf("failed to get columns: %w", err)
	}

	// Check if there's a row to process
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			// Error during rows.Next() or preparing the result set
			return nil, fmt.Errorf("error checking for row: %w", err)
		}
		// No rows found, which is a valid outcome but might be considered an error in some contexts.
		// Returning sql.ErrNoRows is conventional.
		return nil, sql.ErrNoRows
	}

	// Prepare scan arguments: pointers to interface{} slices
	values := make([]any, len(cols))
	scanArgs := make([]any, len(cols))
	for i := range values {
		scanArgs[i] = &values[i]
	}

	// Scan the row values
	err = rows.Scan(scanArgs...)
	if err != nil {
		return nil, fmt.Errorf("failed to scan row: %w", err)
	}

	// Check for errors that might have occurred during iteration (after Scan)
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error after scanning row: %w", err)
	}

	// Create the result map
	resultMap := make(map[string]any, len(cols))
	for i, colName := range cols {
		val := values[i]
		// SQLite often returns []byte for TEXT columns, convert to string for usability.
		// Also handle potential nil values appropriately.
		if b, ok := val.([]byte); ok {
			resultMap[colName] = string(b)
		} else {
			resultMap[colName] = val // Keep nil as nil, numbers as numbers, etc.
		}
	}

	return resultMap, nil
}

func (db *DB) GetLastKnownTimestamp(userID int64, source TrackSource) (*time.Time, error) {
	if !source.IsValid() {
		return nil, fmt.Errorf("invalid source %q", source)
	}

	var lastTimestamp time.Time
	err := db.QueryRow(`
		SELECT timestamp
		FROM tracks
		WHERE user_id = ? AND source = ?
		ORDER BY timestamp DESC
		LIMIT 1`, userID, source).Scan(&lastTimestamp)

	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to query last track timestamp for user %d: %w", userID, err)
	}

	return &lastTimestamp, nil
}

//
