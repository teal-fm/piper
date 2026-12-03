package musicbrainz

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/teal-fm/piper/models"
	"golang.org/x/time/rate"
)

func TestGenerateCacheKey(t *testing.T) {
	tests := []struct {
		name   string
		params SearchParams
		want   string
	}{
		{
			name: "with ISRC",
			params: SearchParams{
				Track:   "Test Song",
				Artist:  "Test Artist",
				Release: "Test Album",
				ISRC:    "USUM71801197",
			},
			want: "track=Test+Song&artist=Test+Artist&release=Test+Album&isrc=USUM71801197",
		},
		{
			name: "without ISRC",
			params: SearchParams{
				Track:   "Test Song",
				Artist:  "Test Artist",
				Release: "Test Album",
				ISRC:    "",
			},
			want: "track=Test+Song&artist=Test+Artist&release=Test+Album&isrc=",
		},
		{
			name: "with special characters",
			params: SearchParams{
				Track:   "Song & Dance",
				Artist:  "Artist/Band",
				Release: "Album: Title",
				ISRC:    "US-123",
			},
			want: "track=Song+%26+Dance&artist=Artist%2FBand&release=Album%3A+Title&isrc=US-123",
		},
		{
			name: "empty params",
			params: SearchParams{
				Track:   "",
				Artist:  "",
				Release: "",
				ISRC:    "",
			},
			want: "track=&artist=&release=&isrc=",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := generateCacheKey(tt.params)
			if got != tt.want {
				t.Errorf("generateCacheKey() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestBuildSearchQuery(t *testing.T) {
	tests := []struct {
		name   string
		params SearchParams
		want   string
	}{
		{
			name: "with ISRC",
			params: SearchParams{
				Track:   "Test Song",
				Artist:  "Test Artist",
				Release: "Test Album",
				ISRC:    "USUM71801197",
			},
			want: `isrc:"USUM71801197" AND recording:"Test Song" AND artist:"Test Artist" AND release:"Test Album"`,
		},
		{
			name: "without ISRC",
			params: SearchParams{
				Track:   "Test Song",
				Artist:  "Test Artist",
				Release: "Test Album",
				ISRC:    "",
			},
			want: `recording:"Test Song" AND artist:"Test Artist" AND release:"Test Album"`,
		},
		{
			name: "only ISRC",
			params: SearchParams{
				Track:   "",
				Artist:  "",
				Release: "",
				ISRC:    "USUM71801197",
			},
			want: `isrc:"USUM71801197"`,
		},
		{
			name: "only track and artist",
			params: SearchParams{
				Track:   "Test Song",
				Artist:  "Test Artist",
				Release: "",
				ISRC:    "",
			},
			want: `recording:"Test Song" AND artist:"Test Artist"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildSearchQuery(tt.params)
			if got != tt.want {
				t.Errorf("buildSearchQuery() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestBuildSearchEndpoint(t *testing.T) {
	tests := []struct {
		name  string
		query string
		want  string
	}{
		{
			name:  "basic query",
			query: `recording:"Test Song" AND artist:"Test Artist"`,
			want:  "https://musicbrainz.org/ws/2/recording?query=recording%3A%22Test+Song%22+AND+artist%3A%22Test+Artist%22&fmt=json&inc=artists+releases+isrcs",
		},
		{
			name:  "ISRC query",
			query: `isrc:"USUM71801197"`,
			want:  "https://musicbrainz.org/ws/2/recording?query=isrc%3A%22USUM71801197%22&fmt=json&inc=artists+releases+isrcs",
		},
		{
			name:  "empty query",
			query: "",
			want:  "https://musicbrainz.org/ws/2/recording?query=&fmt=json&inc=artists+releases+isrcs",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildSearchEndpoint(tt.query)
			if got != tt.want {
				t.Errorf("buildSearchEndpoint() = %v, want %v", got, tt.want)
			}
		})
	}
}

func newTestMBService(rt recordingTransport) *Service {
	s := NewMusicBrainzService(nil)
	s.limiter = rate.NewLimiter(rate.Inf, 1)
	s.retryBackoff = 0
	s.httpClient.Transport = rt
	return s
}

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     make(http.Header),
	}
}

func TestSearchMusicBrainzRetryOn503And429(t *testing.T) {
	t.Run("succeeds after 503 and 429", func(t *testing.T) {
		calls := 0
		s := newTestMBService(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return jsonResponse(http.StatusServiceUnavailable, "busy"), nil
			}
			if calls == 2 {
				return jsonResponse(http.StatusTooManyRequests, "slow down"), nil
			}
			return jsonResponse(http.StatusOK, `{"recordings":[{"id":"rec-1","title":"Hardline","score":100}]}`), nil
		})

		recs, err := s.SearchMusicBrainz(context.Background(), SearchParams{Track: "Hardline", Artist: "Julien Baker"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if calls != 3 {
			t.Fatalf("calls = %d, want 3", calls)
		}
		if len(recs) != 1 || recs[0].ID != "rec-1" {
			t.Fatalf("unexpected recordings: %+v", recs)
		}
	})

	t.Run("returns error after exhausting retries", func(t *testing.T) {
		calls := 0
		s := newTestMBService(func(r *http.Request) (*http.Response, error) {
			calls++
			return jsonResponse(http.StatusServiceUnavailable, "busy"), nil
		})

		_, err := s.SearchMusicBrainz(context.Background(), SearchParams{Track: "Hardline", Artist: "Julien Baker"})
		if err == nil {
			t.Fatal("expected error after exhausting retries, got nil")
		}
		if calls != maxRetryAttempts {
			t.Fatalf("calls = %d, want %d", calls, maxRetryAttempts)
		}
	})
}

func TestSelectBestRecording(t *testing.T) {
	c := NewMetadataCleaner("Latin")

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
	c := NewMetadataCleaner("Latin")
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
			expNorm := normalizeTitleForMatch(tt.expected)
			cleaned, _ := c.CleanRelease(tt.expected)
			cleanedNorm := normalizeTitleForMatch(cleaned)
			if got := matchesExpectedAlbum(tt.release, expNorm, cleanedNorm, c); got != tt.want {
				t.Errorf("matchesExpectedAlbum(%q, %q) = %v, want %v", tt.release, tt.expected, got, tt.want)
			}
		})
	}
}

func TestHydrateTrackNoReleaseFallback(t *testing.T) {
	var queries []string
	s := newTestMBService(func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query().Get("query")
		queries = append(queries, q)
		if strings.Contains(q, `release:"90125"`) {
			return jsonResponse(http.StatusOK, `{"recordings":[]}`), nil
		}
		return jsonResponse(http.StatusOK, `{
			"recordings":[{
				"id":"rec-yes",
				"title":"Owner of a Lonely Heart",
				"score":100,
				"length":267000,
				"artist-credit":[{"name":"Yes","artist":{"id":"art-yes","name":"Yes"}}],
				"releases":[{"id":"rel-90125","title":"90125","status":"Official","date":"1983-11-07","release-group":{"id":"rg-1","title":"90125","primary-type":"Album"}}]
			}]
		}`), nil
	})

	got, err := HydrateTrack(s, models.Track{
		Name:   "Owner of a Lonely Heart",
		Album:  "90125 (Deluxe Version)",
		Artist: []models.Artist{{Name: "Yes"}},
	})
	if err != nil {
		t.Fatalf("HydrateTrack failed: %v", err)
	}
	if got.RecordingMBID == nil || *got.RecordingMBID != "rec-yes" {
		t.Fatalf("got RecordingMBID=%v, want rec-yes", got.RecordingMBID)
	}
	if got.ReleaseMBID == nil || *got.ReleaseMBID != "rel-90125" {
		t.Fatalf("got ReleaseMBID=%v, want rel-90125", got.ReleaseMBID)
	}
	if len(queries) != 2 {
		t.Fatalf("expected 2 queries (with release, then without), got %d: %v", len(queries), queries)
	}
}

func TestHydrateTrackArtistAliasFallbackAndRomanizationStrip(t *testing.T) {
	artistLookups := 0
	s := newTestMBService(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/ws/2/artist" {
			artistLookups++
			return jsonResponse(http.StatusOK, `{
				"artists":[{
					"id":"arid-kenshi",
					"name":"米津玄師",
					"score":100,
					"aliases":[{"name":"Kenshi Yonezu"}]
				}]
			}`), nil
		}
		q := r.URL.Query().Get("query")
		if strings.Contains(q, "arid:arid-kenshi") && strings.Contains(q, `recording:"死神"`) {
			return jsonResponse(http.StatusOK, `{
				"recordings":[{
					"id":"rec-shinigami",
					"title":"死神",
					"score":100,
					"length":180000,
					"artist-credit":[{"name":"米津玄師","artist":{"id":"arid-kenshi","name":"米津玄師"}}],
					"releases":[{"id":"rel-paleblue","title":"Pale Blue","status":"Official","date":"2021-06-16","release-group":{"id":"rg-pb","title":"Pale Blue","primary-type":"Single"}}]
				}]
			}`), nil
		}
		return jsonResponse(http.StatusOK, `{"recordings":[]}`), nil
	})

	got, err := HydrateTrack(s, models.Track{
		Name:           "死神 - Shinigami",
		Album:          "Pale Blue",
		ServiceBaseUrl: "https://music.youtube.com",
		Artist:         []models.Artist{{Name: "Kenshi Yonezu"}},
	})
	if err != nil {
		t.Fatalf("HydrateTrack failed: %v", err)
	}
	if got.Name != "死神" {
		t.Fatalf("got Name=%q, want 死神", got.Name)
	}
	if got.RecordingMBID == nil || *got.RecordingMBID != "rec-shinigami" {
		t.Fatalf("got RecordingMBID=%v, want rec-shinigami", got.RecordingMBID)
	}
	if len(got.Artist) != 1 || got.Artist[0].Name != "米津玄師" {
		t.Fatalf("got Artist=%+v, want 米津玄師", got.Artist)
	}

	// Second track by same artist should hit artistCache.
	_, err = HydrateTrack(s, models.Track{
		Name:           "死神 - Shinigami",
		Album:          "LOST CORNER",
		ServiceBaseUrl: "https://music.youtube.com",
		Artist:         []models.Artist{{Name: "Kenshi Yonezu"}},
	})
	if err != nil {
		t.Fatalf("second HydrateTrack failed: %v", err)
	}
	if artistLookups != 1 {
		t.Fatalf("artistLookups = %d, want 1 (cached)", artistLookups)
	}
}

func TestIsYouTubeSource(t *testing.T) {
	tests := []struct {
		name  string
		track models.Track
		want  bool
	}{
		{name: "music.youtube.com host", track: models.Track{ServiceBaseUrl: "music.youtube.com"}, want: true},
		{name: "https music.youtube.com", track: models.Track{ServiceBaseUrl: "https://music.youtube.com"}, want: true},
		{name: "youtube.com host", track: models.Track{ServiceBaseUrl: "youtube.com"}, want: true},
		{name: "www.youtube.com host", track: models.Track{ServiceBaseUrl: "www.youtube.com"}, want: true},
		{name: "youtu.be host", track: models.Track{ServiceBaseUrl: "youtu.be"}, want: true},
		{name: "youtube name", track: models.Track{ServiceBaseUrl: "youtube"}, want: true},
		{name: "youtube music name", track: models.Track{ServiceBaseUrl: "YouTube Music"}, want: true},
		{name: "url fallback", track: models.Track{ServiceBaseUrl: "listenbrainz", URL: "https://music.youtube.com/watch?v=abc"}, want: true},
		{name: "last.fm", track: models.Track{ServiceBaseUrl: "last.fm"}, want: false},
		{name: "spotify", track: models.Track{ServiceBaseUrl: "open.spotify.com"}, want: false},
		{name: "apple music", track: models.Track{ServiceBaseUrl: "music.apple.com"}, want: false},
		{name: "empty", track: models.Track{}, want: false},
		{name: "notyoutube.com", track: models.Track{ServiceBaseUrl: "notyoutube.com"}, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isYouTubeSource(tt.track); got != tt.want {
				t.Errorf("isYouTubeSource(%+v) = %v, want %v", tt.track, got, tt.want)
			}
		})
	}
}

func TestHydrateTrackSkipsRomanizationStripForNonYouTube(t *testing.T) {
	var queries []string
	s := newTestMBService(func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query().Get("query")
		queries = append(queries, q)
		return jsonResponse(http.StatusOK, `{
			"recordings":[{
				"id":"rec-1",
				"title":"死神 - Shinigami",
				"score":100,
				"artist-credit":[{"name":"Kenshi Yonezu","artist":{"id":"art-1","name":"Kenshi Yonezu"}}]
			}]
		}`), nil
	})

	got, err := HydrateTrack(s, models.Track{
		Name:           "死神 - Shinigami",
		ServiceBaseUrl: "last.fm",
		Artist:         []models.Artist{{Name: "Kenshi Yonezu"}},
	})
	if err != nil {
		t.Fatalf("HydrateTrack failed: %v", err)
	}
	if got.Name != "死神 - Shinigami" {
		t.Fatalf("got Name=%q, want 死神 - Shinigami", got.Name)
	}
	if len(queries) == 0 || !strings.Contains(queries[0], `recording:"死神 - Shinigami"`) {
		t.Fatalf("expected unstripped query, got %v", queries)
	}
}

func TestHydrateTrackPreservesExplicitVariant(t *testing.T) {
	t.Run("matches raw instrumental variant before cleaned fallback", func(t *testing.T) {
		var queries []string
		s := newTestMBService(func(r *http.Request) (*http.Response, error) {
			q := r.URL.Query().Get("query")
			queries = append(queries, q)
			if strings.Contains(q, `recording:"Life Will Change - instrumental version"`) {
				return jsonResponse(http.StatusOK, `{
					"recordings":[{
						"id":"rec-inst",
						"title":"Life Will Change -instrumental version-",
						"score":100,
						"artist-credit":[{"name":"Atlus Sound Team","artist":{"id":"art-atlus","name":"Atlus Sound Team"}}]
					}]
				}`), nil
			}
			return jsonResponse(http.StatusOK, `{"recordings":[]}`), nil
		})

		got, err := HydrateTrack(s, models.Track{
			Name:   "Life Will Change - instrumental version",
			Artist: []models.Artist{{Name: "Atlus Sound Team"}},
		})
		if err != nil {
			t.Fatalf("HydrateTrack failed: %v", err)
		}
		if got.RecordingMBID == nil || *got.RecordingMBID != "rec-inst" {
			t.Fatalf("got RecordingMBID=%v, want rec-inst", got.RecordingMBID)
		}
		if len(queries) != 1 {
			t.Fatalf("expected 1 raw query, got %d: %v", len(queries), queries)
		}
	})

	t.Run("falls back to cleaned title when raw variant has no match", func(t *testing.T) {
		var queries []string
		s := newTestMBService(func(r *http.Request) (*http.Response, error) {
			q := r.URL.Query().Get("query")
			queries = append(queries, q)
			if strings.Contains(q, `recording:"Ride Like The Wind"`) {
				return jsonResponse(http.StatusOK, `{
					"recordings":[{
						"id":"rec-orig",
						"title":"Ride Like The Wind",
						"score":100,
						"artist-credit":[{"name":"Christopher Cross","artist":{"id":"art-cc","name":"Christopher Cross"}}]
					}]
				}`), nil
			}
			return jsonResponse(http.StatusOK, `{"recordings":[]}`), nil
		})

		got, err := HydrateTrack(s, models.Track{
			Name:   "Ride Like The Wind (Extended Mix)",
			Artist: []models.Artist{{Name: "Christopher Cross"}},
		})
		if err != nil {
			t.Fatalf("HydrateTrack failed: %v", err)
		}
		if got.RecordingMBID == nil || *got.RecordingMBID != "rec-orig" {
			t.Fatalf("got RecordingMBID=%v, want rec-orig", got.RecordingMBID)
		}
		if len(queries) != 2 {
			t.Fatalf("expected 2 queries (raw then cleaned), got %d: %v", len(queries), queries)
		}
	})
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
	c := NewMetadataCleaner("Latin")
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
			cleaned, _ := c.CleanRelease(tt.expected)
			got := matchesExpectedAlbum(tt.relTitle, normalizeTitleForMatch(tt.expected), normalizeTitleForMatch(cleaned), c)
			if got != tt.want {
				t.Errorf("matchesExpectedAlbum(%q, %q) = %v, want %v", tt.relTitle, tt.expected, got, tt.want)
			}
		})
	}
}
