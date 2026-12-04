package listenbrainz

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/teal-fm/piper/db"
	"github.com/teal-fm/piper/models"
	"golang.org/x/time/rate"
)

func testDatabase(t *testing.T) *db.DB {
	t.Helper()
	database, err := db.New(filepath.Join(t.TempDir(), "piper.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Initialize(); err != nil {
		database.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	return database
}

func linkedUser(t *testing.T, database *db.DB, username, token string) *models.User {
	t.Helper()
	userID, err := database.CreateUser(&models.User{})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.LinkListenBrainz(userID, username, token); err != nil {
		t.Fatal(err)
	}
	user, err := database.GetUserByID(userID)
	if err != nil {
		t.Fatal(err)
	}
	return user
}

func testService(database *db.DB, server *httptest.Server, playingNow playingNowPublisher) *Service {
	service := NewService(database, server.URL, "piper/test (test@example.com)", nil, nil, playingNow)
	service.httpClient.Transport = server.Client().Transport
	service.limiter = rate.NewLimiter(rate.Inf, 1)
	return service
}

func TestValidateToken(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/1/validate-token" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Token secret" {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("User-Agent"); got != "piper/test (test@example.com)" {
			t.Errorf("User-Agent = %q", got)
		}
		json.NewEncoder(w).Encode(map[string]any{
			"code": 200, "valid": true, "user_name": "musicbrainz-user",
		})
	}))
	defer server.Close()

	username, err := testService(testDatabase(t), server, nil).ValidateToken(context.Background(), " secret ")
	if err != nil {
		t.Fatal(err)
	}
	if username != "musicbrainz-user" {
		t.Fatalf("username = %q", username)
	}
}

