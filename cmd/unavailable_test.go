package main

import (
	"testing"
	"time"

	"github.com/teal-fm/piper/db"
	"github.com/teal-fm/piper/models"
	"github.com/teal-fm/piper/pages"
)

func TestLastPlaysForDisabledServices(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()
	id, _ := createTestUser(t, database)
	spotify := time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC)
	apple := spotify.Add(time.Hour)
	for source, at := range map[db.TrackSource]time.Time{db.SourceSpotify: spotify, db.SourceAppleMusic: apple} {
		if _, err := database.SaveTrack(id, source, &models.Track{Name: "Track", Artist: []models.Artist{{Name: "Artist"}}, Timestamp: at}); err != nil {
			t.Fatal(err)
		}
	}
	nav := pages.NavBar{SpotifyConnected: true, AppleMusicConnected: true}
	got := withLastPlays(database, id, nav)
	if !got.SpotifyLastPlay.Equal(spotify) || !got.AppleMusicLastPlay.Equal(apple) {
		t.Fatalf("got Spotify %v and Apple Music %v, want %v and %v", got.SpotifyLastPlay, got.AppleMusicLastPlay, spotify, apple)
	}
}
