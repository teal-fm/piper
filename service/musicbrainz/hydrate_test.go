package musicbrainz

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/teal-fm/piper/models"
)

func TestLuceneEscaping(t *testing.T) {
	q := buildSearchQuery(SearchParams{
		Track:   `Say "Hello" \ [Test]: *?`,
		Artist:  `A\B "C"`,
		Release: `Rel [1]: "Deluxe"`,
	})
	want := `recording:"Say \"Hello\" \\ [Test]: *?" AND artist:"A\\B \"C\"" AND release:"Rel [1]: \"Deluxe\""`
	if q != want {
		t.Fatalf("buildSearchQuery() = %s, want %s", q, want)
	}
}

func TestYouTubeAndNonYouTubeDashPreservation(t *testing.T) {
	s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query().Get("query")
		if strings.Contains(q, `recording:"死神"`) {
			return jsonResponse(http.StatusOK, `{
				"recordings":[{"id":"rec-inst","title":"死神","score":100,"artist-credit":[{"name":"米津玄師","artist":{"id":"art-1","name":"米津玄師"}}]}]
			}`), nil
		}
		return jsonResponse(http.StatusOK, `{
			"recordings":[{"id":"rec-nonyt","title":"死神 - Shinigami","score":100,"artist-credit":[{"name":"Kenshi Yonezu","artist":{"id":"art-2","name":"Kenshi Yonezu"}}]}]
		}`), nil
	})

	ytInst, err := HydrateTrack(s, models.Track{
		Name:           "死神 - Instrumental",
		ServiceBaseUrl: "https://music.youtube.com",
		Artist:         []models.Artist{{Name: "Kenshi Yonezu"}},
	})
	if err != nil {
		t.Fatalf("YouTube instrumental failed: %v", err)
	}
	if ytInst.Name != "死神 - Instrumental" {
		t.Fatalf("YouTube instrumental stripped suffix: got %q", ytInst.Name)
	}

	nonYT, err := HydrateTrack(s, models.Track{
		Name:           "死神 - Shinigami",
		ServiceBaseUrl: "open.spotify.com",
		Artist:         []models.Artist{{Name: "Kenshi Yonezu"}},
	})
	if err != nil {
		t.Fatalf("non-YouTube track failed: %v", err)
	}
	if nonYT.Name != "死神 - Shinigami" {
		t.Fatalf("non-YouTube track stripped suffix: got %q", nonYT.Name)
	}
}

func TestConcurrentHydrateTrackRace(t *testing.T) {
	s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
		return jsonResponse(http.StatusOK, `{
			"recordings":[{
				"id":"rec-race",
				"title":"Owner of a Lonely Heart",
				"score":100,
				"artist-credit":[{"name":"Yes","artist":{"id":"art-yes","name":"Yes"}}],
				"releases":[
					{"id":"rel-2","title":"Compilation","status":"Official","date":"2001"},
					{"id":"rel-1","title":"90125","status":"Official","date":"1983-11-07","release-group":{"id":"rg-1","title":"90125","primary-type":"Album"}},
					{"id":"rel-3","title":"Live","status":"Official","date":"1999"}
				]
			}]
		}`), nil
	})

	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := HydrateTrack(s, models.Track{
				Name:   "Owner of a Lonely Heart",
				Album:  "90125",
				Artist: []models.Artist{{Name: "Yes"}},
			})
			if err != nil {
				t.Errorf("concurrent HydrateTrack failed: %v", err)
				return
			}
			if got.ReleaseMBID == nil || *got.ReleaseMBID != "rel-1" {
				t.Errorf("got ReleaseMBID=%v, want rel-1", got.ReleaseMBID)
			}
		}()
	}
	wg.Wait()
}

func TestDualTitleNativeParenFallback(t *testing.T) {
	s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/ws/2/artist" {
			return jsonResponse(http.StatusOK, `{"artists":[{"id":"arid-bts","name":"방탄소년단","score":100,"aliases":[{"name":"BTS"}]}]}`), nil
		}
		q := r.URL.Query().Get("query")
		if strings.Contains(q, `recording:"봄날"`) {
			return jsonResponse(http.StatusOK, `{
				"recordings":[{
					"id":"rec-springday",
					"title":"봄날",
					"score":100,
					"length":274000,
					"artist-credit":[{"name":"방탄소년단","artist":{"id":"arid-bts","name":"방탄소년단"}}],
					"releases":[{"id":"rel-ynwa","title":"YOU NEVER WALK ALONE","status":"Official","release-group":{"id":"rg-ynwa","title":"YOU NEVER WALK ALONE","primary-type":"Album"}}]
				}]
			}`), nil
		}
		return jsonResponse(http.StatusOK, `{"recordings":[]}`), nil
	})

	got, err := HydrateTrack(s, models.Track{
		Name:   "봄날 (Spring Day)",
		Album:  "YOU NEVER WALK ALONE",
		Artist: []models.Artist{{Name: "BTS"}},
	})
	if err != nil {
		t.Fatalf("HydrateTrack failed: %v", err)
	}
	if got.Name != "봄날 (Spring Day)" {
		t.Fatalf("got Name=%q, want '봄날 (Spring Day)'", got.Name)
	}
	if got.RecordingMBID == nil || *got.RecordingMBID != "rec-springday" {
		t.Fatalf("got RecordingMBID=%v, want rec-springday", got.RecordingMBID)
	}
	if got.ReleaseMBID == nil || *got.ReleaseMBID != "rel-ynwa" {
		t.Fatalf("got ReleaseMBID=%v, want rel-ynwa", got.ReleaseMBID)
	}
}