func TestSyncListensUsesResolvedMetadataAndDeduplicates(t *testing.T) {
	database := testDatabase(t)
	user := linkedUser(t, database, "rob", "secret")
	var calls int

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.EscapedPath() != "/1/user/rob/listens" {
			t.Errorf("path = %q", r.URL.EscapedPath())
		}
		wantCount := strconv.Itoa(initialSyncLimit)
		wantMinTS := ""
		if calls == 2 {
			wantCount = strconv.Itoa(updateSyncLimit)
			wantMinTS = "199"
		}
		if got := r.URL.Query().Get("count"); got != wantCount {
			t.Errorf("count = %q, want %q", got, wantCount)
		}
		if got := r.URL.Query().Get("min_ts"); got != wantMinTS {
			t.Errorf("min_ts = %q, want %q", got, wantMinTS)
		}
		if got := r.Header.Get("Authorization"); got != "Token secret" {
			t.Errorf("Authorization = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{
			"payload": {"count": 2, "user_id": "rob", "listens": [
				{"listened_at": 200, "track_metadata": {
					"artist_name": "Submitted Artist", "track_name": "Newer", "release_name": "Album",
					"additional_info": {"recording_mbid": "unverified", "tracknumber": "2", "spotify_id": "catalog-id", "origin_url": "https://www.youtube.com/watch?v=catalog-id", "music_service": "spotify"},
					"mbid_mapping": {
						"recording_mbid": "recording-2", "release_mbid": "release-2",
						"artists": [{"artist_mbid": "artist-2", "artist_credit_name": "Mapped Artist", "join_phrase": ""}],
						"url_rels": [{"type": "streaming", "url": "https://bandcamp.com/track/newer"}]
					}
				}},
				{"listened_at": 100, "track_metadata": {
					"artist_name": "First Artist", "track_name": "Older",
					"additional_info": {"duration": 123, "isrc": "ISRC1"}
				}}
			]}
		}`))
	}))
	defer server.Close()

	service := testService(database, server, nil)
	if err := service.syncListens(context.Background(), user); err != nil {
		t.Fatal(err)
	}
	if err := service.syncListens(context.Background(), user); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}

	tracks, err := database.GetRecentTracks(user.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(tracks) != 2 {
		t.Fatalf("stored %d tracks, want 2", len(tracks))
	}
	newer := tracks[0]
	if newer.Name != "Newer" || newer.RecordingMBID == nil || *newer.RecordingMBID != "recording-2" {
		t.Errorf("resolved recording was not stored: %+v", newer)
	}
	if newer.ReleaseMBID == nil || *newer.ReleaseMBID != "release-2" {
		t.Errorf("resolved release was not stored: %+v", newer.ReleaseMBID)
	}
	if len(newer.Artist) != 1 || newer.Artist[0].Name != "Mapped Artist" || newer.Artist[0].MBID == nil || *newer.Artist[0].MBID != "artist-2" {
		t.Errorf("resolved artist was not stored: %+v", newer.Artist)
	}
	if newer.URL != "https://listenbrainz.org/track/recording-2/" || newer.ServiceBaseUrl != "listenbrainz.org" {
		t.Errorf("incorrect listen provenance: url=%q service=%q", newer.URL, newer.ServiceBaseUrl)
	}
	older := tracks[1]
	if older.DurationMs != 123000 || older.ISRC != "ISRC1" {
		t.Errorf("additional_info was not stored: %+v", older)
	}
}

func TestSyncListensIncludesLatestSecond(t *testing.T) {
	database := testDatabase(t)
	user := linkedUser(t, database, "same-second", "secret")
	listenedAt := int64(100)
	storedListen := models.ListenBrainzPayload{ListenedAt: &listenedAt, TrackMetadata: models.ListenBrainzTrackMetadata{
		ArtistName: "Artist", TrackName: "Already stored",
	}}
	storedTrack := syncedTrack(&storedListen)
	if _, err := database.SaveListenBrainzTrack(user.ID, listenSourceIdentity(&storedListen), &storedTrack); err != nil {
		t.Fatal(err)
	}
	timestamp := time.Unix(listenedAt, 0).UTC()
	if err := database.SaveListenBrainzSyncTimestamp(user.ID, timestamp); err != nil {
		t.Fatal(err)
	}
	user.ListenBrainzSyncedAt = &timestamp

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("min_ts"); got != "99" {
			t.Errorf("min_ts = %q, want 99", got)
		}
		if got := r.URL.Query().Get("count"); got != strconv.Itoa(updateSyncLimit) {
			t.Errorf("count = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"payload":{"listens":[
			{"listened_at":100,"track_metadata":{"artist_name":"Artist","track_name":"Already stored"}},
			{"listened_at":100,"track_metadata":{"artist_name":"Artist","track_name":"Also at 100"}},
			{"listened_at":101,"track_metadata":{"artist_name":"Artist","track_name":"At 101"}}
		]}}`))
	}))
	defer server.Close()

	if err := testService(database, server, nil).syncListens(context.Background(), user); err != nil {
		t.Fatal(err)
	}
	tracks, err := database.GetRecentTracks(user.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(tracks) != 3 {
		t.Fatalf("stored %d tracks, want 3", len(tracks))
	}
}

func TestSyncListensDeduplicatesWhenMappingChanges(t *testing.T) {
	database := testDatabase(t)
	user := linkedUser(t, database, "listener", "secret")
	listenedAt := int64(200)
	listen := models.ListenBrainzPayload{ListenedAt: &listenedAt, TrackMetadata: models.ListenBrainzTrackMetadata{
		TrackName: "Song", ArtistName: "Artist",
	}}
	mappings := []*models.ListenBrainzMBIDMapping{
		nil, {RecordingMBID: "first-mapping"}, {RecordingMBID: "updated-mapping"}, nil,
	}
	request := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if request >= len(mappings) {
			t.Error("unexpected additional ListenBrainz request")
			http.Error(w, "no fixture response left", http.StatusBadRequest)
			return
		}
		if request > 0 && r.URL.Query().Get("min_ts") != "199" {
			t.Errorf("min_ts = %q, want 199", r.URL.Query().Get("min_ts"))
		}
		listen.TrackMetadata.MBIDMapping = mappings[request]
		request++
		json.NewEncoder(w).Encode(map[string]any{"payload": map[string]any{"listens": []models.ListenBrainzPayload{listen}}})
	}))
	defer server.Close()

	hydrations := 0
	for range mappings {
		service := testService(database, server, nil)
		service.hydrateTrack = func(context.Context, models.Track) (*models.Track, error) {
			hydrations++
			return nil, nil
		}
		if err := service.syncListens(context.Background(), user); err != nil {
			t.Fatal(err)
		}
		var err error
		user, err = database.GetUserByID(user.ID)
		if err != nil || user == nil || user.ListenBrainzSyncedAt == nil {
			t.Fatalf("sync cursor was not saved: %v", err)
		}
	}
	assertListenAndSubmissionCounts(t, database, user.ID, 1)
	if hydrations != 1 {
		t.Fatalf("hydrated %d times, want one attempt for the initial import", hydrations)
	}
}

func TestSyncListensRecognizesLegacyMappedIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, mapping, artist string
		emptyMSID             bool
		want                  int
	}{
		{"unchanged mapping", "legacy-mapped", "Artist", false, 1},
		{"changed mapping", "new-mapping", "Artist", false, 1},
		{"changed mapping with empty MSID", "new-mapping", "Artist", true, 1},
		{"removed mapping", "", "Artist", false, 1},
		{"different submitted artist", "new-mapping", "Other Artist", false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := testDatabase(t)
			user := linkedUser(t, database, "listener", "secret")
			listenedAt := int64(200)
			release := "Album"
			listen := models.ListenBrainzPayload{ListenedAt: &listenedAt, TrackMetadata: models.ListenBrainzTrackMetadata{
				TrackName: "Song", ArtistName: "Artist", ReleaseName: &release,
				MBIDMapping: &models.ListenBrainzMBIDMapping{RecordingMBID: "legacy-mapped"},
			}}
			if tc.emptyMSID {
				msid, mbid := "", "submitted"
				listen.TrackMetadata.AdditionalInfo = &models.ListenBrainzAdditionalInfo{RecordingMSID: &msid, RecordingMBID: &mbid}
			}
			// This is the key written by Piper v0.2.1 for the above payload.
			const previousKey = "ddf05968b2273bb47d614223dda91bf3afc01ed86ddbb8f1e726096499096989"
			track := syncedTrack(&listen)
			if _, err := database.SaveListenBrainzTrack(user.ID, previousKey, &track); err != nil {
				t.Fatal(err)
			}
			if err := database.SaveListenBrainzSyncTimestamp(user.ID, track.Timestamp); err != nil {
				t.Fatal(err)
			}
			user, err := database.GetUserByID(user.ID)
			if err != nil {
				t.Fatal(err)
			}
			listen.TrackMetadata.ArtistName = tc.artist
			listen.TrackMetadata.MBIDMapping = nil
			if tc.mapping != "" {
				listen.TrackMetadata.MBIDMapping = &models.ListenBrainzMBIDMapping{RecordingMBID: tc.mapping}
			}
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				json.NewEncoder(w).Encode(map[string]any{"payload": map[string]any{"listens": []models.ListenBrainzPayload{listen}}})
			}))
			defer server.Close()
			if err := testService(database, server, nil).syncListens(context.Background(), user); err != nil {
				t.Fatal(err)
			}
			assertListenAndSubmissionCounts(t, database, user.ID, tc.want)
		})
	}
}

