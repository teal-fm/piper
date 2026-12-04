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

	cosmosRecs := []Recording{
		{
			ID:    "cover-id",
			Title: "一起去跑步",
			Score: 100,
			ArtistCredit: []ArtistCredit{{Name: "Other Band", Artist: struct {
				ID       string `json:"id"`
				Name     string `json:"name"`
				SortName string `json:"sort-name,omitempty"`
			}{ID: "art-other", Name: "Other Band"}}},
		},
		{
			ID:    "cosmos-id",
			Title: "一起去跑步",
			Score: 95,
			ArtistCredit: []ArtistCredit{{Name: "宇宙人", Artist: struct {
				ID       string `json:"id"`
				Name     string `json:"name"`
				SortName string `json:"sort-name,omitempty"`
			}{ID: "75fffb0e-184a-403f-8d5d-9dd822a58217", Name: "宇宙人"}}},
		},
	}
	gotCosmos := selectBestRecording(cosmosRecs, models.Track{
		Name:   "一起去跑步",
		Artist: []models.Artist{{Name: "宇宙人 Cosmos People"}},
	}, c)
	if gotCosmos == nil || gotCosmos.ID != "cosmos-id" {
		t.Fatalf("got %+v for bilingual artist preference, want cosmos-id", gotCosmos)
	}

	gotCosmosGuest := selectBestRecording(cosmosRecs, models.Track{
		Name:   "一起去跑步",
		Artist: []models.Artist{{Name: "宇宙人 Cosmos People & Guest"}},
	}, c)
	if gotCosmosGuest == nil || gotCosmosGuest.ID != "cosmos-id" {
		t.Fatalf("got %+v for cleaned bilingual artist preference, want cosmos-id", gotCosmosGuest)
	}

	withCollabRecs := []Recording{
		{
			ID:    "featured-solo-id",
			Title: "Collab Song",
			Score: 100,
			ArtistCredit: []ArtistCredit{{Name: "歌手B", Artist: struct {
				ID       string `json:"id"`
				Name     string `json:"name"`
				SortName string `json:"sort-name,omitempty"`
			}{ID: "art-b", Name: "歌手B"}}},
		},
		{
			ID:    "primary-a-id",
			Title: "Collab Song",
			Score: 95,
			ArtistCredit: []ArtistCredit{{Name: "ArtistA", Artist: struct {
				ID       string `json:"id"`
				Name     string `json:"name"`
				SortName string `json:"sort-name,omitempty"`
			}{ID: "art-a", Name: "ArtistA"}}},
		},
	}
	gotCollab := selectBestRecording(withCollabRecs, models.Track{
		Name:   "Collab Song",
		Artist: []models.Artist{{Name: "ArtistA with 歌手B"}},
	}, c)
	if gotCollab == nil || gotCollab.ID != "primary-a-id" {
		t.Fatalf("got %+v for 'with' collaboration preference, want primary-a-id", gotCollab)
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

	t.Run("defers bootleg-only recording even when bootleg release title matches expected album", func(t *testing.T) {
		bootleg := &Recording{
			ID:    "rec-bootleg-ram",
			Title: "Get Lucky",
			Releases: []Release{{
				ID:           "rel-boot-ram",
				Title:        "Random Access Memories",
				Status:       "Bootleg",
				ReleaseGroup: &ReleaseGroup{ID: "rg-boot-ram", Title: "Random Access Memories", PrimaryType: "Album"},
			}},
		}
		if !isLowConfidenceRecording(bootleg, models.Track{
			Name:  "Get Lucky (feat. Pharrell Williams and Nile Rodgers)",
			Album: "Random Access Memories",
		}, c) {
			t.Fatal("expected bootleg-only recording to be deferred even when bootleg release title matches album")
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

func TestSelectBestRecording(t *testing.T) {
	c := NewMetadataCleaner()

	t.Run("prefers studio over demo with higher lucene score", func(t *testing.T) {
		recs := []Recording{
			{
				ID:     "demo-id",
				Title:  "Expo ’86 (demo)",
				Score:  100,
				Length: 210000,
				Releases: []Release{{
					ID:     "rel-demo",
					Title:  "Transatlanticism Demos",
					Status: "Official",
				}},
			},
			{
				ID:     "studio-id",
				Title:  "Expo ’86",
				Score:  95,
				Length: 251000,
				Releases: []Release{{
					ID:     "rel-studio",
					Title:  "Transatlanticism",
					Status: "Official",
					ReleaseGroup: &ReleaseGroup{
						PrimaryType: "Album",
					},
				}},
			},
		}
		got := selectBestRecording(recs, models.Track{
			Name:       "Expo '86",
			Album:      "Transatlanticism",
			DurationMs: 251000,
		}, c)
		if got == nil || got.ID != "studio-id" {
			t.Fatalf("got %+v, want studio-id", got)
		}
	})

	t.Run("prefers official album over bootleg", func(t *testing.T) {
		recs := []Recording{
			{
				ID:    "bootleg-id",
				Title: "Owner of a Lonely Heart",
				Score: 100,
				Releases: []Release{{
					ID:     "rel-boot",
					Title:  "Live 1994",
					Status: "Bootleg",
				}},
			},
			{
				ID:    "official-id",
				Title: "Owner of a Lonely Heart",
				Score: 100,
				Releases: []Release{{
					ID:     "rel-90125",
					Title:  "90125",
					Status: "Official",
					ReleaseGroup: &ReleaseGroup{
						PrimaryType: "Album",
					},
				}},
			},
		}
		got := selectBestRecording(recs, models.Track{
			Name:  "Owner of a Lonely Heart",
			Album: "90125 (Deluxe Version)",
		}, c)
		if got == nil || got.ID != "official-id" {
			t.Fatalf("got %+v, want official-id", got)
		}
	})

	t.Run("rejects low score matches", func(t *testing.T) {
		recs := []Recording{
			{ID: "low-id", Title: "Wrong Song", Score: 60},
		}
		got := selectBestRecording(recs, models.Track{Name: "Right Song"}, c)
		if got != nil {
			t.Fatalf("expected nil for low score, got %+v", got)
		}
	})

	t.Run("studio recording with ISRCs and many releases beats bootleg rehearsals and remix", func(t *testing.T) {
		manyReleases := make([]Release, 25)
		for i := range manyReleases {
			manyReleases[i] = Release{
				ID:     "rel-comp",
				Title:  "80s Compilation",
				Status: "Official",
				ReleaseGroup: &ReleaseGroup{
					PrimaryType:    "Album",
					SecondaryTypes: []string{"Compilation"},
				},
			}
		}
		recs := []Recording{
			{
				ID:     "rehearsal-bootleg",
				Title:  "Owner of a Lonely Heart",
				Score:  100,
				Length: 429000,
				Releases: []Release{{
					ID:     "rel-reh",
					Title:  "90125 Rehearsals",
					Status: "Bootleg",
					ReleaseGroup: &ReleaseGroup{
						PrimaryType:    "Album",
						SecondaryTypes: []string{"Live"},
					},
				}},
			},
			{
				ID:     "extended-remix",
				Title:  "Owner of a Lonely Heart (extended remix)",
				Score:  80,
				Length: 425000,
				ISRCs:  []string{"USAT20000001"},
				Releases: []Release{{
					ID:     "rel-90125-remix",
					Title:  "90125",
					Status: "Official",
					ReleaseGroup: &ReleaseGroup{
						PrimaryType: "Album",
					},
				}},
			},
			{
				ID:       "studio-yes",
				Title:    "Owner of a Lonely Heart",
				Score:    67,
				Length:   267066,
				ISRCs:    []string{"USAT20100001", "USAT20100002", "USAT20100003", "USAT20100004", "USAT20100005", "USAT20100006", "USAT20100007", "USAT20100008"},
				Releases: manyReleases,
			},
		}
		got := selectBestRecording(recs, models.Track{
			Name:  "Owner of a Lonely Heart",
			Album: "90125 (Deluxe Version)",
		}, c)
		if got == nil || got.ID != "studio-yes" {
			t.Fatalf("got %+v, want studio-yes", got)
		}
	})

	t.Run("studio recording beats video, live disambiguation, and 0-ISRC duplicate", func(t *testing.T) {
		manyReleases := make([]Release, 25)
		manyReleases[0] = Release{
			ID:     "rel-so",
			Title:  "So",
			Status: "Official",
			ReleaseGroup: &ReleaseGroup{
				PrimaryType: "Album",
			},
		}
		for i := 1; i < len(manyReleases); i++ {
			manyReleases[i] = Release{
				ID:     "rel-other",
				Title:  "Before Us: A Brief History",
				Status: "Official",
				ReleaseGroup: &ReleaseGroup{
					PrimaryType:    "Album",
					SecondaryTypes: []string{"Compilation"},
				},
			}
		}
		recs := []Recording{
			{
				ID:     "video-rec",
				Title:  "Sledgehammer",
				Video:  true,
				Score:  100,
				Length: 347000,
				Releases: []Release{{
					ID:     "rel-vid",
					Title:  "So",
					Status: "Official",
					ReleaseGroup: &ReleaseGroup{
						PrimaryType: "Album",
					},
				}},
			},
			{
				ID:     "unmerged-dup",
				Title:  "Sledgehammer",
				Score:  100,
				Length: 390000,
				Releases: []Release{{
					ID:     "rel-dup",
					Title:  "So",
					Status: "Official",
					ReleaseGroup: &ReleaseGroup{
						PrimaryType: "Album",
					},
				}},
			},
			{
				ID:             "live-athens",
				Title:          "Sledgehammer",
				Disambiguation: "live, 1987-10: Lycabettus Theatre, Athens, Greece",
				Score:          92,
				Length:         306786,
				ISRCs:          []string{"GBAAA8700001"},
				Releases: []Release{{
					ID:     "rel-live",
					Title:  "Live in Athens 1987",
					Status: "Official",
					ReleaseGroup: &ReleaseGroup{
						PrimaryType:    "Album",
						SecondaryTypes: []string{"Live"},
					},
				}},
			},
			{
				ID:       "studio-pg",
				Title:    "Sledgehammer",
				Score:    78,
				Length:   314933,
				ISRCs:    []string{"GBAAA8600001", "GBAAA8600002"},
				Releases: manyReleases,
			},
		}
		got := selectBestRecording(recs, models.Track{
			Name:  "Sledgehammer",
			Album: "So (Remastered)",
		}, c)
		if got == nil || got.ID != "studio-pg" {
			t.Fatalf("got %+v, want studio-pg", got)
		}
	})

	t.Run("prefers requested instrumental variant over vocal", func(t *testing.T) {
		recs := []Recording{
			{
				ID:    "vocal-rec",
				Title: "Life Will Change",
				Score: 100,
			},
			{
				ID:    "inst-rec",
				Title: "Life Will Change -instrumental version-",
				Score: 95,
			},
		}
		got := selectBestRecording(recs, models.Track{
			Name: "Life Will Change - instrumental version",
		}, c)
		if got == nil || got.ID != "inst-rec" {
			t.Fatalf("got %+v, want inst-rec", got)
		}
	})
}

func TestNormalizeTitleForMatch(t *testing.T) {
	tests := []struct {
		name string
		a    string
		b    string
	}{
		{name: "fullwidth plus and space", a: "マルゲリータ　＋　アイナ", b: "マルゲリータ + アイナ"},
		{name: "fullwidth bang", a: "再見！我的愛人", b: "再見!我的愛人"},
		{name: "curly quotes", a: "Expo ’86 “Live”", b: `Expo '86 "Live"`},
		{name: "cjk corner brackets", a: "『ペルソナ5』オリジナル", b: "「ペルソナ5」オリジナル"},
		{name: "horizontal ellipsis", a: "…Baby One More Time", b: "...Baby One More Time"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if gotA, gotB := normalizeTitleForMatch(tt.a), normalizeTitleForMatch(tt.b); gotA != gotB {
				t.Errorf("normalizeTitleForMatch(%q)=%q != normalizeTitleForMatch(%q)=%q", tt.a, gotA, tt.b, gotB)
			}
		})
	}
}

func TestMatchesExpectedAlbum(t *testing.T) {
	c := NewMetadataCleaner()
	tests := []struct {
		name     string
		release  string
		expected string
		want     bool
	}{
		{name: "exact match", release: "90125", expected: "90125 (Deluxe Version)", want: true},
		{name: "deluxe edition paren", release: "90125 (Deluxe Version)", expected: "90125", want: true},
		{name: "bracketed remaster", release: "90125 [2004 Remaster]", expected: "90125", want: true},
		{name: "rejects rehearsals", release: "90125 Rehearsals", expected: "90125 (Deluxe Version)", want: false},
		{name: "rejects demos", release: "Transatlanticism Demos", expected: "Transatlanticism", want: false},
		{name: "rejects So Alive", release: "So Alive", expected: "So (Remastered)", want: false},
		{name: "rejects Drumless Edition", release: "Random Access Memories (Drumless Edition)", expected: "Random Access Memories", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			matcher := newAlbumMatcher(tt.expected, c)
			if got := matcher.matches(tt.release); got != tt.want {
				t.Errorf("newAlbumMatcher(%q).matches(%q) = %v, want %v", tt.expected, tt.release, got, tt.want)
			}
		})
	}
}

func TestGetBestReleaseOfficialCompilationBeforeUntagged(t *testing.T) {
	s := newTestMBService(nil)
	releases := []Release{
		{
			ID:           "rel-allee",
			Title:        "Allee Willis",
			Date:         "1980",
			Country:      "US",
			Status:       "",
			ReleaseGroup: &ReleaseGroup{ID: "rg-allee", Title: "Allee Willis", PrimaryType: "Album"},
		},
		{
			ID:           "rel-best",
			Title:        "The Best of Earth, Wind & Fire, Vol. 1",
			Date:         "1978-11",
			Country:      "US",
			Status:       "Official",
			ReleaseGroup: &ReleaseGroup{ID: "rg-best", Title: "The Best of Earth, Wind & Fire, Vol. 1", PrimaryType: "Album", SecondaryTypes: []string{"Compilation"}},
		},
	}

	got := s.GetBestRelease(releases, "September", "The Best of Earth, Wind & Fire, Vol. 1")
	if got == nil || got.ID != "rel-best" {
		t.Fatalf("got release=%+v, want rel-best", got)
	}

	gotNoExpected := s.GetBestRelease([]Release{
		{
			ID:           "rel-untagged",
			Title:        "Untagged Promo",
			Date:         "1978",
			Country:      "US",
			Status:       "",
			ReleaseGroup: &ReleaseGroup{ID: "rg-1", PrimaryType: "Album"},
		},
		{
			ID:           "rel-official",
			Title:        "Official Studio Album",
			Date:         "1979",
			Country:      "US",
			Status:       "Official",
			ReleaseGroup: &ReleaseGroup{ID: "rg-2", PrimaryType: "Album"},
		},
	}, "Some Song", "")
	if gotNoExpected == nil || gotNoExpected.ID != "rel-official" {
		t.Fatalf("got release=%+v, want rel-official before untagged", gotNoExpected)
	}
}

func TestMatchesExpectedAlbumPunctuationAndCrossScript(t *testing.T) {
	c := NewMetadataCleaner()
	tests := []struct {
		name     string
		relTitle string
		expected string
		want     bool
	}{
		{
			name:     "punctuation folding colon",
			relTitle: "FINAL FANTASY VII: Original Soundtrack",
			expected: "FINAL FANTASY VII Original Soundtrack",
			want:     true,
		},
		{
			name:     "cross-script cyrillic to latin",
			relTitle: "Группа крови",
			expected: "Gruppa Krovi",
			want:     true,
		},
		{
			name:     "cross-script katakana to latin",
			relTitle: "アイドル",
			expected: "Aidoru",
			want:     true,
		},
		{
			name:     "unrelated album returns false",
			relTitle: "Completely Different Album",
			expected: "FINAL FANTASY VII Original Soundtrack",
			want:     false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			matcher := newAlbumMatcher(tt.expected, c)
			got := matcher.matches(tt.relTitle)
			if got != tt.want {
				t.Errorf("newAlbumMatcher(%q).matches(%q) = %v, want %v", tt.expected, tt.relTitle, got, tt.want)
			}
		})
	}
}

func TestSelectBestRecordingSurroundMixAndTieBreaking(t *testing.T) {
	c := NewMetadataCleaner()

	t.Run("prefers canonical stereo studio recording over 0-ISRC 5.1 mix with higher lucene score", func(t *testing.T) {
		studioRel := Release{
			ID:           "rel-opera",
			Title:        "A Night at the Opera",
			Status:       "Official",
			ReleaseGroup: &ReleaseGroup{PrimaryType: "Album"},
		}
		manyOpera := make([]Release, 25)
		for i := range manyOpera {
			manyOpera[i] = studioRel
		}

		recs := []Recording{
			{
				ID:             "surround-51",
				Title:          "Bohemian Rhapsody",
				Disambiguation: "2001 5.1 mix",
				Score:          100,
				Releases:       []Release{studioRel},
			},
			{
				ID:       "canonical-stereo",
				Title:    "Bohemian Rhapsody",
				Score:    70,
				ISRCs:    []string{"GBCEE7500001"},
				Releases: manyOpera,
			},
		}

		got := selectBestRecording(recs, models.Track{
			Name:  "Bohemian Rhapsody - Remastered 2011",
			Album: "A Night at the Opera (2011 Remaster)",
		}, c)
		if got == nil || got.ID != "canonical-stereo" {
			t.Fatalf("got %+v, want canonical-stereo", got)
		}

		gotRequested := selectBestRecording(recs, models.Track{
			Name:  "Bohemian Rhapsody (5.1 Mix)",
			Album: "A Night at the Opera",
		}, c)
		if gotRequested == nil || gotRequested.ID != "surround-51" {
			t.Fatalf("got %+v for explicit 5.1 request, want surround-51", gotRequested)
		}
	})

	t.Run("breaks equal score ties deterministically by ISRC count then release count", func(t *testing.T) {
		white1 := Release{
			ID:           "rel-white1",
			Title:        "White1",
			Status:       "Official",
			ReleaseGroup: &ReleaseGroup{PrimaryType: "Album"},
		}
		fewerRels := Recording{
			ID:       "fewer-rels",
			Title:    "My Wall",
			Score:    100,
			ISRCs:    []string{"USZPA0901642"},
			Releases: []Release{white1, white1},
		}
		moreRels := Recording{
			ID:       "more-rels",
			Title:    "My Wall",
			Score:    100,
			ISRCs:    []string{"USZPA0300006"},
			Releases: []Release{white1, white1, white1, white1},
		}

		for _, order := range [][]Recording{
			{fewerRels, moreRels},
			{moreRels, fewerRels},
		} {
			got := selectBestRecording(order, models.Track{
				Name:  "My Wall",
				Album: "White1",
			}, c)
			if got == nil || got.ID != "more-rels" {
				t.Fatalf("got %+v, want more-rels regardless of order", got)
			}
		}
	})

	t.Run("prefers studio recording over radio mix with more releases", func(t *testing.T) {
		babyRel := Release{
			ID:           "rel-baby",
			Title:        "…Baby One More Time",
			Status:       "Official",
			ReleaseGroup: &ReleaseGroup{PrimaryType: "Album"},
		}
		tenRels := make([]Release, 10)
		for i := range tenRels {
			tenRels[i] = babyRel
		}
		recs := []Recording{
			{
				ID:       "radio-mix",
				Title:    "…Baby One More Time (Boy Wunder radio mix)",
				Score:    90,
				ISRCs:    []string{"USJI19810403"},
				Releases: tenRels,
			},
			{
				ID:       "main-rec",
				Title:    "…Baby One More Time",
				Score:    100,
				ISRCs:    []string{"USSM12209082"},
				Releases: []Release{babyRel, babyRel},
			},
		}
		got := selectBestRecording(recs, models.Track{
			Name:  "...Baby One More Time",
			Album: "...Baby One More Time",
		}, c)
		if got == nil || got.ID != "main-rec" {
			t.Fatalf("got %+v, want main-rec", got)
		}
	})
}