func TestHydrateTrackLowConfidenceDeferral(t *testing.T) {
	t.Run("defers 0-ISRC compilation so Tier 5 finds canonical studio track", func(t *testing.T) {
		s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "api.deezer.com" {
				if r.URL.Path == "/search" {
					return jsonResponse(http.StatusOK, `{"data":[{"id":777,"title":"Plastic Love","duration":293,"artist":{"name":"Mariya Takeuchi"}}]}`), nil
				}
				return jsonResponse(http.StatusOK, `{"id":777,"isrc":"JPWP01801549"}`), nil
			}
			switch r.URL.Path {
			case "/ws/2/artist":
				return jsonResponse(http.StatusOK, `{"artists":[{"id":"arid-mariya","name":"竹内まりや","score":100,"aliases":[{"name":"Mariya Takeuchi"}]}]}`), nil
			case "/ws/2/release":
				return jsonResponse(http.StatusOK, `{"releases":[]}`), nil
			default:
				q := r.URL.Query().Get("query")
				if strings.Contains(q, `isrc:"JPWP01801549"`) {
					return jsonResponse(http.StatusOK, `{
						"recordings":[{
							"id":"rec-plastic-studio",
							"title":"プラスティック・ラブ",
							"score":100,
							"length":293000,
							"isrcs":["JPWP01801549"],
							"artist-credit":[{"name":"竹内まりや","artist":{"id":"arid-mariya","name":"竹内まりや"}}],
							"releases":[{"id":"rel-variety","title":"VARIETY","status":"Official","date":"1984-04-25","release-group":{"id":"rg-variety","title":"VARIETY","primary-type":"Album"}}]
						}]
					}`), nil
				}
				if strings.Contains(q, `recording:"Plastic Love"`) && !strings.Contains(q, "release:") {
					return jsonResponse(http.StatusOK, `{
						"recordings":[{
							"id":"rec-yt-comp",
							"title":"Plastic Love",
							"score":100,
							"length":160026,
							"artist-credit":[{"name":"Mariya Takeuchi","artist":{"id":"arid-mariya","name":"竹内まりや"}}],
							"releases":[{
								"id":"rel-comp",
								"title":"1 Hour of Smooth 70s-80s Japanese Grooves",
								"status":"Official",
								"release-group":{"id":"rg-comp","title":"1 Hour of Smooth 70s-80s Japanese Grooves","primary-type":"Album","secondary-types":["Compilation"]}
							}]
						}]
					}`), nil
				}
				return jsonResponse(http.StatusOK, `{"recordings":[]}`), nil
			}
		})

		got, err := HydrateTrack(s, models.Track{
			Name:   "Plastic Love",
			Album:  "VARIETY",
			Artist: []models.Artist{{Name: "Mariya Takeuchi"}},
		})
		if err != nil {
			t.Fatalf("HydrateTrack failed: %v", err)
		}
		if got.RecordingMBID == nil || *got.RecordingMBID != "rec-plastic-studio" {
			t.Fatalf("got RecordingMBID=%v, want rec-plastic-studio", got.RecordingMBID)
		}
		if got.ReleaseMBID == nil || *got.ReleaseMBID != "rel-variety" {
			t.Fatalf("got ReleaseMBID=%v, want rel-variety", got.ReleaseMBID)
		}
	})

	t.Run("returns stashed low-confidence fallback if later tiers find nothing", func(t *testing.T) {
		s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "api.deezer.com" {
				return jsonResponse(http.StatusOK, `{"data":[]}`), nil
			}
			if r.URL.Path == "/ws/2/artist" {
				return jsonResponse(http.StatusOK, `{"artists":[{"id":"arid-x","name":"Artist X","score":100}]}`), nil
			}
			if r.URL.Path == "/ws/2/release" {
				return jsonResponse(http.StatusOK, `{"releases":[]}`), nil
			}
			q := r.URL.Query().Get("query")
			if strings.Contains(q, `recording:"Live Only Song"`) {
				return jsonResponse(http.StatusOK, `{
					"recordings":[{
						"id":"rec-live-fallback",
						"title":"Live Only Song",
						"score":100,
						"artist-credit":[{"name":"Artist X","artist":{"id":"arid-x","name":"Artist X"}}],
						"releases":[{
							"id":"rel-live",
							"title":"Live in Tokyo",
							"status":"Official",
							"release-group":{"id":"rg-live","title":"Live in Tokyo","primary-type":"Album","secondary-types":["Live"]}
						}]
					}]
				}`), nil
			}
			return jsonResponse(http.StatusOK, `{"recordings":[]}`), nil
		})

		got, err := HydrateTrack(s, models.Track{
			Name:   "Live Only Song",
			Artist: []models.Artist{{Name: "Artist X"}},
		})
		if err != nil {
			t.Fatalf("HydrateTrack failed: %v", err)
		}
		if got.RecordingMBID == nil || *got.RecordingMBID != "rec-live-fallback" {
			t.Fatalf("got RecordingMBID=%v, want rec-live-fallback", got.RecordingMBID)
		}
	})

	t.Run("defers low-confidence Tier 4.5 BrowseArtistRecordings hit to Tier 5 Deezer ISRC", func(t *testing.T) {
		s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "api.deezer.com" {
				if r.URL.Path == "/search" {
					return jsonResponse(http.StatusOK, `{"data":[{"id":777,"title":"Plastic Love","duration":294,"artist":{"name":"Mariya Takeuchi"}}]}`), nil
				}
				return jsonResponse(http.StatusOK, `{"id":777,"isrc":"JPWP01801549"}`), nil
			}
			switch r.URL.Path {
			case "/ws/2/artist":
				return jsonResponse(http.StatusOK, `{"artists":[{"id":"arid-mariya","name":"竹内まりや","score":100,"aliases":[{"name":"Mariya Takeuchi"}]}]}`), nil
			case "/ws/2/release":
				return jsonResponse(http.StatusOK, `{"releases":[]}`), nil
			default:
				if r.URL.Query().Get("artist") == "arid-mariya" {
					return jsonResponse(http.StatusOK, `{
						"recordings":[{
							"id":"rec-t45-comp",
							"title":"Plastic Love",
							"length":294347,
							"artist-credit":[{"name":"竹内まりや","artist":{"id":"arid-mariya","name":"竹内まりや"}}]
						}]
					}`), nil
				}
				q := r.URL.Query().Get("query")
				if strings.Contains(q, "rid:rec-t45-comp") {
					return jsonResponse(http.StatusOK, `{
						"recordings":[{
							"id":"rec-t45-comp",
							"title":"Plastic Love",
							"score":100,
							"length":294347,
							"artist-credit":[{"name":"竹内まりや","artist":{"id":"arid-mariya","name":"竹内まりや"}}],
							"releases":[{
								"id":"rel-qeldf5",
								"title":"¡Qué Elegancia La De Francia! #QELDF5",
								"status":"Official",
								"release-group":{"id":"rg-qeldf5","title":"¡Qué Elegancia La De Francia! #QELDF5","primary-type":"Album","secondary-types":["Compilation","Soundtrack"]}
							}]
						}]
					}`), nil
				}
				if strings.Contains(q, `isrc:"JPWP01801549"`) {
					return jsonResponse(http.StatusOK, `{
						"recordings":[{
							"id":"rec-plastic-variety",
							"title":"プラスティック・ラブ",
							"score":100,
							"length":294000,
							"isrcs":["JPWP01801549"],
							"artist-credit":[{"name":"竹内まりや","artist":{"id":"arid-mariya","name":"竹内まりや"}}],
							"releases":[{"id":"rel-variety","title":"Variety","status":"Official","date":"1984-04-25","release-group":{"id":"rg-variety","title":"Variety","primary-type":"Album"}}]
						}]
					}`), nil
				}
				return jsonResponse(http.StatusOK, `{"recordings":[]}`), nil
			}
		})

		got, err := HydrateTrack(s, models.Track{
			Name:   "Plastic Love",
			Album:  "VARIETY",
			Artist: []models.Artist{{Name: "Mariya Takeuchi"}},
		})
		if err != nil {
			t.Fatalf("HydrateTrack failed: %v", err)
		}
		if got.RecordingMBID == nil || *got.RecordingMBID != "rec-plastic-variety" {
			t.Fatalf("got RecordingMBID=%v, want rec-plastic-variety", got.RecordingMBID)
		}
		if got.ReleaseMBID == nil || *got.ReleaseMBID != "rel-variety" {
			t.Fatalf("got ReleaseMBID=%v, want rel-variety", got.ReleaseMBID)
		}
	})
}

