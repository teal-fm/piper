package musicbrainz

import (
	"encoding/json"
	"testing"

	"github.com/teal-fm/piper/models"
)

func TestSelectBestRecordingArtistPreference(t *testing.T) {
	c := NewMetadataCleaner()
	recs := []Recording{
		{
			ID:    "tribute-id",
			Title: "Hologram",
			Score: 100,
			ArtistCredit: []ArtistCredit{{Name: "Tribute Band", Artist: struct {
				ID       string `json:"id"`
				Name     string `json:"name"`
				SortName string `json:"sort-name,omitempty"`
			}{ID: "art-trib", Name: "Tribute Band"}}},
		},
		{
			ID:    "orig-id",
			Title: "Hologram",
			Score: 95,
			ArtistCredit: []ArtistCredit{{Name: "NICO Touches the Walls", Artist: struct {
				ID       string `json:"id"`
				Name     string `json:"name"`
				SortName string `json:"sort-name,omitempty"`
			}{ID: "art-nico", Name: "NICO Touches the Walls"}}},
		},
	}
	got := selectBestRecording(recs, models.Track{
		Name:   "Hologram",
		Artist: []models.Artist{{Name: "NICO Touches the Walls"}},
	}, c)
	if got == nil || got.ID != "orig-id" {
		t.Fatalf("got %+v, want orig-id", got)
	}
}

func TestSelectBestRecordingHardening(t *testing.T) {
	c := NewMetadataCleaner()

	t.Run("nil cleaner does not panic", func(t *testing.T) {
		recs := []Recording{{ID: "rec-1", Title: "Owner of a Lonely Heart", Score: 100}}
		got := selectBestRecording(recs, models.Track{
			Name:  "Owner of a Lonely Heart",
			Album: "90125",
		}, nil)
		if got == nil || got.ID != "rec-1" {
			t.Fatalf("got %+v, want rec-1", got)
		}
	})

	t.Run("explicit JSON score 0 is rejected while omitted score defaults to 100", func(t *testing.T) {
		var res SearchResponse
		err := json.Unmarshal([]byte(`{
			"recordings":[
				{"id":"rec-zero","title":"Song","score":0},
				{"id":"rec-omitted","title":"Song"}
			]
		}`), &res)
		if err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		got := selectBestRecording(res.Recordings, models.Track{Name: "Song"}, c)
		if got == nil || got.ID != "rec-omitted" {
			t.Fatalf("got %+v, want rec-omitted", got)
		}
	})

	t.Run("prefers exact variant match over extra or partial variants and folds hyphens", func(t *testing.T) {
		recs := []Recording{
			{ID: "rec-extra", Title: "Song (Live) (Instrumental)", Score: 100},
			{ID: "rec-exact", Title: "Song (Live)", Score: 100},
		}
		got := selectBestRecording(recs, models.Track{Name: "Song (Live)"}, c)
		if got == nil || got.ID != "rec-exact" {
			t.Fatalf("got %+v, want rec-exact", got)
		}

		djRecs := []Recording{
			{ID: "rec-studio", Title: "Track", Score: 100},
			{ID: "rec-dj", Title: "Track (DJ Mix)", Score: 95},
		}
		gotDJ := selectBestRecording(djRecs, models.Track{Name: "Track (DJ-Mix)"}, c)
		if gotDJ == nil || gotDJ.ID != "rec-dj" {
			t.Fatalf("gotDJ %+v, want rec-dj", gotDJ)
		}

		// Partial overlap ("Live Forever (Acoustic)" vs "Song (Live)") does not receive exact variant bonus.
		partialRecs := []Recording{
			{ID: "rec-live-only", Title: "Live Forever (Live)", Score: 100},
			{ID: "rec-both", Title: "Live Forever (Live) (Acoustic)", Score: 100},
		}
		gotPartial := selectBestRecording(partialRecs, models.Track{Name: "Live Forever (Acoustic)"}, c)
		if gotPartial == nil || gotPartial.ID != "rec-both" {
			t.Fatalf("gotPartial %+v, want rec-both", gotPartial)
		}
	})
}

