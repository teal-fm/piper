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

func seedLastFMTrack(t *testing.T, database *db.DB, userID int64, name string, at time.Time) {
	t.Helper()
	if _, err := database.SaveTrack(userID, db.SourceLastfm, &models.Track{
		Name:           name,
		Artist:         []models.Artist{{Name: "Artist"}},
		ServiceBaseUrl: "last.fm",
		Timestamp:      at,
		HasStamped:     true,
	}); err != nil {
		t.Fatalf("seed SaveTrack: %v", err)
	}
}

func lastFMTrackCount(t *testing.T, database *db.DB, userID int64, name string) int {
	t.Helper()
	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM tracks WHERE user_id = ? AND source = ? AND name = ?`, userID, db.SourceLastfm, name).Scan(&count); err != nil {
		t.Fatalf("count %s: %v", name, err)
	}
	return count
}

func TestProcessTracksRetriesAfterMidBatchSaveFailure(t *testing.T) {
	database, userID, svc, _ := setupLastFMTest(t, "erin")
	base := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	seedLastFMTrack(t, database, userID, "Old Track", base)

	if _, err := database.Exec(`CREATE TRIGGER fail_track_2 BEFORE INSERT ON tracks WHEN NEW.name = 'Track 2' BEGIN SELECT RAISE(ABORT, 'boom'); END`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	batch := []Track{
		stampedTrack("Track 3", "Artist", base.Add(2*time.Minute)),
		stampedTrack("Track 2", "Artist", base.Add(time.Minute)),
		// Shares a second with Track 2, so the retry must still find Track 2.
		stampedTrack("Track 1", "Artist", base.Add(time.Minute)),
		stampedTrack("Old Track", "Artist", base),
	}
	if err := svc.processTracks(context.Background(), "erin", batch); err == nil {
		t.Fatal("expected save failure")
	}
	for name, want := range map[string]int{"Track 1": 1, "Track 2": 0, "Track 3": 0} {
		if got := lastFMTrackCount(t, database, userID, name); got != want {
			t.Errorf("after failure %s count = %d, want %d", name, got, want)
		}
	}

	if _, err := database.Exec(`DROP TRIGGER fail_track_2`); err != nil {
		t.Fatalf("drop trigger: %v", err)
	}
	// The next poll fetches from the inclusive watermark left by Track 1.
	if err := svc.processTracks(context.Background(), "erin", batch[:3]); err != nil {
		t.Fatalf("retry processTracks: %v", err)
	}
	for _, name := range []string{"Old Track", "Track 1", "Track 2", "Track 3"} {
		if got := lastFMTrackCount(t, database, userID, name); got != 1 {
			t.Errorf("after retry %s count = %d, want 1", name, got)
		}
	}
}

func TestProcessTracksSameSecondBoundary(t *testing.T) {
	database, userID, svc, _ := setupLastFMTest(t, "frank")
	base := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	// Saved before Last.fm scrobbles carried a source identity.
	seedLastFMTrack(t, database, userID, "A", base)

	first := []Track{
		stampedTrack("B", "Artist", base),
		stampedTrack("A", "Artist", base),
	}
	if err := svc.processTracks(context.Background(), "frank", first); err != nil {
		t.Fatalf("first poll: %v", err)
	}
	second := append([]Track{stampedTrack("C", "Other Artist", base)}, first...)
	if err := svc.processTracks(context.Background(), "frank", second); err != nil {
		t.Fatalf("second poll: %v", err)
	}
	// Same name and second as B, but a different artist.
	third := append([]Track{stampedTrack("B", "Other Artist", base)}, second...)
	if err := svc.processTracks(context.Background(), "frank", third); err != nil {
		t.Fatalf("third poll: %v", err)
	}

	for name, want := range map[string]int{"A": 1, "B": 2, "C": 1} {
		if got := lastFMTrackCount(t, database, userID, name); got != want {
			t.Errorf("%s count = %d, want %d", name, got, want)
		}
	}
}

func TestProcessTracksCatchUpBudgetResumesOldestFirst(t *testing.T) {
	database, userID, svc, _ := setupLastFMTest(t, "gina")
	svc.catchUpBudget = 0
	base := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	seedLastFMTrack(t, database, userID, "Old Track", base)

	batch := []Track{
		stampedTrack("Track 3", "Artist", base.Add(3*time.Minute)),
		stampedTrack("Track 2", "Artist", base.Add(2*time.Minute)),
		stampedTrack("Track 1", "Artist", base.Add(time.Minute)),
		stampedTrack("Old Track", "Artist", base),
	}
	for poll, name := range []string{"Track 1", "Track 2", "Track 3"} {
		if err := svc.processTracks(context.Background(), "gina", batch); err != nil {
			t.Fatalf("poll %d: %v", poll+1, err)
		}
		if got := lastFMTrackCount(t, database, userID, name); got != 1 {
			t.Fatalf("poll %d: %s count = %d, want 1", poll+1, name, got)
		}
		last, err := database.GetLastKnownTimestamp(userID, db.SourceLastfm)
		if err != nil {
			t.Fatalf("GetLastKnownTimestamp: %v", err)
		}
		if want := base.Add(time.Duration(poll+1) * time.Minute); !last.Equal(want) {
			t.Fatalf("poll %d: watermark = %s, want %s", poll+1, last, want)
		}
	}
	if got := lastFMTrackCount(t, database, userID, "Old Track"); got != 1 {
		t.Errorf("Old Track count = %d, want 1", got)
	}
}