func TestHydrateTrackGauntletFixes(t *testing.T) {
	t.Run("multi-artist MBID plus phonetic release browse resolves Kino Gruppa Krovi", func(t *testing.T) {
		s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "api.deezer.com" {
				t.Fatal("Deezer should not be called when multi-artist phonetic release browse matches")
			}
			switch r.URL.Path {
			case "/ws/2/artist":
				return jsonResponse(http.StatusOK, `{
					"artists":[
						{"id":"arid-kino-uk","name":"Kino","score":100,"aliases":[{"name":"Kino (UK)"}]},
						{"id":"arid-kino-ru","name":"Кино","score":90,"aliases":[{"name":"Kino"}]}
					]
				}`), nil
			case "/ws/2/release":
				q := r.URL.Query().Get("query")
				if strings.Contains(q, "arid:arid-kino-uk") || strings.Contains(q, "arid:arid-kino-ru") {
					return jsonResponse(http.StatusOK, `{"releases":[]}`), nil
				}
				if r.URL.Query().Get("artist") == "arid-kino-uk" {
					return jsonResponse(http.StatusOK, `{"releases":[{"id":"rel-uk","title":"Picture","status":"Official","date":"2005"}]}`), nil
				}
				if r.URL.Query().Get("artist") == "arid-kino-ru" {
					return jsonResponse(http.StatusOK, `{"releases":[{"id":"rel-gruppa","title":"Группа крови","status":"Official","date":"1988","release-group":{"id":"rg-gruppa","title":"Группа крови","primary-type":"Album"}}]}`), nil
				}
				return jsonResponse(http.StatusOK, `{"releases":[]}`), nil
			case "/ws/2/release/rel-gruppa":
				return jsonResponse(http.StatusOK, `{
					"id":"rel-gruppa",
					"title":"Группа крови",
					"status":"Official",
					"media":[{"tracks":[{
						"title":"Группа крови",
						"length":286000,
						"artist-credit":[{"name":"Кино","artist":{"id":"arid-kino-ru","name":"Кино"}}],
						"recording":{"id":"rec-gruppa","title":"Группа крови","length":286000}
					}]}]
				}`), nil
			default:
				return jsonResponse(http.StatusOK, `{"recordings":[]}`), nil
			}
		})

		got, err := HydrateTrack(s, models.Track{
			Name:   "Gruppa Krovi",
			Album:  "Gruppa Krovi",
			Artist: []models.Artist{{Name: "Kino"}},
		})
		if err != nil {
			t.Fatalf("HydrateTrack failed: %v", err)
		}
		if got.RecordingMBID == nil || *got.RecordingMBID != "rec-gruppa" {
			t.Fatalf("got RecordingMBID=%v, want rec-gruppa", got.RecordingMBID)
		}
		if got.ReleaseMBID == nil || *got.ReleaseMBID != "rel-gruppa" {
			t.Fatalf("got ReleaseMBID=%v, want rel-gruppa", got.ReleaseMBID)
		}
	})

	t.Run("Untitled #1 (Vaka) falls back to Vaka subtitle", func(t *testing.T) {
		s := newTestMBService(func(r *http.Request) (*http.Response, error) {
			q := r.URL.Query().Get("query")
			if strings.Contains(q, `recording:"Vaka"`) {
				return jsonResponse(http.StatusOK, `{
					"recordings":[{
						"id":"rec-vaka",
						"title":"[Vaka]",
						"score":100,
						"length":398000,
						"artist-credit":[{"name":"Sigur Rós","artist":{"id":"arid-sigur","name":"Sigur Rós"}}],
						"releases":[{"id":"rel-parens","title":"( )","status":"Official","date":"2002-10-29","release-group":{"id":"rg-parens","title":"( )","primary-type":"Album"}}]
					}]
				}`), nil
			}
			return jsonResponse(http.StatusOK, `{"recordings":[]}`), nil
		})

		got, err := HydrateTrack(s, models.Track{
			Name:   "Untitled #1 (Vaka)",
			Album:  "( )",
			Artist: []models.Artist{{Name: "Sigur Rós"}},
		})
		if err != nil {
			t.Fatalf("HydrateTrack failed: %v", err)
		}
		if got.RecordingMBID == nil || *got.RecordingMBID != "rec-vaka" {
			t.Fatalf("got RecordingMBID=%v, want rec-vaka", got.RecordingMBID)
		}
	})

	t.Run("Tier 4.6 resolves supergroup release Accordion on Madvillainy and skips generic albums", func(t *testing.T) {
		releaseOnlyCalls := 0
		s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "api.deezer.com" {
				return jsonResponse(http.StatusOK, `{"data":[]}`), nil
			}
			if r.URL.Path == "/ws/2/artist" {
				return jsonResponse(http.StatusOK, `{"artists":[{"id":"arid-doom","name":"MF DOOM","score":100}]}`), nil
			}
			if r.URL.Path == "/ws/2/release" {
				return jsonResponse(http.StatusOK, `{"releases":[]}`), nil
			}
			q := r.URL.Query().Get("query")
			if strings.Contains(q, `recording:"Accordion"`) && strings.Contains(q, `release:"Madvillainy"`) && !strings.Contains(q, "artist:") && !strings.Contains(q, "arid:") {
				releaseOnlyCalls++
				return jsonResponse(http.StatusOK, `{
					"recordings":[{
						"id":"rec-accordion-madvillain",
						"title":"Accordion",
						"score":100,
						"length":118000,
						"isrcs":["US2S70465002"],
						"artist-credit":[{"name":"Madvillain","artist":{"id":"arid-madvillain","name":"Madvillain"}}],
						"releases":[{"id":"rel-madvillainy","title":"Madvillainy","status":"Official","date":"2004-03-23","release-group":{"id":"rg-mv","title":"Madvillainy","primary-type":"Album"}}]
					}]
				}`), nil
			}
			if strings.Contains(q, `recording:"Missing Song"`) && strings.Contains(q, `release:"Greatest Hits"`) && !strings.Contains(q, "artist:") && !strings.Contains(q, "arid:") {
				t.Fatal("Tier 4.6 should not query release-scoped search for generic album 'Greatest Hits'")
			}
			return jsonResponse(http.StatusOK, `{"recordings":[]}`), nil
		})

		got, err := HydrateTrack(s, models.Track{
			Name:   "Accordion",
			Album:  "Madvillainy",
			Artist: []models.Artist{{Name: "MF DOOM"}},
		})
		if err != nil {
			t.Fatalf("HydrateTrack failed: %v", err)
		}
		if got.RecordingMBID == nil || *got.RecordingMBID != "rec-accordion-madvillain" {
			t.Fatalf("got RecordingMBID=%v, want rec-accordion-madvillain", got.RecordingMBID)
		}
		if releaseOnlyCalls != 1 {
			t.Fatalf("expected 1 Tier 4.6 release-scoped query, got %d", releaseOnlyCalls)
		}

		_, err = HydrateTrack(s, models.Track{
			Name:   "Missing Song",
			Album:  "Greatest Hits",
			Artist: []models.Artist{{Name: "MF DOOM"}},
		})
		if err == nil {
			t.Fatal("expected error for Missing Song on Greatest Hits")
		}
	})

	t.Run("Taylor's Version matches TV while plain request prefers original", func(t *testing.T) {
		recordingsPayload := `{
			"recordings":[
				{
					"id":"rec-ls-orig",
					"title":"Love Story",
					"score":100,
					"artist-credit":[{"name":"Taylor Swift","artist":{"id":"arid-ts","name":"Taylor Swift"}}],
					"releases":[{"id":"rel-fearless","title":"Fearless","status":"Official","release-group":{"id":"rg-fearless","title":"Fearless","primary-type":"Album"}}]
				},
				{
					"id":"rec-ls-tv",
					"title":"Love Story (Taylor’s version)",
					"score":100,
					"artist-credit":[{"name":"Taylor Swift","artist":{"id":"arid-ts","name":"Taylor Swift"}}],
					"releases":[{"id":"rel-fearless-tv","title":"Fearless (Taylor’s version)","status":"Official","release-group":{"id":"rg-fearless-tv","title":"Fearless (Taylor’s version)","primary-type":"Album"}}]
				}
			]
		}`
		s := newTestMBService(func(r *http.Request) (*http.Response, error) {
			return jsonResponse(http.StatusOK, recordingsPayload), nil
		})

		tv, err := HydrateTrack(s, models.Track{
			Name:   "Love Story (Taylor's Version)",
			Album:  "Fearless (Taylor's Version)",
			Artist: []models.Artist{{Name: "Taylor Swift"}},
		})
		if err != nil {
			t.Fatalf("HydrateTrack TV failed: %v", err)
		}
		if tv.RecordingMBID == nil || *tv.RecordingMBID != "rec-ls-tv" {
			t.Fatalf("got TV RecordingMBID=%v, want rec-ls-tv", tv.RecordingMBID)
		}
		if tv.ReleaseMBID == nil || *tv.ReleaseMBID != "rel-fearless-tv" {
			t.Fatalf("got TV ReleaseMBID=%v, want rel-fearless-tv", tv.ReleaseMBID)
		}

		orig, err := HydrateTrack(s, models.Track{
			Name:   "Love Story",
			Album:  "Fearless",
			Artist: []models.Artist{{Name: "Taylor Swift"}},
		})
		if err != nil {
			t.Fatalf("HydrateTrack orig failed: %v", err)
		}
		if orig.RecordingMBID == nil || *orig.RecordingMBID != "rec-ls-orig" {
			t.Fatalf("got orig RecordingMBID=%v, want rec-ls-orig", orig.RecordingMBID)
		}
	})

	t.Run("Tier 4.6 rejects 0-ISRC fan cover and Work-alias resolves translated JP title", func(t *testing.T) {
		s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "api.deezer.com" {
				return jsonResponse(http.StatusOK, `{"data":[]}`), nil
			}
			switch r.URL.Path {
			case "/ws/2/artist":
				return jsonResponse(http.StatusOK, `{"artists":[{"id":"arid-uematsu","name":"植松伸夫","score":100,"aliases":[{"name":"Nobuo Uematsu"}]}]}`), nil
			case "/ws/2/work":
				return jsonResponse(http.StatusOK, `{"works":[{"id":"work-owa","title":"片翼の天使","score":100}]}`), nil
			case "/ws/2/release":
				return jsonResponse(http.StatusOK, `{"releases":[]}`), nil
			default:
				q := r.URL.Query().Get("query")
				if strings.Contains(q, `recording:"片翼の天使"`) && strings.Contains(q, `artist:"Nobuo Uematsu"`) {
					t.Errorf("Work-alias fallback should query arid directly, not artist name: %s", q)
				}
				if strings.Contains(q, `recording:"片翼の天使"`) && strings.Contains(q, "arid:arid-uematsu") {
					return jsonResponse(http.StatusOK, `{
						"recordings":[{
							"id":"rec-katayoku-official",
							"title":"片翼の天使",
							"score":100,
							"length":442000,
							"artist-credit":[{"name":"植松伸夫","artist":{"id":"arid-uematsu","name":"植松伸夫"}}],
							"releases":[{"id":"rel-ff7-official","title":"FINAL FANTASY VII: Original Soundtrack","status":"Official","date":"1997-02-10","release-group":{"id":"rg-ff7","title":"FINAL FANTASY VII: Original Soundtrack","primary-type":"Album"}}]
						}]
					}`), nil
				}
				if strings.Contains(q, `recording:"One-Winged Angel"`) && strings.Contains(q, `release:"FINAL FANTASY VII Original Soundtrack"`) && !strings.Contains(q, "artist:") && !strings.Contains(q, "arid:") {
					return jsonResponse(http.StatusOK, `{
						"recordings":[{
							"id":"rec-final-fantim",
							"title":"One-Winged Angel",
							"score":100,
							"artist-credit":[{"name":"Final FanTim","artist":{"id":"arid-fantim","name":"Final FanTim"}}],
							"releases":[{"id":"rel-fantim","title":"FINAL FANTASY VII Original Soundtrack [Remastered Edition]","status":"Official","release-group":{"id":"rg-fantim","primary-type":"Album"}}]
						}]
					}`), nil
				}
				return jsonResponse(http.StatusOK, `{"recordings":[]}`), nil
			}
		})

		got, err := HydrateTrack(s, models.Track{
			Name:   "One-Winged Angel",
			Album:  "FINAL FANTASY VII Original Soundtrack",
			Artist: []models.Artist{{Name: "Nobuo Uematsu"}},
		})
		if err != nil {
			t.Fatalf("HydrateTrack failed: %v", err)
		}
		if got.RecordingMBID == nil || *got.RecordingMBID != "rec-katayoku-official" {
			t.Fatalf("got RecordingMBID=%v, want rec-katayoku-official", got.RecordingMBID)
		}
		if len(got.Artist) == 0 || got.Artist[0].Name != "植松伸夫" {
			t.Fatalf("got Artist=%+v, want 植松伸夫", got.Artist)
		}

		sFanCoverOnly := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "api.deezer.com" {
				return jsonResponse(http.StatusOK, `{"data":[]}`), nil
			}
			if r.URL.Path == "/ws/2/artist" {
				return jsonResponse(http.StatusOK, `{"artists":[{"id":"arid-uematsu","name":"植松伸夫","score":100}]}`), nil
			}
			if r.URL.Path == "/ws/2/work" {
				return jsonResponse(http.StatusOK, `{"works":[]}`), nil
			}
			if r.URL.Path == "/ws/2/release" {
				return jsonResponse(http.StatusOK, `{"releases":[]}`), nil
			}
			q := r.URL.Query().Get("query")
			if strings.Contains(q, `recording:"One-Winged Angel"`) && strings.Contains(q, `release:"FINAL FANTASY VII Original Soundtrack"`) && !strings.Contains(q, "artist:") && !strings.Contains(q, "arid:") {
				return jsonResponse(http.StatusOK, `{
					"recordings":[{
						"id":"rec-final-fantim",
						"title":"One-Winged Angel",
						"score":100,
						"artist-credit":[{"name":"Final FanTim","artist":{"id":"arid-fantim","name":"Final FanTim"}}],
						"releases":[{"id":"rel-fantim","title":"FINAL FANTASY VII Original Soundtrack [Remastered Edition]","status":"Official","release-group":{"id":"rg-fantim","primary-type":"Album"}}]
					}]
				}`), nil
			}
			return jsonResponse(http.StatusOK, `{"recordings":[]}`), nil
		})
		_, err = HydrateTrack(sFanCoverOnly, models.Track{
			Name:   "One-Winged Angel",
			Album:  "FINAL FANTASY VII Original Soundtrack",
			Artist: []models.Artist{{Name: "Nobuo Uematsu"}},
		})
		if err == nil {
			t.Fatal("expected error when only 0-ISRC fan cover exists in Tier 4.6")
		}
	})

	t.Run("HydrateTrack respects hydrateTimeout on slow transport", func(t *testing.T) {
		s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
			select {
			case <-r.Context().Done():
				return nil, r.Context().Err()
			case <-time.After(500 * time.Millisecond):
				return jsonResponse(http.StatusOK, `{"recordings":[]}`), nil
			}
		})
		s.hydrateTimeout = 50 * time.Millisecond

		start := time.Now()
		_, err := HydrateTrack(s, models.Track{
			Name:   "Slow Unindexed Track",
			Artist: []models.Artist{{Name: "Slow Artist"}},
		})
		elapsed := time.Since(start)
		if err == nil {
			t.Fatal("expected timeout error")
		}
		if elapsed > 400*time.Millisecond {
			t.Fatalf("HydrateTrack took %v, expected prompt cancellation near 50ms", elapsed)
		}
	})

	t.Run("resolves YTM romanized dual title with reversed 2-word East Asian artist order", func(t *testing.T) {
		s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "api.deezer.com" {
				return jsonResponse(http.StatusOK, `{"data":[]}`), nil
			}
			switch r.URL.Path {
			case "/ws/2/artist":
				q := r.URL.Query().Get("query")
				if strings.Contains(q, `artist:"Fei Yu-Ching"`) {
					return jsonResponse(http.StatusOK, `{"artists":[{"id":"arid-fei","name":"費玉清","score":100,"aliases":[{"name":"Fei Yu-ching"}]}]}`), nil
				}
				return jsonResponse(http.StatusOK, `{"artists":[]}`), nil
			case "/ws/2/release":
				return jsonResponse(http.StatusOK, `{"releases":[]}`), nil
			default:
				q := r.URL.Query().Get("query")
				if strings.Contains(q, `recording:"一翦梅"`) && strings.Contains(q, "arid:arid-fei") {
					return jsonResponse(http.StatusOK, `{
						"recordings":[{
							"id":"rec-yijianmei",
							"title":"一翦梅",
							"score":100,
							"length":224000,
							"isrcs":["TWA471006010"],
							"artist-credit":[{"name":"費玉清","artist":{"id":"arid-fei","name":"費玉清"}}],
							"releases":[{"id":"rel-yjm","title":"精選輯","status":"Official","release-group":{"id":"rg-yjm","title":"精選輯","primary-type":"Album"}}]
						}]
					}`), nil
				}
				return jsonResponse(http.StatusOK, `{"recordings":[]}`), nil
			}
		})

		got, err := HydrateTrack(s, models.Track{
			Name:           "一翦梅 - Yi Jian Mei (xue hua piao piao bei feng xiao xiao)",
			ServiceBaseUrl: "last.fm",
			Artist:         []models.Artist{{Name: "Yu-Ching Fei"}},
		})
		if err != nil {
			t.Fatalf("HydrateTrack failed: %v", err)
		}
		if got.RecordingMBID == nil || *got.RecordingMBID != "rec-yijianmei" {
			t.Fatalf("got RecordingMBID=%v, want rec-yijianmei", got.RecordingMBID)
		}
		if got.Name != "一翦梅 - Yi Jian Mei (xue hua piao piao bei feng xiao xiao)" {
			t.Fatalf("expected non-YT display Name preserved, got %q", got.Name)
		}
		if len(got.Artist) == 0 || got.Artist[0].Name != "費玉清" {
			t.Fatalf("got Artist=%+v, want 費玉清", got.Artist)
		}
	})
}

