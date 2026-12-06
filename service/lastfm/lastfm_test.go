package lastfm

import (
	"context"
	"testing"
	"time"

	"github.com/teal-fm/piper/db"
	"github.com/teal-fm/piper/models"
)

type fakePlayingNow struct {
	published []string
	clears    int
}

func (f *fakePlayingNow) PublishPlayingNow(_ context.Context, _ int64, track *models.Track) error {
	f.published = append(f.published, track.Name)
	return nil
}

func (f *fakePlayingNow) ClearPlayingNow(_ context.Context, _ int64) error {
	f.clears++
	return nil
}

func setupLastFMTest(t *testing.T, username string) (*db.DB, int64, *Service, *fakePlayingNow) {
	t.Helper()
	database, err := db.New(":memory:")
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	if err := database.Initialize(); err != nil {
		t.Fatalf("db.Initialize: %v", err)
	}
	t.Cleanup(func() { database.Close() })

	userID, err := database.CreateUser(&models.User{})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := database.AddLastFMUsername(userID, username); err != nil {
		t.Fatalf("AddLastFMUsername: %v", err)
	}

	pn := &fakePlayingNow{}
	svc := NewLastFMService(database, "test-key", nil, nil, pn)
	return database, userID, svc, pn
}

func stampedTrack(name, artist string, at time.Time) Track {
	return Track{
		Name:   name,
		Artist: Artist{Text: artist},
		Album:  Album{Text: "Test Album"},
		Date:   &TrackDate{Time: at.UTC()},
	}
}

func TestProcessTracksMultiTrackBatchSinceWatermark(t *testing.T) {
	database, userID, svc, _ := setupLastFMTest(t, "alice")
	base := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	if _, err := database.SaveTrack(userID, db.SourceLastfm, &models.Track{
		Name:           "Old Track",
		Artist:         []models.Artist{{Name: "Artist"}},
		ServiceBaseUrl: "last.fm",
		Timestamp:      base,
		HasStamped:     true,
	}); err != nil {
		t.Fatalf("seed SaveTrack: %v", err)
	}

	// Last.fm returns newest tracks first.
	batch := []Track{
		stampedTrack("Track 3", "Artist", base.Add(3*time.Minute)),
		stampedTrack("Track 2", "Artist", base.Add(2*time.Minute)),
		stampedTrack("Track 1", "Artist", base.Add(1*time.Minute)),
		stampedTrack("Old Track", "Artist", base),
	}

	if err := svc.processTracks(context.Background(), "alice", batch); err != nil {
		t.Fatalf("processTracks: %v", err)
	}

	for _, tc := range []struct {
		name string
		at   time.Time
	}{
		{"Track 1", base.Add(1 * time.Minute)},
		{"Track 2", base.Add(2 * time.Minute)},
		{"Track 3", base.Add(3 * time.Minute)},
	} {
		exists, err := database.HasTrackListen(userID, db.SourceLastfm, tc.name, tc.at)
		if err != nil {
			t.Fatalf("HasTrackListen(%s): %v", tc.name, err)
		}
		if !exists {
			t.Errorf("expected %q at %s to be saved", tc.name, tc.at.Format(time.RFC3339))
		}
	}
}

func TestProcessTracksInitialSyncImportsOnlyLatest(t *testing.T) {
	database, userID, svc, _ := setupLastFMTest(t, "bob")
	base := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	batch := []Track{
		stampedTrack("Latest", "Artist", base.Add(2*time.Minute)),
		stampedTrack("Older", "Artist", base.Add(1*time.Minute)),
	}

	if err := svc.processTracks(context.Background(), "bob", batch); err != nil {
		t.Fatalf("processTracks: %v", err)
	}

	latestSaved, err := database.HasTrackListen(userID, db.SourceLastfm, "Latest", base.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("HasTrackListen(Latest): %v", err)
	}
	if !latestSaved {
		t.Fatalf("expected Latest track to be saved on initial sync")
	}

	olderSaved, err := database.HasTrackListen(userID, db.SourceLastfm, "Older", base.Add(1*time.Minute))
	if err != nil {
		t.Fatalf("HasTrackListen(Older): %v", err)
	}
	if olderSaved {
		t.Errorf("expected Older track not to be backfilled on initial sync")
	}
}

func TestProcessTracksNilDateOnNonNowPlayingDoesNotPanic(t *testing.T) {
	database, userID, svc, _ := setupLastFMTest(t, "carol")
	base := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	if _, err := database.SaveTrack(userID, db.SourceLastfm, &models.Track{
		Name:           "Old Track",
		Artist:         []models.Artist{{Name: "Artist"}},
		ServiceBaseUrl: "last.fm",
		Timestamp:      base,
		HasStamped:     true,
	}); err != nil {
		t.Fatalf("seed SaveTrack: %v", err)
	}

	batch := []Track{
		{Name: "Unstamped", Artist: Artist{Text: "Artist"}},
		stampedTrack("New Track", "Artist", base.Add(1*time.Minute)),
	}

	if err := svc.processTracks(context.Background(), "carol", batch); err != nil {
		t.Fatalf("processTracks: %v", err)
	}

	saved, err := database.HasTrackListen(userID, db.SourceLastfm, "New Track", base.Add(1*time.Minute))
	if err != nil {
		t.Fatalf("HasTrackListen: %v", err)
	}
	if !saved {
		t.Errorf("expected New Track to be saved after skipping unstamped track")
	}
}

func TestProcessTracksRepublishesSameTrackAfterStop(t *testing.T) {
	_, _, svc, pn := setupLastFMTest(t, "dave")
	base := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	nowPlaying := Track{
		Name:   "Repeat Song",
		Artist: Artist{Text: "Artist"},
		Album:  Album{Text: "Album"},
		Attr: &struct {
			NowPlaying string `json:"nowplaying"`
		}{NowPlaying: "true"},
	}
	stamped := stampedTrack("Previous Song", "Artist", base)

	if err := svc.processTracks(context.Background(), "dave", []Track{nowPlaying, stamped}); err != nil {
		t.Fatalf("first poll: %v", err)
	}
	if err := svc.processTracks(context.Background(), "dave", []Track{stamped}); err != nil {
		t.Fatalf("stopped poll: %v", err)
	}
	if err := svc.processTracks(context.Background(), "dave", []Track{nowPlaying, stamped}); err != nil {
		t.Fatalf("resumed poll: %v", err)
	}

	if pn.clears != 1 {
		t.Errorf("clears = %d, want 1", pn.clears)
	}
	if len(pn.published) != 2 {
		t.Errorf("published = %v, want 2 publications of Repeat Song", pn.published)
	}
}
