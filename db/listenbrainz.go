package db

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/teal-fm/piper/models"
)

// HasListenBrainzTrack checks the current key and the exact pre-upgrade keys.
func (db *DB) HasListenBrainzTrack(userID int64, sourceIdentity, legacySubmitted, legacyMapped string) (bool, error) {
	var exists bool
	err := db.QueryRow(`
		SELECT EXISTS(SELECT 1 FROM tracks WHERE user_id = ? AND source = ? AND source_identity IN (?, ?, ?))
	`, userID, SourceListenBrainz, sourceIdentity, legacySubmitted, legacyMapped).Scan(&exists)
	return exists, err
}

type ListenBrainzLegacyIdentity struct {
	Key           string
	RecordingMBID string
}

// ListenBrainzLegacyIdentities finds old, unprefixed SHA-256 keys for the same track and second.
func (db *DB) ListenBrainzLegacyIdentities(userID int64, track *models.Track) ([]ListenBrainzLegacyIdentity, error) {
	rows, err := db.Query(`
		SELECT source_identity, recording_mbid FROM tracks
		WHERE user_id = ? AND source = ? AND timestamp = ? AND name = ? AND album = ?
			AND length(source_identity) = 64 AND recording_mbid IS NOT NULL
	`, userID, SourceListenBrainz, track.Timestamp, track.Name, track.Album)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var identities []ListenBrainzLegacyIdentity
	for rows.Next() {
		var identity ListenBrainzLegacyIdentity
		if err := rows.Scan(&identity.Key, &identity.RecordingMBID); err != nil {
			return nil, err
		}
		identities = append(identities, identity)
	}
	return identities, rows.Err()
}

var ErrListenBrainzLinkChanged = errors.New("ListenBrainz account changed during sync")

func checkListenBrainzLink(q interface{ QueryRow(string, ...any) *sql.Row }, user *models.User) error {
	var exists bool
	if err := q.QueryRow(`SELECT EXISTS(SELECT 1 FROM users WHERE id = ? AND listenbrainz_username = ? AND listenbrainz_token = ?)`, user.ID, user.ListenBrainzUsername, user.ListenBrainzToken).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrListenBrainzLinkChanged
	}
	return nil
}

func (db *DB) CheckListenBrainzLink(user *models.User) error {
	return checkListenBrainzLink(db, user)
}

func (db *DB) SaveListenBrainzTrack(user *models.User, sourceIdentity string, track *models.Track) (int64, error) {
	if sourceIdentity == "" {
		return 0, errors.New("ListenBrainz source identity is required")
	}
	return db.saveTrack(user.ID, SourceListenBrainz, track, &sourceIdentity, user)
}

func (db *DB) LinkListenBrainz(userID int64, username, token string) error {
	if username == "" || token == "" {
		return errors.New("ListenBrainz username and token are required")
	}

	_, err := db.Exec(`
	UPDATE users
	SET listenbrainz_synced_at = CASE
	        WHEN listenbrainz_username = ? COLLATE NOCASE THEN listenbrainz_synced_at
	        ELSE NULL
	    END,
	    listenbrainz_username = ?,
	    listenbrainz_token = ?,
	    updated_at = ?
	WHERE id = ?`, username, username, token, time.Now().UTC(), userID)
	return err
}

func (db *DB) ClearListenBrainz(userID int64) error {
	_, err := db.Exec(`
	UPDATE users
	SET listenbrainz_username = NULL, listenbrainz_token = NULL,
	    listenbrainz_synced_at = NULL, updated_at = ?
	WHERE id = ?`, time.Now().UTC(), userID)
	return err
}

func (db *DB) GetAllUsersWithListenBrainz() ([]*models.User, error) {
	rows, err := db.Query(`
	SELECT id, atproto_did, most_recent_at_session_id, listenbrainz_username,
	       listenbrainz_token, listenbrainz_synced_at
	FROM users
	WHERE listenbrainz_username IS NOT NULL AND listenbrainz_token IS NOT NULL
	ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var users []*models.User
	for rows.Next() {
		user := &models.User{}
		if err := rows.Scan(
			&user.ID,
			&user.ATProtoDID,
			&user.MostRecentAtProtoSessionID,
			&user.ListenBrainzUsername,
			&user.ListenBrainzToken,
			&user.ListenBrainzSyncedAt,
		); err != nil {
			return nil, err
		}
		users = append(users, user)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return users, nil
}

func (db *DB) GetUserByListenBrainz(username string) (*models.User, error) {
	user := &models.User{}
	err := db.QueryRow(`
	SELECT id, atproto_did, most_recent_at_session_id, listenbrainz_username,
	       listenbrainz_token, listenbrainz_synced_at
	FROM users
	WHERE listenbrainz_username = ? COLLATE NOCASE`, username).Scan(
		&user.ID,
		&user.ATProtoDID,
		&user.MostRecentAtProtoSessionID,
		&user.ListenBrainzUsername,
		&user.ListenBrainzToken,
		&user.ListenBrainzSyncedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("getting ListenBrainz user %q: %w", username, err)
	}
	return user, nil
}

func (db *DB) SaveListenBrainzSyncTimestamp(user *models.User, timestamp time.Time) error {
	timestamp = timestamp.UTC()
	result, err := db.Exec(`
	UPDATE users
	SET listenbrainz_synced_at = CASE
	        WHEN listenbrainz_synced_at IS NULL OR listenbrainz_synced_at < ? THEN ?
	        ELSE listenbrainz_synced_at
	    END,
	    updated_at = ?
	WHERE id = ? AND listenbrainz_username = ? AND listenbrainz_token = ?`, timestamp, timestamp, time.Now().UTC(), user.ID, user.ListenBrainzUsername, user.ListenBrainzToken)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return ErrListenBrainzLinkChanged
	}
	return err
}