func TestHydrateTrackPseudoReleaseFallback(t *testing.T) {
	deezerCalled := false
	s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.deezer.com" {
			deezerCalled = true
			return jsonResponse(http.StatusInternalServerError, ""), nil
		}
		switch r.URL.Path {
		case "/ws/2/artist":
			return jsonResponse(http.StatusOK, `{"artists":[{"id":"arid-artist","name":"日本語アーティスト","score":100,"aliases":[{"name":"Japanese Artist"}]}]}`), nil
		case "/ws/2/work":
			return jsonResponse(http.StatusOK, `{"works":[]}`), nil
		case "/ws/2/release":
			q := r.URL.Query().Get("query")
			if strings.Contains(q, `status:"Pseudo-Release"`) {
				return jsonResponse(http.StatusOK, `{"releases":[{"id":"rel-pseudo","title":"THE ALBUM","status":"Pseudo-Release","date":"2020-01-01","release-group":{"id":"rg-album","title":"THE ALBUM","primary-type":"Album"}}]}`), nil
			}
			return jsonResponse(http.StatusOK, `{"releases":[]}`), nil
		case "/ws/2/release/rel-pseudo":
			return jsonResponse(http.StatusOK, `{
				"id":"rel-pseudo",
				"title":"THE ALBUM",
				"status":"Pseudo-Release",
				"media":[{
					"tracks":[{
						"title":"Translated English Title",
						"length":240000,
						"artist-credit":[{"name":"Japanese Artist","artist":{"id":"arid-artist","name":"日本語アーティスト"}}],
						"recording":{"id":"rec-canonical","title":"原題","length":240000}
					}]
				}]
			}`), nil
		case "/ws/2/recording":
			q := r.URL.Query().Get("query")
			if strings.Contains(q, "rid:rec-canonical") {
				return jsonResponse(http.StatusOK, `{
					"recordings":[{
						"id":"rec-canonical",
						"title":"原題",
						"length":240000,
						"isrcs":["JPXX00000001"],
						"artist-credit":[{"name":"日本語アーティスト","artist":{"id":"arid-artist","name":"日本語アーティスト"}}],
						"releases":[{"id":"rel-official","title":"THE ALBUM","status":"Official","date":"2020-01-01","release-group":{"id":"rg-album","title":"THE ALBUM","primary-type":"Album"}}]
					}]
				}`), nil
			}
			return jsonResponse(http.StatusOK, `{"recordings":[]}`), nil
		default:
			return jsonResponse(http.StatusOK, `{"recordings":[]}`), nil
		}
	})

	got, err := HydrateTrack(s, models.Track{
		Name:   "Translated English Title",
		Album:  "THE ALBUM",
		Artist: []models.Artist{{Name: "Japanese Artist"}},
	})
	if err != nil {
		t.Fatalf("HydrateTrack failed: %v", err)
	}
	if deezerCalled {
		t.Fatal("Deezer should not be called when Pseudo-Release fallback matches")
	}
	if got.RecordingMBID == nil || *got.RecordingMBID != "rec-canonical" {
		t.Fatalf("got RecordingMBID=%v, want rec-canonical", got.RecordingMBID)
	}
	if got.ReleaseMBID == nil || *got.ReleaseMBID != "rel-official" {
		t.Fatalf("got ReleaseMBID=%v, want rel-official (must hydrate Official release, not Pseudo-Release)", got.ReleaseMBID)
	}
	if got.ISRC != "JPXX00000001" {
		t.Fatalf("got ISRC=%q, want JPXX00000001", got.ISRC)
	}
}

