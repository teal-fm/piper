package musicbrainz

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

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
		{
			name: "lucene escaping",
			params: SearchParams{
				Track:   `Say "Hello" \ [Test]: *?`,
				Artist:  `A\B "C"`,
				Release: `Rel [1]: "Deluxe"`,
			},
			want: `recording:"Say \"Hello\" \\ [Test]: *?" AND artist:"A\\B \"C\"" AND release:"Rel [1]: \"Deluxe\""`,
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
		case strings.Contains(q, `artist:"宇宙人 Cosmos People"`):
			return jsonResponse(http.StatusOK, `{"artists":[]}`), nil
		case strings.Contains(q, `artist:"宇宙人"`):
			return jsonResponse(http.StatusOK, `{
				"artists":[
					{"id":"arid-cosmos-jp","name":"宇宙人","score":100,"aliases":[{"name":"Uchuujin"}]},
					{"id":"arid-cosmos-tw","name":"宇宙人","score":100,"aliases":[{"name":"Cosmos People"}]}
				]
			}`), nil
		case strings.Contains(q, `artist:"Cosmos People"`):
			return jsonResponse(http.StatusOK, `{"artists":[{"id":"arid-cosmos-tw","name":"宇宙人","score":100,"aliases":[{"name":"Cosmos People"}]}]}`), nil
		case strings.Contains(q, `artist:"ARASHI 嵐"`):
			t.Errorf("2-word bilingual artist should skip reversed-word query: %s", q)
			return jsonResponse(http.StatusOK, `{"artists":[]}`), nil
		case strings.Contains(q, `artist:"嵐 ARASHI"`):
			return jsonResponse(http.StatusOK, `{"artists":[]}`), nil
		case strings.Contains(q, `artist:"嵐"`):
			return jsonResponse(http.StatusOK, `{"artists":[{"id":"arid-arashi","name":"嵐","score":100,"aliases":[{"name":"ARASHI"}]}]}`), nil
		case strings.Contains(q, `artist:"ARASHI"`):
			return jsonResponse(http.StatusOK, `{"artists":[{"id":"arid-arashi","name":"嵐","score":100,"aliases":[{"name":"ARASHI"}]}]}`), nil
		case strings.Contains(q, `artist:"松永"`):
			return jsonResponse(http.StatusOK, `{"artists":[{"id":"arid-spurious-matsunaga","name":"松永","score":100}]}`), nil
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
		{input: "宇宙人 Cosmos People", wantID: "arid-cosmos-tw"},
		{input: "宇宙人 Cosmos People - Topic", wantID: "arid-cosmos-tw"},
		{input: "嵐 ARASHI", wantID: "arid-arashi"},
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

	// Unindexed "DJ 松永" must not strip short Latin prefix "DJ" to match bare "松永".
	if djIDs, err := s.SearchArtistMBIDs(t.Context(), "DJ 松永"); err != nil || len(djIDs) != 0 {
		t.Fatalf("expected unindexed DJ 松永 not to split into 松永, got (%v, %v)", djIDs, err)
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

func TestCatalogAndArtistSearchHardening(t *testing.T) {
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
}

func TestArtistSearchResultUnmarshalJSON(t *testing.T) {
	var explicitZero ArtistSearchResult
	if err := json.Unmarshal([]byte(`{"id":"arid-zero","name":"Artist","score":0}`), &explicitZero); err != nil {
		t.Fatalf("unmarshal explicitZero: %v", err)
	}
	if !explicitZero.hasExplicitScore || explicitZero.Score != 0 {
		t.Fatalf("got hasExplicitScore=%v score=%d, want true, 0", explicitZero.hasExplicitScore, explicitZero.Score)
	}

	var omitted ArtistSearchResult
	if err := json.Unmarshal([]byte(`{"id":"arid-omitted","name":"Artist"}`), &omitted); err != nil {
		t.Fatalf("unmarshal omitted: %v", err)
	}
	if omitted.hasExplicitScore || omitted.Score != 0 {
		t.Fatalf("got hasExplicitScore=%v score=%d, want false, 0", omitted.hasExplicitScore, omitted.Score)
	}

	var explicitHigh ArtistSearchResult
	if err := json.Unmarshal([]byte(`{"id":"arid-high","name":"Artist","score":95}`), &explicitHigh); err != nil {
		t.Fatalf("unmarshal explicitHigh: %v", err)
	}
	if !explicitHigh.hasExplicitScore || explicitHigh.Score != 95 {
		t.Fatalf("got hasExplicitScore=%v score=%d, want true, 95", explicitHigh.hasExplicitScore, explicitHigh.Score)
	}

	got := selectBestArtistMBIDs([]ArtistSearchResult{explicitZero, omitted}, "Artist", 3)
	if len(got) != 1 || got[0] != "arid-omitted" {
		t.Fatalf("selectBestArtistMBIDs() = %v, want [arid-omitted]", got)
	}
}

func TestDecodeBoundedJSONRejectsOversizePayload(t *testing.T) {
	t.Run("rejects oversize JSON failing decode at limit", func(t *testing.T) {
		body := `{"title":"` + strings.Repeat("a", maxHTTPResponseBytes+32) + `"}`
		var out Recording
		err := decodeBoundedJSON(jsonResponse(http.StatusOK, body), "https://musicbrainz.org/ws/2/recording", "MusicBrainz", &out)
		if err == nil || !strings.Contains(err.Error(), "exceeded") {
			t.Fatalf("expected size-limit error, got %v", err)
		}
	})

	t.Run("rejects valid JSON consuming past maxHTTPResponseBytes", func(t *testing.T) {
		body := strings.Repeat(" ", maxHTTPResponseBytes) + `{"id":"rec-1"}`
		var out Recording
		err := decodeBoundedJSON(jsonResponse(http.StatusOK, body), "https://musicbrainz.org/ws/2/recording", "MusicBrainz", &out)
		if err == nil || !strings.Contains(err.Error(), "exceeded") {
			t.Fatalf("expected size-limit error, got %v", err)
		}
	})

	t.Run("accepts small valid JSON with trailing whitespace", func(t *testing.T) {
		var out Recording
		err := decodeBoundedJSON(jsonResponse(http.StatusOK, `{"id":"rec-ok"}   `), "https://musicbrainz.org/ws/2/recording", "MusicBrainz", &out)
		if err != nil || out.ID != "rec-ok" {
			t.Fatalf("got (%+v, %v), want rec-ok, nil", out, err)
		}
	})
}

func TestSearchArtistMBIDsSkipsEmptyCacheWhenCtxExpires(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	s := newTestMBService(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			// Simulate caller context expiring right as the raw artist search completes empty.
			cancel()
			return jsonResponse(http.StatusOK, `{"artists":[]}`), nil
		}
		return jsonResponse(http.StatusOK, `{"artists":[{"id":"arid-recovered","name":"Raw & Guest","score":100}]}`), nil
	})

	ids, err := s.SearchArtistMBIDs(ctx, "Raw & Guest")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got ids=%v err=%v", ids, err)
	}

	ids, err = s.SearchArtistMBIDs(context.Background(), "Raw & Guest")
	if err != nil {
		t.Fatalf("retry failed: %v", err)
	}
	if len(ids) != 1 || ids[0] != "arid-recovered" || calls != 2 {
		t.Fatalf("got ids=%v calls=%d, want [arid-recovered] with calls=2", ids, calls)
	}
}
