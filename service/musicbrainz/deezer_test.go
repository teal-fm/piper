package musicbrainz

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/teal-fm/piper/models"
	"golang.org/x/time/rate"
)

func newTestMBAndDeezerService(rt recordingTransport) *Service {
	s := newTestMBService(rt)
	s.deezerLimiter = rate.NewLimiter(rate.Inf, 1)
	return s
}

func TestHydrateTrackDeezerLastResort(t *testing.T) {
	deezerSearches := 0
	deezerTracks := 0
	s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Host {
		case "api.deezer.com":
			if r.URL.Path == "/search" {
				deezerSearches++
				return jsonResponse(http.StatusOK, `{
					"data":[{
						"id":998877,
						"title":"Kimiwa Tennenshoku",
						"duration":300,
						"artist":{"name":"Eiichi Ohtaki"}
					}]
				}`), nil
			}
			if r.URL.Path == "/track/998877" {
				deezerTracks++
				return jsonResponse(http.StatusOK, `{"id":998877,"isrc":"JPU902002911"}`), nil
			}
		case "musicbrainz.org":
			if r.URL.Path == "/ws/2/artist" {
				return jsonResponse(http.StatusOK, `{"artists":[{"id":"arid-ohtaki","name":"大滝詠一","score":100,"aliases":[{"name":"Eiichi Ohtaki"}]}]}`), nil
			}
			q := r.URL.Query().Get("query")
			if strings.Contains(q, `isrc:"JPU902002911"`) {
				return jsonResponse(http.StatusOK, `{
					"recordings":[{
						"id":"c01d4352-6980-42ac-b635-9a413de4e47c",
						"title":"君は天然色 (2021 Ver.)",
						"score":100,
						"length":301000,
						"isrcs":["JPU902002911"],
						"artist-credit":[{"name":"大滝詠一","artist":{"id":"arid-ohtaki","name":"大滝詠一"}}],
						"releases":[{"id":"rel-alv","title":"A LONG VACATION","status":"Official","release-group":{"id":"rg-alv","title":"A LONG VACATION","primary-type":"Album"}}]
					}]
				}`), nil
			}
			return jsonResponse(http.StatusOK, `{"recordings":[]}`), nil
		}
		return jsonResponse(http.StatusNotFound, ""), nil
	})

	got, err := HydrateTrack(s, models.Track{
		Name:   "Kimiwa Tennenshoku",
		Album:  "a long vacation",
		Artist: []models.Artist{{Name: "Eiichi Ohtaki"}},
	})
	if err != nil {
		t.Fatalf("HydrateTrack failed: %v", err)
	}
	if got.RecordingMBID == nil || *got.RecordingMBID != "c01d4352-6980-42ac-b635-9a413de4e47c" {
		t.Fatalf("got RecordingMBID=%v, want c01d4352-6980-42ac-b635-9a413de4e47c", got.RecordingMBID)
	}
	if got.ISRC != "JPU902002911" {
		t.Fatalf("got ISRC=%q, want JPU902002911", got.ISRC)
	}
	if deezerSearches != 1 || deezerTracks != 1 {
		t.Fatalf("deezer calls search=%d track=%d, want 1, 1", deezerSearches, deezerTracks)
	}

	// Second call with same artist+track should hit cached Deezer ISRC.
	_, err = HydrateTrack(s, models.Track{
		Name:   "Kimiwa Tennenshoku",
		Album:  "Different Album",
		Artist: []models.Artist{{Name: "Eiichi Ohtaki"}},
	})
	if err != nil {
		t.Fatalf("second HydrateTrack failed: %v", err)
	}
	if deezerSearches != 1 || deezerTracks != 1 {
		t.Fatalf("expected cached Deezer lookup, got search=%d track=%d", deezerSearches, deezerTracks)
	}
}