func TestSyncListensKeepsDistinctSubmittedIDsInSameSecond(t *testing.T) {
	database := testDatabase(t)
	user := linkedUser(t, database, "listener", "secret")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"payload":{"listens":[
			{"listened_at":200,"track_metadata":{"track_name":"Song","artist_name":"Artist","additional_info":{"recording_msid":"first"},"mbid_mapping":{"recording_mbid":"same-mapping"}}},
			{"listened_at":200,"track_metadata":{"track_name":"Song","artist_name":"Artist","additional_info":{"recording_msid":"second"},"mbid_mapping":{"recording_mbid":"same-mapping"}}}
		]}}`))
	}))
	defer server.Close()
	service := testService(database, server, nil)
	for range 2 {
		if err := service.syncListens(context.Background(), user); err != nil {
			t.Fatal(err)
		}
	}
	assertListenAndSubmissionCounts(t, database, user.ID, 2)
}

func TestSyncListensReservesLegacyKeysForExactMatches(t *testing.T) {
	for _, tc := range []struct {
		name          string
		mappedLegacy  bool
		reverse       bool
		sharedMapping bool
	}{
		{name: "submitted first"},
		{name: "inferred first", reverse: true},
		{name: "legacy mapping, submitted first", mappedLegacy: true},
		{name: "legacy mapping, inferred first", mappedLegacy: true, reverse: true},
		{name: "shared mapping, inferred first", mappedLegacy: true, reverse: true, sharedMapping: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := testDatabase(t)
			user := linkedUser(t, database, "listener", "secret")
			timestamp, submitted := int64(200), "submitted-recording"
			explicit := models.ListenBrainzPayload{
				ListenedAt: &timestamp,
				TrackMetadata: models.ListenBrainzTrackMetadata{
					TrackName: "Song", ArtistName: "Artist",
					AdditionalInfo: &models.ListenBrainzAdditionalInfo{RecordingMBID: &submitted},
				},
			}
			mapped := explicit
			mapped.TrackMetadata.AdditionalInfo = nil
			mapped.TrackMetadata.MBIDMapping = &models.ListenBrainzMBIDMapping{RecordingMBID: "mapped-recording"}
			legacyRecording := submitted
			if tc.mappedLegacy {
				empty := ""
				explicit.TrackMetadata.AdditionalInfo.RecordingMSID = &empty
				legacyRecording = "legacy-mapping"
				explicit.TrackMetadata.MBIDMapping = &models.ListenBrainzMBIDMapping{RecordingMBID: legacyRecording}
				if tc.sharedMapping {
					mapped.TrackMetadata.MBIDMapping.RecordingMBID = legacyRecording
				}
			}
			track := syncedTrack(&explicit)
			if _, err := database.SaveListenBrainzTrack(user.ID, listenIdentity(&explicit, legacyRecording), &track); err != nil {
				t.Fatal(err)
			}
			listens := []models.ListenBrainzPayload{explicit, mapped}
			if tc.reverse {
				listens[0], listens[1] = listens[1], listens[0]
			}
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				json.NewEncoder(w).Encode(map[string]any{"payload": map[string]any{"listens": listens}})
			}))
			defer server.Close()
			service := testService(database, server, nil)
			for range 2 {
				if err := service.syncListens(context.Background(), user); err != nil {
					t.Fatal(err)
				}
			}
			assertListenAndSubmissionCounts(t, database, user.ID, 2)
		})
	}
}

func TestSyncListensKeepsDistinctTopLevelMSIDs(t *testing.T) {
	database := testDatabase(t)
	user := linkedUser(t, database, "listener", "secret")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"payload":{"listens":[
			{"listened_at":200,"recording_msid":"first","track_metadata":{"track_name":"Song","artist_name":"Artist"}},
			{"listened_at":200,"recording_msid":"second","track_metadata":{"track_name":"Song","artist_name":"Artist"}}
		]}}`))
	}))
	defer server.Close()
	service := testService(database, server, nil)
	for range 2 {
		if err := service.syncListens(context.Background(), user); err != nil {
			t.Fatal(err)
		}
	}
	assertListenAndSubmissionCounts(t, database, user.ID, 2)
}

