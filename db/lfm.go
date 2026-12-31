package db

import (
	"database/sql"
	"errors"
	"time"

	"github.com/teal-fm/piper/models"
)

func (db *DB) AddLastFMUsername(userID int64, lastfmUsername string) error {
	// Clearing the cached avatar makes the next page load re-fetch it.
	_, err := db.Exec(`
    UPDATE users
    SET lastfm_username = ?,
        lastfm_avatar_url = NULL
    WHERE id = ?`, lastfmUsername, userID)

	return err
}

// ClearLastFMUsername unlinks the Last.fm account, writing NULL so "linked"
// stays a nullness check everywhere.
func (db *DB) ClearLastFMUsername(userID int64) error {
	_, err := db.Exec(`
    UPDATE users
    SET lastfm_username = NULL,
        lastfm_avatar_url = NULL
    WHERE id = ?`, userID)

	return err
}

// SaveLastFMAvatarURL caches the avatar from user.getinfo. An empty url records
// that the account has no avatar, so we stop asking.
func (db *DB) SaveLastFMAvatarURL(userID int64, avatarURL string) error {
	_, err := db.Exec(`
    UPDATE users
    SET lastfm_avatar_url = ?
    WHERE id = ?`, avatarURL, userID)

	return err
}

func (db *DB) GetAllUsersWithLastFM() ([]*models.User, error) {
	rows, err := db.Query(`
    SELECT id, username, email, lastfm_username
    FROM users
    WHERE lastfm_username IS NOT NULL
    ORDER BY id`)

	if err != nil {
		return nil, err
	}
	defer func(rows *sql.Rows) {
		err := rows.Close()
		if err != nil {
			db.logger.Printf("Error closing rows: %s", err)
		}
	}(rows)

	var users []*models.User

	for rows.Next() {
		user := &models.User{}
		err := rows.Scan(
			&user.ID, &user.Username, &user.Email, &user.LastFMUsername)
		if err != nil {
			return nil, err
		}
		users = append(users, user)
	}

	return users, nil
}

func (db *DB) GetUserByLastFM(lastfmUsername string) (*models.User, error) {
	row := db.QueryRow(`
    SELECT id, username, email, atproto_did, most_recent_at_session_id, created_at, updated_at, lastfm_username
    FROM users
    WHERE lastfm_username = ?`, lastfmUsername)

	user := &models.User{}
	err := row.Scan(
		&user.ID, &user.Username, &user.Email, &user.ATProtoDID, &user.MostRecentAtProtoSessionID,
		&user.CreatedAt, &user.UpdatedAt, &user.LastFMUsername)
	if err != nil {
		return nil, err
	}

	return user, nil
}

// HasLastFMListen checks the scrobble's source identity, falling back to name
// and second for rows saved before Last.fm scrobbles carried an identity.
func (db *DB) HasLastFMListen(userID int64, sourceIdentity, name string, timestamp time.Time) (bool, error) {
	var exists bool
	err := db.QueryRow(`
		SELECT EXISTS(
			SELECT 1 FROM tracks WHERE user_id = ? AND source = ? AND (
				source_identity = ?
				OR (source_identity IS NULL AND timestamp = ? AND (name = ? OR submitted_name = ?))
			)
		)`, userID, SourceLastfm, sourceIdentity, timestamp, name, name).Scan(&exists)
	return exists, err
}

func (db *DB) SaveLastFMTrack(userID int64, sourceIdentity string, track *models.Track) (int64, error) {
	if sourceIdentity == "" {
		return 0, errors.New("Last.fm source identity is required")
	}
	return db.saveTrack(userID, SourceLastfm, track, &sourceIdentity, nil)
}