func TestLowConfidenceRecordingRules(t *testing.T) {
	c := NewMetadataCleaner()

	t.Run("defers 0-ISRC album-mismatch album without Compilation secondary-type", func(t *testing.T) {
		r := &Recording{
			ID:    "rec-mismatched-0isrc",
			Title: "Plastic Love",
			Releases: []Release{{
				ID:     "rel-wrong-album",
				Title:  "Japanese Sunday Soul - Volume 1",
				Status: "Official",
				ReleaseGroup: &ReleaseGroup{
					ID:          "rg-wrong-album",
					Title:       "Japanese Sunday Soul - Volume 1",
					PrimaryType: "Album",
				},
			}},
		}
		if !isLowConfidenceRecording(r, models.Track{Name: "Plastic Love", Album: "VARIETY"}, c) {
			t.Fatal("expected 0-ISRC album mismatch to be low-confidence")
		}
		if isLowConfidenceRecording(r, models.Track{Name: "Plastic Love", Album: "Japanese Sunday Soul - Volume 1"}, c) {
			t.Fatal("expected matching 0-ISRC album not to be low-confidence")
		}
	})

	t.Run("defers live-titled release for studio request and accepts for explicit live", func(t *testing.T) {
		r := &Recording{
			ID:    "rec-live-titled",
			Title: "강남스타일 (Gangnam Style)",
			ISRCs: []string{"KRA401400274"},
			Releases: []Release{{
				ID:     "rel-yg-live",
				Title:  "2014 YG FAMILY CONCERT IN SEOUL LIVE",
				Status: "Official",
			}},
		}
		if !isLowConfidenceRecording(r, models.Track{Name: "Gangnam Style"}, c) {
			t.Fatal("expected live-titled release without studio Album ReleaseGroup to be low-confidence")
		}
		if isLowConfidenceRecording(r, models.Track{Name: "Gangnam Style (Live)"}, c) {
			t.Fatal("expected explicit live track request not to treat live-titled release as low-confidence")
		}
	})

	t.Run("does not defer studio album whose title contains Live", func(t *testing.T) {
		r := &Recording{
			ID:    "rec-doll-parts",
			Title: "Doll Parts",
			ISRCs: []string{"USGF19463106"},
			Releases: []Release{{
				ID:           "rel-ltt",
				Title:        "Live Through This",
				Status:       "Official",
				ReleaseGroup: &ReleaseGroup{ID: "rg-ltt", Title: "Live Through This", PrimaryType: "Album"},
			}},
		}
		if isLowConfidenceRecording(r, models.Track{Name: "Doll Parts"}, c) {
			t.Fatal("expected studio album titled Live Through This not to be deferred")
		}
	})

	t.Run("defers compilation-only and mixed compilation plus live releases", func(t *testing.T) {
		compOnly := &Recording{
			ID:    "rec-comp-with-isrc",
			Title: "Gangnam Style (강남스타일)",
			ISRCs: []string{"USUM71210283"},
			Releases: []Release{{
				ID:     "rel-chart-comp",
				Title:  "Die ultimative Chart Show: 15 Jahre - Die erfolgreichsten Singles",
				Status: "Official",
				ReleaseGroup: &ReleaseGroup{
					ID:             "rg-chart-comp",
					PrimaryType:    "Album",
					SecondaryTypes: []string{"Compilation"},
				},
			}},
		}
		if !isLowConfidenceRecording(compOnly, models.Track{Name: "Gangnam Style"}, c) {
			t.Fatal("expected compilation-only recording to be deferred when album is empty")
		}
		if isLowConfidenceRecording(compOnly, models.Track{
			Name:  "Gangnam Style",
			Album: "Die ultimative Chart Show: 15 Jahre - Die erfolgreichsten Singles",
		}, c) {
			t.Fatal("expected compilation recording matching requested album not to be deferred")
		}

		mixed := &Recording{
			ID:    "rec-mixed",
			Title: "Hit Song",
			ISRCs: []string{"US1234567890"},
			Releases: []Release{
				{
					ID:           "rel-comp",
					Title:        "Greatest Hits",
					Status:       "Official",
					ReleaseGroup: &ReleaseGroup{PrimaryType: "Album", SecondaryTypes: []string{"Compilation"}},
				},
				{
					ID:           "rel-live",
					Title:        "Live 2020",
					Status:       "Official",
					ReleaseGroup: &ReleaseGroup{PrimaryType: "Album", SecondaryTypes: []string{"Live"}},
				},
			},
		}
		if !isLowConfidenceRecording(mixed, models.Track{Name: "Hit Song"}, c) {
			t.Fatal("expected recording with only Compilation + Live releases to be deferred")
		}
	})

	t.Run("defers remix in recording title unless requested", func(t *testing.T) {
		r := &Recording{
			ID:    "rec-cpk-remix",
			Title: "ワールドイズマイン (CPK! Remix)",
			ISRCs: []string{"JPZ922509314"},
			Releases: []Release{{
				ID:           "rel-cpk",
				Title:        "CPK! Remix",
				Status:       "Official",
				ReleaseGroup: &ReleaseGroup{ID: "rg-cpk", Title: "CPK! Remix", PrimaryType: "EP"},
			}},
		}
		if !isLowConfidenceRecording(r, models.Track{Name: "World Is Mine"}, c) {
			t.Fatal("expected remix in recording title to be low-confidence for studio track")
		}
		if isLowConfidenceRecording(r, models.Track{Name: "World Is Mine (Remix)"}, c) {
			t.Fatal("expected explicit remix request not to treat remix title as low-confidence")
		}
		liveForever := &Recording{
			ID:    "rec-live-forever",
			Title: "Live Forever",
			Releases: []Release{{
				ID:           "rel-dm",
				Title:        "Definitely Maybe",
				Status:       "Official",
				ReleaseGroup: &ReleaseGroup{ID: "rg-dm", Title: "Definitely Maybe", PrimaryType: "Album"},
			}},
		}
		if isLowConfidenceRecording(liveForever, models.Track{Name: "Live Forever"}, c) {
			t.Fatal("expected track whose own name starts with Live not to be low-confidence")
		}
	})
}

func TestGetBestReleaseStep1PrefersOfficialOverUntagged(t *testing.T) {
	s := newTestMBService(nil)
	releases := []Release{
		{
			ID:           "rel-untagged",
			Title:        "90125",
			Date:         "1983",
			Status:       "",
			ReleaseGroup: &ReleaseGroup{PrimaryType: "Album"},
		},
		{
			ID:           "rel-official",
			Title:        "90125",
			Date:         "1983-11-07",
			Status:       "Official",
			ReleaseGroup: &ReleaseGroup{PrimaryType: "Album"},
		},
	}
	got := s.GetBestRelease(releases, "Owner of a Lonely Heart", "90125")
	if got == nil || got.ID != "rel-official" {
		t.Fatalf("got release=%+v, want rel-official", got)
	}
}