func TestSearchArtistMBIDsRawFirstAndCleanFallback(t *testing.T) {
	s := newTestMBService(func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query().Get("query")
		switch {
		case strings.Contains(q, `artist:"Tyler, The Creator"`):
			return jsonResponse(http.StatusOK, `{"artists":[{"id":"arid-tyler","name":"Tyler, The Creator","score":100}]}`), nil
		case strings.Contains(q, `artist:"Simon & Garfunkel"`):
			return jsonResponse(http.StatusOK, `{"artists":[{"id":"arid-sg","name":"Simon & Garfunkel","score":100}]}`), nil
		case strings.Contains(q, `artist:"YOASOBI"`):
			return jsonResponse(http.StatusOK, `{"artists":[{"id":"arid-yoasobi","name":"YOASOBI","score":100}]}`), nil
		case strings.Contains(q, `artist:"Monster Siren Records & Guest"`):
			return jsonResponse(http.StatusOK, `{"artists":[]}`), nil
		case strings.Contains(q, `artist:"Monster Siren Records"`):
			return jsonResponse(http.StatusOK, `{"artists":[{"id":"arid-msr","name":"Monster Siren Records","score":100}]}`), nil
		case strings.Contains(q, `artist:"Person Unindexed"`):
			return jsonResponse(http.StatusOK, `{"artists":[{"id":"arid-spurious","name":"Person Unindexed","score":100}]}`), nil
		default:
			return jsonResponse(http.StatusOK, `{"artists":[]}`), nil
		}
	})

	cases := []struct {
		input  string
		wantID string
	}{
		{input: "Tyler, The Creator", wantID: "arid-tyler"},
		{input: "Simon & Garfunkel", wantID: "arid-sg"},
		{input: "YOASOBI - Topic", wantID: "arid-yoasobi"},
		{input: "Monster Siren Records & Guest", wantID: "arid-msr"},
	}

	for _, tc := range cases {
		ids, err := s.SearchArtistMBIDs(t.Context(), tc.input)
		if err != nil {
			t.Fatalf("SearchArtistMBIDs(%q) failed: %v", tc.input, err)
		}
		if len(ids) == 0 || ids[0] != tc.wantID {
			t.Fatalf("SearchArtistMBIDs(%q) = %v, want %s", tc.input, ids, tc.wantID)
		}
	}

	// Non-hyphenated 2-word Western artist names should not resolve to a different Latin artist when reversed.
	spuriousIDs, err := s.SearchArtistMBIDs(t.Context(), "Unindexed Person")
	if err != nil {
		t.Fatalf("SearchArtistMBIDs spurious failed: %v", err)
	}
	if len(spuriousIDs) != 0 {
		t.Fatalf("expected Western 2-word reversal not to match Person Unindexed, got %v", spuriousIDs)
	}
}

