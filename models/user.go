package models

import "time"

// User an end user of piper
type User struct {
	ID       int64
	Username *string
	Email    *string

	// spotify information
	SpotifyID    *string
	AccessToken  *string
	RefreshToken *string
	TokenExpiry  *time.Time

	// lfm information
	LastFMUsername *string
	// An empty (but non-nil) value means the account has no avatar.
	LastFMAvatarURL *string

	// ListenBrainz information. The token is used to prove account ownership
	// and authenticate API requests. It must never be returned to clients.
	ListenBrainzUsername *string
	ListenBrainzToken    *string
	ListenBrainzSyncedAt *time.Time

	// Apple Music
	AppleMusicUserToken *string
	// When Apple started refusing AppleMusicUserToken, or nil while it works.
	AppleMusicRejectedAt *time.Time

	// atp info
	ATProtoDID *string
	//This is meant to only be used by the automated music stamping service. If the user ever does an
	//atproto action from the web ui use the atproto session id for the logged-in session
	MostRecentAtProtoSessionID *string

	// Public profile, cached from the Bluesky AppView.
	Handle           *string
	DisplayName      *string
	AvatarURL        *string
	ProfileFetchedAt *time.Time
	//ATProtoAccessToken  *string
	//ATProtoRefreshToken *string
	//ATProtoTokenExpiry  *time.Time

	CreatedAt time.Time
	UpdatedAt time.Time
}

// SpotifyNeedsReconnect reports whether Spotify is linked but piper can no
// longer get an access token. The refresh token is cleared when Spotify rejects
// it, and nothing but signing in again brings it back.
func (u *User) SpotifyNeedsReconnect() bool {
	return u.SpotifyID != nil && (u.RefreshToken == nil || *u.RefreshToken == "")
}

// AppleMusicNeedsReconnect reports whether Apple Music is linked but Apple
// refuses the user token, as it does after a password change.
func (u *User) AppleMusicNeedsReconnect() bool {
	return u.AppleMusicUserToken != nil && *u.AppleMusicUserToken != "" && u.AppleMusicRejectedAt != nil
}