func TestHydrateTrackSkipsDeezerWhenMBMatches(t *testing.T) {
	deezerCalled := false
	s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.deezer.com" {
			deezerCalled = true
		}
		return jsonResponse(http.StatusOK, `{
			"recordings":[{
				"id":"rec-1",
				"title":"Hardline",
				"score":100,
				"artist-credit":[{"name":"Julien Baker","artist":{"id":"art-1","name":"Julien Baker"}}]
			}]
		}`), nil
	})

	_, err := HydrateTrack(s, models.Track{
		Name:   "Hardline",
		Artist: []models.Artist{{Name: "Julien Baker"}},
	})
	if err != nil {
		t.Fatalf("HydrateTrack failed: %v", err)
	}
	if deezerCalled {
		t.Fatal("Deezer should not be called when MusicBrainz matches in an earlier tier")
	}
}

func TestLookupDeezerISRCVerificationAndErrors(t *testing.T) {
	t.Run("rejects mismatched title, artist, and duration", func(t *testing.T) {
		s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
			return jsonResponse(http.StatusOK, `{
				"data":[
					{"id":1,"title":"Wrong Song","duration":200,"artist":{"name":"Eiichi Ohtaki"}},
					{"id":2,"title":"Kimiwa Tennenshoku","duration":200,"artist":{"name":"Cover Artist"}},
					{"id":3,"title":"Kimiwa Tennenshoku","duration":400,"artist":{"name":"Eiichi Ohtaki"}}
				]
			}`), nil
		})

		isrc, err := s.LookupDeezerISRC(context.Background(), "Kimiwa Tennenshoku", "Eiichi Ohtaki", 200000)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if isrc != "" {
			t.Fatalf("expected empty ISRC for rejected candidates, got %q", isrc)
		}
	})

	t.Run("handles Deezer HTTP 500 gracefully in HydrateTrack", func(t *testing.T) {
		s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "api.deezer.com" {
				return jsonResponse(http.StatusInternalServerError, "boom"), nil
			}
			if r.URL.Path == "/ws/2/artist" {
				return jsonResponse(http.StatusOK, `{"artists":[]}`), nil
			}
			return jsonResponse(http.StatusOK, `{"recordings":[]}`), nil
		})

		_, err := HydrateTrack(s, models.Track{
			Name:   "Missing Song",
			Artist: []models.Artist{{Name: "Missing Artist"}},
		})
		if err == nil || err.Error() != "no results found" {
			t.Fatalf("got err=%v, want 'no results found'", err)
		}
	})

	t.Run("matches dual-script Latin plus Hangul title before later compilation duplicate", func(t *testing.T) {
		s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/search" {
				return jsonResponse(http.StatusOK, `{
					"data":[
						{"id":60726278,"title":"Gangnam Style (강남스타일)","duration":219,"artist":{"name":"Psy"}},
						{"id":2153937227,"title":"Gangnam Style (Sped Up)","duration":199,"artist":{"name":"Psy"}},
						{"id":394338432,"title":"Gangnam style","duration":219,"artist":{"name":"Psy"}}
					]
				}`), nil
			}
			if r.URL.Path == "/track/60726278" {
				return jsonResponse(http.StatusOK, `{"id":60726278,"isrc":"USUM71210283"}`), nil
			}
			return jsonResponse(http.StatusOK, `{"id":394338432,"isrc":"FR0Z50017628"}`), nil
		})

		isrc, err := s.LookupDeezerISRC(context.Background(), "Gangnam Style", "PSY", 0)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if isrc != "USUM71210283" {
			t.Fatalf("got ISRC=%q, want USUM71210283", isrc)
		}
	})

	t.Run("rejects same-script modifier like Sped Up and matches Hangul plus Latin dual title", func(t *testing.T) {
		s := newTestMBAndDeezerService(nil)
		if s.matchesDeezerCandidate(deezerSearchTrack{
			ID:       2153937227,
			Title:    "Gangnam Style (Sped Up)",
			Duration: 199,
			Artist: struct {
				Name string `json:"name"`
			}{Name: "Psy"},
		}, "Gangnam Style", "PSY", "PSY", 0, nil, false) {
			t.Fatal("expected 'Gangnam Style (Sped Up)' not to match 'Gangnam Style'")
		}

		if !s.matchesDeezerCandidate(deezerSearchTrack{
			ID:       100,
			Title:    "봄날",
			Duration: 274,
			Artist: struct {
				Name string `json:"name"`
			}{Name: "BTS"},
		}, "봄날 (Spring Day)", "BTS", "BTS", 0, nil, false) {
			t.Fatal("expected '봄날' to match '봄날 (Spring Day)'")
		}
	})

	t.Run("rejects unrequested variant like Remix unless input requests it", func(t *testing.T) {
		s := newTestMBAndDeezerService(nil)
		cand := deezerSearchTrack{
			ID:       200,
			Title:    "World is Mine (CPK! Remix)",
			Duration: 226,
			Artist: struct {
				Name string `json:"name"`
			}{Name: "ryo (supercell)"},
		}
		if s.matchesDeezerCandidate(cand, "World Is Mine", "ryo (supercell)", "ryo (supercell)", 0, nil, false) {
			t.Fatal("expected remix candidate not to match studio track request")
		}
		if !s.matchesDeezerCandidate(cand, "World Is Mine (Remix)", "ryo (supercell)", "ryo (supercell)", 0, nil, false) {
			t.Fatal("expected remix candidate to match explicit remix request")
		}
	})
}