func TestSyncListensKeepsDistinctMSIDsAtLegacyBoundary(t *testing.T) {
	database := testDatabase(t)
	user := linkedUser(t, database, "listener", "secret")
	timestamp := int64(200)
	legacy := models.ListenBrainzPayload{
		ListenedAt: &timestamp,
		TrackMetadata: models.ListenBrainzTrackMetadata{
			TrackName: "Song", ArtistName: "Artist",
			MBIDMapping: &models.ListenBrainzMBIDMapping{RecordingMBID: "same-mapping"},
		},
	}
	track := syncedTrack(&legacy)
	if _, err := database.SaveListenBrainzTrack(user.ID, listenIdentity(&legacy, "same-mapping"), &track); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"payload":{"listens":[
			{"listened_at":200,"recording_msid":"first","track_metadata":{"track_name":"Song","artist_name":"Artist","additional_info":{"duration_ms":180000},"mbid_mapping":{"recording_mbid":"same-mapping"}}},
			{"listened_at":200,"recording_msid":"second","track_metadata":{"track_name":"Song","artist_name":"Artist","additional_info":{"duration_ms":181000},"mbid_mapping":{"recording_mbid":"same-mapping"}}}
		]}}`))
	}))
	defer server.Close()
	service := testService(database, server, nil)
	for range 2 {
		if err := service.syncListens(context.Background(), user); err != nil {
			t.Fatal(err)
		}
	}
	// The legacy row does not say which MSID it came from. Keep it and import
	// both source records so that neither distinct listen disappears.
	assertListenAndSubmissionCounts(t, database, user.ID, 3)
}

func TestSyncListensRecoversLegacyEmptyRecording(t *testing.T) {
	for _, tc := range []struct {
		name      string
		submitted string
		mapping   string
		want      int
	}{
		{name: "mapping appears", submitted: "original-recording", mapping: "new-mapping", want: 1},
		{name: "different submitted recording", submitted: "different-recording", want: 2},
		{name: "different submitted recording with mapping", submitted: "different-recording", mapping: "new-mapping", want: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := testDatabase(t)
			user := linkedUser(t, database, "listener", "secret")
			timestamp, empty, original := int64(200), "", "original-recording"
			listen := models.ListenBrainzPayload{
				ListenedAt: &timestamp,
				TrackMetadata: models.ListenBrainzTrackMetadata{
					TrackName: "Song", ArtistName: "Artist",
					AdditionalInfo: &models.ListenBrainzAdditionalInfo{RecordingMSID: &empty, RecordingMBID: &original},
				},
			}
			track := syncedTrack(&listen)
			if _, err := database.SaveListenBrainzTrack(user.ID, listenIdentity(&listen, ""), &track); err != nil {
				t.Fatal(err)
			}
			listen.TrackMetadata.AdditionalInfo.RecordingMBID = &tc.submitted
			if tc.mapping != "" {
				listen.TrackMetadata.MBIDMapping = &models.ListenBrainzMBIDMapping{RecordingMBID: tc.mapping}
			}
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				json.NewEncoder(w).Encode(map[string]any{"payload": map[string]any{"listens": []models.ListenBrainzPayload{listen}}})
			}))
			defer server.Close()
			service := testService(database, server, nil)
			for range 2 {
				if err := service.syncListens(context.Background(), user); err != nil {
					t.Fatal(err)
				}
			}
			assertListenAndSubmissionCounts(t, database, user.ID, tc.want)
		})
	}
}

func TestSyncListensUsesRecordingMBIDWhenMSIDIsEmpty(t *testing.T) {
	database := testDatabase(t)
	user := linkedUser(t, database, "listener", "secret")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"payload":{"listens":[
			{"listened_at":200,"track_metadata":{"track_name":"Song","artist_name":"Artist","additional_info":{"recording_msid":"","recording_mbid":"first"},"mbid_mapping":{"recording_mbid":"mapped-first"}}},
			{"listened_at":200,"track_metadata":{"track_name":"Song","artist_name":"Artist","additional_info":{"recording_msid":"","recording_mbid":"second"},"mbid_mapping":{"recording_mbid":"mapped-second"}}}
		]}}`))
	}))
	defer server.Close()
	service := testService(database, server, nil)
	for range 2 {
		if err := service.syncListens(context.Background(), user); err != nil {
			t.Fatal(err)
		}
	}
	assertListenAndSubmissionCounts(t, database, user.ID, 2)
}

func assertListenAndSubmissionCounts(t *testing.T, database *db.DB, userID int64, want int) {
	t.Helper()
	tracks, err := database.GetRecentTracks(userID, 10)
	if err != nil || len(tracks) != want {
		t.Fatalf("stored %d listens, want %d, error %v", len(tracks), want, err)
	}
	submissions, err := database.ListUnpublishedPlays(userID, 10, 0)
	if err != nil || len(submissions) != want {
		t.Fatalf("queued %d plays, want %d, error %v", len(submissions), want, err)
	}
}