func TestHydrateTrackReversedDualTitleFallback(t *testing.T) {
	s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.deezer.com" {
			t.Fatal("Deezer should not be called when reversed dual-title native fallback matches")
		}
		if r.URL.Path == "/ws/2/artist" {
			return jsonResponse(http.StatusOK, `{"artists":[{"id":"arid-yoasobi","name":"YOASOBI","score":100}]}`), nil
		}
		q := r.URL.Query().Get("query")
		if strings.Contains(q, `recording:"夜に駆ける"`) {
			return jsonResponse(http.StatusOK, `{
				"recordings":[{
					"id":"rec-yoru",
					"title":"夜に駆ける",
					"score":100,
					"length":261000,
					"isrcs":["JPU901902267"],
					"artist-credit":[{"name":"YOASOBI","artist":{"id":"arid-yoasobi","name":"YOASOBI"}}],
					"releases":[{"id":"rel-thebook","title":"THE BOOK","status":"Official","release-group":{"id":"rg-thebook","title":"THE BOOK","primary-type":"Album"}}]
				}]
			}`), nil
		}
		return jsonResponse(http.StatusOK, `{"recordings":[]}`), nil
	})

	inputTitle := "Racing into the Night (夜に駆ける)"
	got, err := HydrateTrack(s, models.Track{
		Name:   inputTitle,
		Album:  "THE BOOK",
		Artist: []models.Artist{{Name: "YOASOBI - Topic"}},
	})
	if err != nil {
		t.Fatalf("HydrateTrack failed: %v", err)
	}
	if got.RecordingMBID == nil || *got.RecordingMBID != "rec-yoru" {
		t.Fatalf("got RecordingMBID=%v, want rec-yoru", got.RecordingMBID)
	}
	if got.Name != inputTitle {
		t.Fatalf("expected display Name %q preserved, got %q", inputTitle, got.Name)
	}
}