func TestDeezerMultiArtistQuotaDurationAndVariants(t *testing.T) {
	t.Run("rejects short substring artist collision", func(t *testing.T) {
		s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
			return jsonResponse(http.StatusOK, `{
				"data":[
					{"id":1,"title":"Sanji Juunihun","duration":200,"artist":{"name":"In"}},
					{"id":2,"title":"Sanji Juunihun","duration":200,"artist":{"name":"Su"}}
				]
			}`), nil
		})

		isrc, err := s.LookupDeezerISRC(context.Background(), "Sanji Juunihun", "TAKU INOUE, HOSHIMACHI SUISEI", 0)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if isrc != "" {
			t.Fatalf("expected empty ISRC for substring artist collision, got %q", isrc)
		}
	})

	t.Run("accepts exact comma-separated artist token", func(t *testing.T) {
		s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/search" {
				return jsonResponse(http.StatusOK, `{
					"data":[{"id":42,"title":"Sanji Juunihun","duration":200,"artist":{"name":"TAKU INOUE"}}]
				}`), nil
			}
			return jsonResponse(http.StatusOK, `{"id":42,"isrc":"JPTF02116301"}`), nil
		})

		isrc, err := s.LookupDeezerISRC(context.Background(), "Sanji Juunihun", "TAKU INOUE, HOSHIMACHI SUISEI", 0)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if isrc != "JPTF02116301" {
			t.Fatalf("got ISRC=%q, want JPTF02116301", isrc)
		}
	})

	t.Run("does not cache HTTP 200 Deezer quota errors as empty miss", func(t *testing.T) {
		calls := 0
		s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return jsonResponse(http.StatusOK, `{"error":{"type":"QuotaException","message":"Quota limit exceeded","code":4}}`), nil
			}
			if r.URL.Path == "/search" {
				return jsonResponse(http.StatusOK, `{"data":[{"id":55,"title":"Track","duration":180,"artist":{"name":"Artist"}}]}`), nil
			}
			return jsonResponse(http.StatusOK, `{"id":55,"isrc":"USXX00000055"}`), nil
		})

		if _, err := s.LookupDeezerISRC(context.Background(), "Track", "Artist", 180000); err == nil {
			t.Fatal("expected error for Deezer QuotaException payload")
		}
		isrc, err := s.LookupDeezerISRC(context.Background(), "Track", "Artist", 180000)
		if err != nil {
			t.Fatalf("retry after quota error failed: %v", err)
		}
		if isrc != "USXX00000055" {
			t.Fatalf("got ISRC=%q, want USXX00000055", isrc)
		}
	})

	t.Run("duration cache key isolates short snippet misses from full-length lookups", func(t *testing.T) {
		s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/search" {
				return jsonResponse(http.StatusOK, `{"data":[{"id":70,"title":"Track","duration":240,"artist":{"name":"Artist"}}]}`), nil
			}
			return jsonResponse(http.StatusOK, `{"id":70,"isrc":"USXX00000070"}`), nil
		})

		snippetISRC, err := s.LookupDeezerISRC(context.Background(), "Track", "Artist", 30000)
		if err != nil || snippetISRC != "" {
			t.Fatalf("snippet got (%q, %v), want ('', nil)", snippetISRC, err)
		}
		fullISRC, err := s.LookupDeezerISRC(context.Background(), "Track", "Artist", 240000)
		if err != nil || fullISRC != "USXX00000070" {
			t.Fatalf("full track got (%q, %v), want ('USXX00000070', nil)", fullISRC, err)
		}
	})

	t.Run("requested variant rejects plain studio candidate and matches reversed dual title", func(t *testing.T) {
		s := newTestMBAndDeezerService(nil)
		studio := deezerSearchTrack{
			ID:       1,
			Title:    "Sultans of Swing",
			Duration: 348,
			Artist: struct {
				Name string `json:"name"`
			}{Name: "Dire Straits"},
		}
		if s.matchesDeezerCandidate(studio, "Sultans of Swing (Live)", "Dire Straits", "Dire Straits", 0, nil, false) {
			t.Fatal("expected plain studio recording not to match explicit Live request")
		}

		native := deezerSearchTrack{
			ID:       2,
			Title:    "봄날",
			Duration: 274,
			Artist: struct {
				Name string `json:"name"`
			}{Name: "BTS"},
		}
		if !s.matchesDeezerCandidate(native, "Spring Day (봄날)", "BTS", "BTS", 0, nil, false) {
			t.Fatal("expected native Deezer title 봄날 to match reversed dual title Spring Day (봄날)")
		}
	})

	t.Run("artist-filtered album match accepts collaborative alias while un-scoped/generic still reject", func(t *testing.T) {
		s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/search" {
				if strings.Contains(r.URL.Query().Get("q"), `artist:"Skrillex"`) {
					return jsonResponse(http.StatusOK, `{
						"data":[{
							"id":95963378,
							"title":"Where Are Ü Now (with Justin Bieber)",
							"duration":250,
							"artist":{"name":"Jack Ü"},
							"album":{"title":"Skrillex and Diplo present Jack Ü"}
						}]
					}`), nil
				}
				return jsonResponse(http.StatusOK, `{
					"data":[{
						"id":99999,
						"title":"Where Are Ü Now",
						"duration":250,
						"artist":{"name":"Cover Band"},
						"album":{"title":"Exact Cover Album"}
					}]
				}`), nil
			}
			return jsonResponse(http.StatusOK, `{"id":95963378,"isrc":"USAT21500555"}`), nil
		})

		// Without album context, artist mismatch is still rejected.
		if isrc, err := s.lookupDeezerISRC(context.Background(), "Where Are Ü Now", "Skrillex, Diplo", "", 0); err != nil || isrc != "" {
			t.Fatalf("without album got (%q, %v), want ('', nil)", isrc, err)
		}
		// Generic album name must not bypass artist verification.
		if isrc, err := s.lookupDeezerISRC(context.Background(), "Where Are Ü Now", "Skrillex, Diplo", "Greatest Hits", 0); err != nil || isrc != "" {
			t.Fatalf("generic album got (%q, %v), want ('', nil)", isrc, err)
		}
		// Non-generic album match on artist-filtered query succeeds despite empty prior cache miss.
		if isrc, err := s.lookupDeezerISRC(context.Background(), "Where Are Ü Now", "Skrillex, Diplo", "Skrillex and Diplo Present Jack Ü", 0); err != nil || isrc != "USAT21500555" {
			t.Fatalf("expected USAT21500555 with matching non-generic album, got (%q, %v)", isrc, err)
		}
		// Unfiltered fallback query (artistFiltered=false) must NOT accept mismatched artist even on exact album match.
		cover := deezerSearchTrack{
			ID:       99999,
			Title:    "Where Are Ü Now",
			Duration: 250,
			Artist: struct {
				Name string `json:"name"`
			}{Name: "Cover Band"},
			Album: struct {
				Title string `json:"title"`
			}{Title: "Exact Cover Album"},
		}
		matcher := newAlbumMatcher("Exact Cover Album", &s.cleaner)
		if s.matchesDeezerCandidate(cover, "Where Are Ü Now", "Skrillex, Diplo", "Skrillex", 0, matcher, false) {
			t.Fatal("expected artistFiltered=false not to bypass artist check via album match")
		}
	})

	t.Run("resolves bilingual YTM artist on Deezer after non-matching CJK artist query", func(t *testing.T) {
		s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/search" {
				q := r.URL.Query().Get("q")
				switch {
				case strings.Contains(q, `artist:"宇宙人 Cosmos People"`):
					return jsonResponse(http.StatusOK, `{"data":[]}`), nil
				case strings.Contains(q, `artist:"宇宙人"`):
					return jsonResponse(http.StatusOK, `{
						"data":[{"id":1,"title":"Other Song","duration":200,"artist":{"name":"宇宙人 (JP)"}}]
					}`), nil
				case strings.Contains(q, `artist:"Cosmos People"`):
					return jsonResponse(http.StatusOK, `{
						"data":[{"id":777,"title":"Dear You","duration":235,"artist":{"name":"Cosmos People"}}]
					}`), nil
				}
				return jsonResponse(http.StatusOK, `{"data":[]}`), nil
			}
			return jsonResponse(http.StatusOK, `{"id":777,"isrc":"TWA531900777"}`), nil
		})

		isrc, err := s.lookupDeezerISRC(context.Background(), "Dear You", "宇宙人 Cosmos People", "", 0)
		if err != nil || isrc != "TWA531900777" {
			t.Fatalf("got (%q, %v), want ('TWA531900777', nil)", isrc, err)
		}

		// Cleaned artist with collaboration suffix should still split primary bilingual artist.
		isrcCleaned, err := s.lookupDeezerISRC(context.Background(), "Dear You", "宇宙人 Cosmos People, Guest", "", 0)
		if err != nil || isrcCleaned != "TWA531900777" {
			t.Fatalf("cleaned bilingual got (%q, %v), want ('TWA531900777', nil)", isrcCleaned, err)
		}
	})

	t.Run("does not split bilingual collaboration with keyword into featured artist", func(t *testing.T) {
		s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/search" {
				q := r.URL.Query().Get("q")
				if strings.Contains(q, `artist:"歌手B"`) {
					t.Errorf("unexpected standalone featured artist query: %s", q)
				}
				if strings.Contains(q, `artist:"ArtistA"`) {
					return jsonResponse(http.StatusOK, `{
						"data":[{"id":888,"title":"Duet Song","duration":200,"artist":{"name":"歌手B"}}]
					}`), nil
				}
				return jsonResponse(http.StatusOK, `{"data":[]}`), nil
			}
			return jsonResponse(http.StatusOK, `{"id":888,"isrc":"JPXX00000888"}`), nil
		})

		isrc, err := s.lookupDeezerISRC(context.Background(), "Duet Song", "ArtistA with 歌手B", "", 0)
		if err != nil || isrc != "" {
			t.Fatalf("got (%q, %v), want ('', nil)", isrc, err)
		}
	})
}