func TestSyncListensDeduplicatesWhenHydrationChanges(t *testing.T) {
	database := testDatabase(t)
	user := linkedUser(t, database, "retry", "secret")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"payload":{"listens":[{"listened_at":200,"track_metadata":{"artist_name":"Source Artist","track_name":"Song","release_name":"Source Album"}}]}}`))
	}))
	defer server.Close()

	service := testService(database, server, nil)
	attempts := 0
	service.hydrateTrack = func(_ context.Context, track models.Track) (*models.Track, error) {
		attempts++
		if attempts == 1 {
			return nil, errors.New("temporary MusicBrainz failure")
		}
		recording := "recording-id"
		track.Artist = []models.Artist{{Name: "Hydrated Artist"}}
		track.Album = "Hydrated Album"
		track.RecordingMBID = &recording
		track.DurationMs = 180000
		track.ISRC = "USABC1234567"
		return &track, nil
	}

	if err := service.syncListens(context.Background(), user); err != nil {
		t.Fatal(err)
	}
	if err := service.syncListens(context.Background(), user); err != nil {
		t.Fatal(err)
	}
	tracks, err := database.GetRecentTracks(user.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(tracks) != 1 {
		t.Fatalf("stored %d copies of one source listen", len(tracks))
	}
	submissions, err := database.ListUnpublishedPlays(user.ID, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(submissions) != 1 {
		t.Fatalf("queued %d submissions for one source listen", len(submissions))
	}
}

type fakePlayingNow struct {
	mu                  sync.Mutex
	published           []*models.Track
	cleared             []int64
	clearError          error
	clearAppliedOnError bool
	noSession           bool
	currentCID          string
}

func (f *fakePlayingNow) PublishPlayingNowWithCID(_ context.Context, _ int64, track *models.Track) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	copy := *track
	f.published = append(f.published, &copy)
	if f.noSession {
		return "", nil
	}
	f.currentCID = track.Name
	return f.currentCID, nil
}

func (f *fakePlayingNow) ClearPlayingNowIfCurrent(_ context.Context, userID int64, expectedCID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cleared = append(f.cleared, userID)
	err := f.clearError
	f.clearError = nil
	if (err == nil || f.clearAppliedOnError) && expectedCID == f.currentCID {
		f.currentCID = ""
	}
	return err
}

func TestSyncPlayingNowPublishesChangesAndClears(t *testing.T) {
	database := testDatabase(t)
	user := linkedUser(t, database, "listener", "secret")
	var requestCount int
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requestCount++
		w.Header().Set("Content-Type", "application/json")
		if requestCount <= 2 {
			w.Write([]byte(`{"payload":{"playing_now":true,"listens":[{"track_metadata":{"artist_name":"Artist","track_name":"Song","mbid_mapping":{"recording_mbid":"recording"}}}]}}`))
			return
		}
		w.Write([]byte(`{"payload":{"playing_now":false,"listens":[]}}`))
	}))
	defer server.Close()

	fake := &fakePlayingNow{}
	service := testService(database, server, fake)
	for range 3 {
		if err := service.syncPlayingNow(context.Background(), user); err != nil {
			t.Fatal(err)
		}
	}
	if len(fake.published) != 1 {
		t.Fatalf("published %d times, want 1", len(fake.published))
	}
	if fake.published[0].HasStamped {
		t.Error("playing-now track must not be marked as a completed listen")
	}
	if track := fake.published[0]; track.URL != "https://listenbrainz.org/track/recording/" || track.ServiceBaseUrl != "listenbrainz.org" {
		t.Errorf("incorrect playing-now provenance: url=%q service=%q", track.URL, track.ServiceBaseUrl)
	}
	if fake.published[0].RecordingMBID == nil || *fake.published[0].RecordingMBID != "recording" {
		t.Errorf("resolved recording missing: %+v", fake.published[0])
	}
	if len(fake.cleared) != 1 || fake.cleared[0] != user.ID {
		t.Errorf("cleared = %v", fake.cleared)
	}
}

func TestSyncPlayingNowRetriesFailedClear(t *testing.T) {
	t.Run("clears original publication", func(t *testing.T) {
		testPlayingNowClearRetry(t, "")
	})
	t.Run("preserves newer publication", func(t *testing.T) {
		testPlayingNowClearRetry(t, "newer-status")
	})
}

func testPlayingNowClearRetry(t *testing.T, newerCID string) {
	t.Helper()
	database := testDatabase(t)
	user := linkedUser(t, database, "listener", "secret")
	polls := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		polls++
		w.Header().Set("Content-Type", "application/json")
		if polls == 1 {
			w.Write([]byte(`{"payload":{"listens":[{"track_metadata":{"artist_name":"Artist","track_name":"Song"}}]}}`))
			return
		}
		w.Write([]byte(`{"payload":{"listens":[]}}`))
	}))
	defer server.Close()

	clearError := errors.New("temporary clear failure")
	publisher := &fakePlayingNow{clearError: clearError}
	service := testService(database, server, publisher)
	ctx := context.Background()
	if err := service.syncPlayingNow(ctx, user); err != nil {
		t.Fatal(err)
	}
	if err := service.syncPlayingNow(ctx, user); !errors.Is(err, clearError) {
		t.Fatalf("clearing returned %v, want %v", err, clearError)
	}
	if newerCID != "" {
		publisher.currentCID = newerCID
	}
	for range 2 {
		if err := service.syncPlayingNow(ctx, user); err != nil {
			t.Fatal(err)
		}
	}
	if len(publisher.cleared) != 2 {
		t.Fatalf("clear attempts = %d, want the initial attempt and one retry", len(publisher.cleared))
	}
	if publisher.currentCID != newerCID {
		t.Fatalf("status after retry = %q, want %q", publisher.currentCID, newerCID)
	}
}

func TestSyncPlayingNowRepublishesAfterUncertainClear(t *testing.T) {
	database := testDatabase(t)
	user := linkedUser(t, database, "listener", "secret")
	polls := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		polls++
		if polls == 2 {
			w.Write([]byte(`{"payload":{"listens":[]}}`))
			return
		}
		w.Write([]byte(`{"payload":{"listens":[{"track_metadata":{"artist_name":"Artist","track_name":"Song"}}]}}`))
	}))
	defer server.Close()

	timeout := errors.New("clear applied but response timed out")
	publisher := &fakePlayingNow{clearError: timeout, clearAppliedOnError: true}
	service := testService(database, server, publisher)
	ctx := context.Background()
	if err := service.syncPlayingNow(ctx, user); err != nil {
		t.Fatal(err)
	}
	if err := service.syncPlayingNow(ctx, user); !errors.Is(err, timeout) {
		t.Fatalf("clearing returned %v, want %v", err, timeout)
	}
	if err := service.syncPlayingNow(ctx, user); err != nil {
		t.Fatal(err)
	}
	if len(publisher.published) != 2 || publisher.currentCID != "Song" {
		t.Fatalf("published %d times, current publication %q", len(publisher.published), publisher.currentCID)
	}
}

func TestSyncPlayingNowSkipsRepeatWithoutSession(t *testing.T) {
	database := testDatabase(t)
	user := linkedUser(t, database, "listener", "secret")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"payload":{"listens":[{"track_metadata":{"artist_name":"Artist","track_name":"Song"}}]}}`))
	}))
	defer server.Close()

	publisher := &fakePlayingNow{noSession: true}
	service := testService(database, server, publisher)
	for range 2 {
		if err := service.syncPlayingNow(context.Background(), user); err != nil {
			t.Fatal(err)
		}
	}
	if len(publisher.published) != 1 {
		t.Fatalf("publish attempts = %d, want 1", len(publisher.published))
	}
}

func TestGetJSONReportsAPIErrors(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "bad token", http.StatusUnauthorized)
	}))
	defer server.Close()

	service := testService(testDatabase(t), server, nil)
	err := service.getJSON(context.Background(), "/1/validate-token", "secret", url.Values{}, &struct{}{})
	if err == nil || err.Error() != "ListenBrainz returned HTTP 401: bad token" {
		t.Fatalf("error = %v", err)
	}
}