func TestHydrateAndCatalogHardeningRegressions(t *testing.T) {
	t.Run("SearchArtistMBIDs propagates fallback error without 1h negative cache poisoning", func(t *testing.T) {
		fallbackCalls := 0
		s := newTestMBService(func(r *http.Request) (*http.Response, error) {
			q := r.URL.Query().Get("query")
			if strings.Contains(q, `artist:"Monster Siren Records & Guest"`) {
				return jsonResponse(http.StatusOK, `{"artists":[]}`), nil
			}
			fallbackCalls++
			if fallbackCalls <= maxRetryAttempts {
				return jsonResponse(http.StatusServiceUnavailable, "busy"), nil
			}
			return jsonResponse(http.StatusOK, `{"artists":[{"id":"arid-msr","name":"Monster Siren Records","score":100}]}`), nil
		})

		if _, err := s.SearchArtistMBIDs(context.Background(), "Monster Siren Records & Guest"); err == nil {
			t.Fatal("expected error from cleaned fallback 503")
		}
		ids, err := s.SearchArtistMBIDs(context.Background(), "Monster Siren Records & Guest")
		if err != nil {
			t.Fatalf("retry after 503 failed: %v", err)
		}
		if len(ids) != 1 || ids[0] != "arid-msr" {
			t.Fatalf("got %v, want [arid-msr]", ids)
		}
	})

	t.Run("GetReleaseRecordingsByArtistAndAlbum skips fuzzy mismatch and does not cache browse 503", func(t *testing.T) {
		browseCalls := 0
		s := newTestMBService(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/ws/2/release" {
				if r.URL.Query().Get("artist") != "" {
					browseCalls++
					if browseCalls <= maxRetryAttempts {
						return jsonResponse(http.StatusServiceUnavailable, "busy"), nil
					}
					return jsonResponse(http.StatusOK, `{"releases":[{"id":"rel-good","title":"Группа крови","status":"Official","release-group":{"primary-type":"Album"}}]}`), nil
				}
				// Fuzzy search returns only an unrelated release.
				return jsonResponse(http.StatusOK, `{"releases":[{"id":"rel-wrong","title":"Unrelated Compilation","status":"Official"}]}`), nil
			}
			if r.URL.Path == "/ws/2/release/rel-good" {
				return jsonResponse(http.StatusOK, `{"id":"rel-good","title":"Группа крови","status":"Official","media":[{"tracks":[{"title":"Группа крови","recording":{"id":"rec-good","title":"Группа крови"}}]}]}`), nil
			}
			return jsonResponse(http.StatusNotFound, ""), nil
		})

		if _, err := s.GetReleaseRecordingsByArtistAndAlbum(context.Background(), "arid-kino", "Gruppa Krovi"); err == nil {
			t.Fatal("expected browse 503 error instead of caching wrong release or nil")
		}
		recs, err := s.GetReleaseRecordingsByArtistAndAlbum(context.Background(), "arid-kino", "Gruppa Krovi")
		if err != nil {
			t.Fatalf("retry failed: %v", err)
		}
		if len(recs) != 1 || recs[0].ID != "rec-good" {
			t.Fatalf("got recs=%+v, want rec-good", recs)
		}
	})

	t.Run("LookupRecordingByID caches negative misses", func(t *testing.T) {
		calls := 0
		s := newTestMBService(func(r *http.Request) (*http.Response, error) {
			calls++
			return jsonResponse(http.StatusOK, `{"recordings":[]}`), nil
		})
		for range 2 {
			rec, err := s.LookupRecordingByID(context.Background(), "rec-missing")
			if err != nil || rec != nil {
				t.Fatalf("got (%+v, %v), want (nil, nil)", rec, err)
			}
		}
		if calls != 1 {
			t.Fatalf("calls = %d, want 1 cached negative lookup", calls)
		}
	})

	t.Run("acceptCandidate refuses unhydrated candidate when LookupRecordingByID fails", func(t *testing.T) {
		s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "api.deezer.com" {
				return jsonResponse(http.StatusOK, `{"data":[]}`), nil
			}
			switch r.URL.Path {
			case "/ws/2/artist":
				return jsonResponse(http.StatusOK, `{"artists":[{"id":"arid-p","name":"Artist P","score":100}]}`), nil
			case "/ws/2/release":
				return jsonResponse(http.StatusOK, `{"releases":[]}`), nil
			case "/ws/2/recording":
				if r.URL.Query().Get("artist") == "arid-p" {
					return jsonResponse(http.StatusOK, `{"recordings":[{"id":"rec-t45-only","title":"アイウエオ","length":200000}]}`), nil
				}
				if strings.Contains(r.URL.Query().Get("query"), "rid:rec-t45-only") {
					return jsonResponse(http.StatusServiceUnavailable, "busy"), nil
				}
				return jsonResponse(http.StatusOK, `{"recordings":[]}`), nil
			default:
				return jsonResponse(http.StatusOK, `{"recordings":[]}`), nil
			}
		})

		_, err := HydrateTrack(s, models.Track{
			Name:   "Aiueo",
			Artist: []models.Artist{{Name: "Artist P"}},
		})
		if err == nil {
			t.Fatal("expected error when rid lookup fails on Tier 4.5 unhydrated candidate")
		}
	})

	t.Run("HydrateTrackContext honors caller ctx, handles nil service, and preserves Artist when MB ArtistCredit empty", func(t *testing.T) {
		if _, err := HydrateTrackContext(context.Background(), nil, models.Track{Name: "Song"}); err == nil {
			t.Fatal("expected error for nil MusicBrainz service")
		}

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		s := newTestMBService(func(r *http.Request) (*http.Response, error) {
			t.Fatal("should not execute HTTP call on already-canceled ctx")
			return nil, nil
		})
		if _, err := HydrateTrackContext(ctx, s, models.Track{Name: "Song", Artist: []models.Artist{{Name: "Artist"}}}); err == nil {
			t.Fatal("expected context canceled error")
		}

		sEmptyCredit := newTestMBService(func(r *http.Request) (*http.Response, error) {
			return jsonResponse(http.StatusOK, `{"recordings":[{"id":"rec-no-ac","title":"Song","score":100}]}`), nil
		})
		got, err := HydrateTrackContext(context.Background(), sEmptyCredit, models.Track{
			Name:   "Song",
			Artist: []models.Artist{{Name: "Original Artist"}},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got.Artist) != 1 || got.Artist[0].Name != "Original Artist" {
			t.Fatalf("got Artist=%+v, want preserved Original Artist", got.Artist)
		}
	})

	t.Run("exploratory MB budget stops infinite cascades without starving Tier 5 Deezer", func(t *testing.T) {
		mbExploratoryCalls := 0
		s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "api.deezer.com" {
				if r.URL.Path == "/search" {
					return jsonResponse(http.StatusOK, `{"data":[{"id":88,"title":"Hard Track","duration":210,"artist":{"name":"Busy Artist"}}]}`), nil
				}
				return jsonResponse(http.StatusOK, `{"id":88,"isrc":"USXX99999988"}`), nil
			}
			q := r.URL.Query().Get("query")
			if strings.Contains(q, `isrc:"USXX99999988"`) {
				return jsonResponse(http.StatusOK, `{
					"recordings":[{
						"id":"rec-via-deezer",
						"title":"Hard Track",
						"score":100,
						"length":210000,
						"isrcs":["USXX99999988"],
						"artist-credit":[{"name":"Busy Artist","artist":{"id":"arid-busy","name":"Busy Artist"}}],
						"releases":[{"id":"rel-busy","title":"Busy Album","status":"Official","release-group":{"primary-type":"Album"}}]
					}]
				}`), nil
			}
			mbExploratoryCalls++
			if r.URL.Path == "/ws/2/artist" {
				return jsonResponse(http.StatusOK, `{
					"artists":[
						{"id":"arid-1","name":"Busy Artist","score":100},
						{"id":"arid-2","name":"Busy Artist","score":95},
						{"id":"arid-3","name":"Busy Artist","score":92}
					]
				}`), nil
			}
			if r.URL.Path == "/ws/2/work" {
				return jsonResponse(http.StatusOK, `{"works":[{"id":"w1","title":"別曲1","score":100},{"id":"w2","title":"別曲2","score":100}]}`), nil
			}
			return jsonResponse(http.StatusOK, `{"recordings":[],"releases":[]}`), nil
		})

		got, err := HydrateTrack(s, models.Track{
			Name:   "Hard Track",
			Album:  "Busy Album",
			Artist: []models.Artist{{Name: "Busy Artist"}},
		})
		if err != nil {
			t.Fatalf("HydrateTrack failed: %v", err)
		}
		if mbExploratoryCalls > maxExploratoryMBRequests {
			t.Fatalf("exploratory MB calls = %d, exceeded cap %d", mbExploratoryCalls, maxExploratoryMBRequests)
		}
		if got.RecordingMBID == nil || *got.RecordingMBID != "rec-via-deezer" {
			t.Fatalf("got RecordingMBID=%v, want rec-via-deezer", got.RecordingMBID)
		}
	})
}
