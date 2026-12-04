package musicbrainz

import (
	"net/http"
	"strings"
	"testing"

	"github.com/teal-fm/piper/models"
)

func TestTransliterationHelpers(t *testing.T) {
	t.Run("japaneseToRomaji", func(t *testing.T) {
		cases := []struct {
			input string
			want  string
		}{
			{input: "君は天然色", want: "kimiwatennenshoku"},
			{input: "恋するカレン", want: "koisurukaren"},
			{input: "カナリア諸島にて", want: "kanariashotonite"},
			{input: "我が心のピンボール", want: "wagakokoronopinboru"},
			{input: "FUN×4", want: "funx4"},
		}
		for _, tc := range cases {
			got := normalizePhonetic(japaneseToRomaji(tc.input))
			if got != tc.want {
				t.Errorf("normalizePhonetic(japaneseToRomaji(%q)) = %q, want %q", tc.input, got, tc.want)
			}
		}
	})

	t.Run("chineseToPinyin", func(t *testing.T) {
		cases := []struct {
			input string
			want  string
		}{
			{input: "爱疯了", want: "aifengre"},
			{input: "相见恨晚", want: "xiangjianhenwan"},
			{input: "回味", want: "huiwei"},
			{input: "甘愿", want: "ganyuan"},
			{input: "死心眼", want: "sixinyan"},
		}
		for _, tc := range cases {
			got := normalizePhonetic(chineseToPinyin(tc.input))
			if got != tc.want {
				t.Errorf("normalizePhonetic(chineseToPinyin(%q)) = %q, want %q", tc.input, got, tc.want)
			}
		}
	})

	t.Run("hangulToRomaja", func(t *testing.T) {
		cases := []struct {
			input string
			want  string
		}{
			{input: "봄날", want: "bomnar"},
			{input: "강남스타일", want: "gangnamseutair"},
		}
		for _, tc := range cases {
			got := normalizePhonetic(hangulToRomaja(tc.input))
			if got != tc.want {
				t.Errorf("normalizePhonetic(hangulToRomaja(%q)) = %q, want %q", tc.input, got, tc.want)
			}
		}
	})

	t.Run("cyrillicToLatin", func(t *testing.T) {
		cases := []struct {
			input string
			want  string
		}{
			{input: "Группа крови", want: "gruppakrovi"},
			{input: "Судно", want: "sudno"},
		}
		for _, tc := range cases {
			got := normalizePhonetic(cyrillicToLatin(tc.input))
			if got != tc.want {
				t.Errorf("normalizePhonetic(cyrillicToLatin(%q)) = %q, want %q", tc.input, got, tc.want)
			}
		}
	})
}

func TestMatchRecordingPhonetically(t *testing.T) {
	c := NewMetadataCleaner()

	recs := []Recording{
		{ID: "rec-1", Title: "君は天然色", Length: 301000, ISRCs: []string{"JPU902002911"}},
		{ID: "rec-2", Title: "恋するカレン", Length: 204000, ISRCs: []string{"JPU902002918"}},
		{ID: "rec-3", Title: "FUN×4", Length: 205000, ISRCs: []string{"JPU902002919"}},
		{ID: "rec-4", Title: "愛瘋了", Length: 250000},
		{ID: "rec-5", Title: "相見恨晚", Length: 255000},
		{ID: "rec-6", Title: "君は天然色 (Music Video)", Video: true, Length: 301000},
		{ID: "rec-7", Title: "恋するカレン (instrumental)", Length: 204000},
		{ID: "rec-8", Title: "봄날", Length: 274000},
		{ID: "rec-9", Title: "Группа крови", Length: 286000},
		{ID: "rec-10", Title: "一翦梅", Length: 234000, ISRCs: []string{"TWA471006010"}},
		{ID: "rec-11", Title: "Don't You", Length: 260000},
		{ID: "rec-12", Title: "Rocket Man", Length: 281000},
	}

	tests := []struct {
		name   string
		track  models.Track
		wantID string
	}{
		{name: "Kimiwa Tennenshoku", track: models.Track{Name: "Kimiwa Tennenshoku"}, wantID: "rec-1"},
		{name: "Koisuru Kalen", track: models.Track{Name: "Koisuru Kalen"}, wantID: "rec-2"},
		{name: "FUNX4", track: models.Track{Name: "FUNX4"}, wantID: "rec-3"},
		{name: "Ai Fong Le", track: models.Track{Name: "Ai Fong Le"}, wantID: "rec-4"},
		{name: "Xiang Jian Hen Wan", track: models.Track{Name: "Xiang Jian Hen Wan"}, wantID: "rec-5"},
		{name: "Bomnal Hangul", track: models.Track{Name: "Bomnal"}, wantID: "rec-8"},
		{name: "Gruppa Krovi Cyrillic", track: models.Track{Name: "Gruppa Krovi"}, wantID: "rec-9"},
		{name: "Yi Jian Mei paren subtitle", track: models.Track{Name: "Yi Jian Mei (xue hua piao piao bei feng xiao xiao)"}, wantID: "rec-10"},
		{name: "Latin paren title does not match shorter Latin candidate (Don't You)", track: models.Track{Name: "Don't You (Forget About Me)"}, wantID: ""},
		{name: "Latin paren title does not match shorter Latin candidate (Rocket Man)", track: models.Track{Name: "Rocket Man (I Think It's Going to Be a Long, Long Time)"}, wantID: ""},
		{name: "unrelated title returns nil", track: models.Track{Name: "Completely Different Song"}, wantID: ""},
		{name: "duration mismatch rejected", track: models.Track{Name: "Koisuru Kalen", DurationMs: 500000}, wantID: ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := matchRecordingPhonetically(recs, tc.track, c)
			if tc.wantID == "" {
				if got != nil {
					t.Fatalf("expected nil, got %+v", got)
				}
				return
			}
			if got == nil || got.ID != tc.wantID {
				t.Fatalf("got %+v, want ID %s", got, tc.wantID)
			}
		})
	}
}

func TestHydrateTrackTier45PureMBBeforeDeezer(t *testing.T) {
	t.Run("matches via release tracklist without calling Deezer", func(t *testing.T) {
		deezerCalled := false
		s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "api.deezer.com" {
				deezerCalled = true
				return jsonResponse(http.StatusInternalServerError, ""), nil
			}
			switch r.URL.Path {
			case "/ws/2/artist":
				return jsonResponse(http.StatusOK, `{"artists":[{"id":"arid-ohtaki","name":"大滝詠一","score":100,"aliases":[{"name":"Eiichi Ohtaki"}]}]}`), nil
			case "/ws/2/release":
				return jsonResponse(http.StatusOK, `{"releases":[{"id":"rel-alv","title":"A LONG VACATION","status":"Official","date":"1981-03-21","release-group":{"id":"rg-alv","title":"A LONG VACATION","primary-type":"Album"}}]}`), nil
			case "/ws/2/release/rel-alv":
				return jsonResponse(http.StatusOK, `{
					"id":"rel-alv",
					"title":"A LONG VACATION",
					"status":"Official",
					"media":[{
						"tracks":[{
							"title":"君は天然色",
							"length":301000,
							"artist-credit":[{"name":"大滝詠一","artist":{"id":"arid-ohtaki","name":"大滝詠一"}}],
							"recording":{"id":"rec-kimiwa","title":"君は天然色","length":301000,"isrcs":["JPU902002911"]}
						}]
					}]
				}`), nil
			default:
				return jsonResponse(http.StatusOK, `{"recordings":[]}`), nil
			}
		})

		got, err := HydrateTrack(s, models.Track{
			Name:   "Kimiwa Tennenshoku",
			Album:  "a long vacation",
			Artist: []models.Artist{{Name: "Eiichi Ohtaki"}},
		})
		if err != nil {
			t.Fatalf("HydrateTrack failed: %v", err)
		}
		if deezerCalled {
			t.Fatal("Deezer should not be called when MB Tier 4.5 release tracklist matches")
		}
		if got.RecordingMBID == nil || *got.RecordingMBID != "rec-kimiwa" {
			t.Fatalf("got RecordingMBID=%v, want rec-kimiwa", got.RecordingMBID)
		}
		if got.ReleaseMBID == nil || *got.ReleaseMBID != "rel-alv" {
			t.Fatalf("got ReleaseMBID=%v, want rel-alv", got.ReleaseMBID)
		}
	})

	t.Run("matches via artist catalog browse when album missing from MB", func(t *testing.T) {
		deezerCalled := false
		s := newTestMBAndDeezerService(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "api.deezer.com" {
				deezerCalled = true
				return jsonResponse(http.StatusInternalServerError, ""), nil
			}
			switch r.URL.Path {
			case "/ws/2/artist":
				return jsonResponse(http.StatusOK, `{"artists":[{"id":"arid-julia","name":"彭佳慧","score":100,"aliases":[{"name":"Julia Peng"}]}]}`), nil
			case "/ws/2/release":
				return jsonResponse(http.StatusOK, `{"releases":[]}`), nil
			case "/ws/2/recording":
				if r.URL.Query().Get("artist") == "arid-julia" {
					return jsonResponse(http.StatusOK, `{
						"recordings":[{
							"id":"rec-aifongle",
							"title":"爱疯了",
							"length":250000,
							"artist-credit":[{"name":"彭佳慧","artist":{"id":"arid-julia","name":"彭佳慧"}}]
						}]
					}`), nil
				}
				if strings.Contains(r.URL.Query().Get("query"), "rid:rec-aifongle") {
					return jsonResponse(http.StatusOK, `{
						"recordings":[{
							"id":"rec-aifongle",
							"title":"爱疯了",
							"length":250000,
							"artist-credit":[{"name":"彭佳慧","artist":{"id":"arid-julia","name":"彭佳慧"}}],
							"releases":[{"id":"rel-aifongle","title":"愛瘋了","status":"Official","release-group":{"id":"rg-1","title":"愛瘋了","primary-type":"Album"}}]
						}]
					}`), nil
				}
				return jsonResponse(http.StatusOK, `{"recordings":[]}`), nil
			default:
				return jsonResponse(http.StatusOK, `{"recordings":[]}`), nil
			}
		})

		got, err := HydrateTrack(s, models.Track{
			Name:   "Ai Fong Le",
			Album:  "Ultimate Julia Peng",
			Artist: []models.Artist{{Name: "Julia Peng"}},
		})
		if err != nil {
			t.Fatalf("HydrateTrack failed: %v", err)
		}
		if deezerCalled {
			t.Fatal("Deezer should not be called when MB Tier 4.5 artist catalog matches")
		}
		if got.RecordingMBID == nil || *got.RecordingMBID != "rec-aifongle" {
			t.Fatalf("got RecordingMBID=%v, want rec-aifongle", got.RecordingMBID)
		}
		if got.ReleaseMBID == nil || *got.ReleaseMBID != "rel-aifongle" {
			t.Fatalf("got ReleaseMBID=%v, want rel-aifongle", got.ReleaseMBID)
		}
	})
}

func TestPhoneticFalsePositivesAndEdgeCases(t *testing.T) {
	c := NewMetadataCleaner()

	t.Run("pure latin near-misses and strict collisions never match", func(t *testing.T) {
		cases := []struct {
			query     string
			candidate string
		}{
			{query: "Thoughts", candidate: "Thought"},
			{query: "Part 1", candidate: "Part 2"},
			{query: "Loves", candidate: "Lives"},
			{query: "Track 1", candidate: "Track 2"},
			{query: "Good", candidate: "God"},
			{query: "Fool", candidate: "For"},
			{query: "Light", candidate: "Right"},
			{query: "Call", candidate: "Car"},
			{query: "Feel", candidate: "Fell"},
		}
		for _, tc := range cases {
			recs := []Recording{{ID: "rec-1", Title: tc.candidate}}
			if got := matchRecordingPhonetically(recs, models.Track{Name: tc.query}, c); got != nil {
				t.Errorf("matchRecordingPhonetically(%q vs %q) = %+v, want nil", tc.query, tc.candidate, got)
			}
		}
	})

	t.Run("one-sided and mismatched digits rejected while matching digit succeeds", func(t *testing.T) {
		if got := matchRecordingPhonetically([]Recording{{ID: "rec-p2", Title: "第2章"}}, models.Track{Name: "Dai 1 Shou"}, c); got != nil {
			t.Fatalf("Dai 1 Shou matched 第2章: %+v", got)
		}
		if got := matchRecordingPhonetically([]Recording{{ID: "rec-nodigits", Title: "第章"}}, models.Track{Name: "Dai 1 Shou"}, c); got != nil {
			t.Fatalf("Dai 1 Shou matched 第章: %+v", got)
		}
		if got := matchRecordingPhonetically([]Recording{{ID: "rec-op2", Title: "オープニング2"}}, models.Track{Name: "Opening"}, c); got != nil {
			t.Fatalf("Opening matched オープニング2: %+v", got)
		}
		if got := matchRecordingPhonetically([]Recording{{ID: "rec-p2", Title: "第2章"}}, models.Track{Name: "Dai 2 Shou"}, c); got == nil || got.ID != "rec-p2" {
			t.Fatalf("Dai 2 Shou got %+v, want rec-p2", got)
		}
	})

	t.Run("hepburn macrons and diacritics fold cleanly", func(t *testing.T) {
		cases := []struct {
			input string
			want  string
		}{
			{input: "Shōtō", want: "shoto"},
			{input: "Jūnihun", want: "junihun"},
			{input: "Tōkyō", want: "tokyo"},
			{input: "Björk", want: "bjork"},
		}
		for _, tc := range cases {
			if got := normalizePhonetic(tc.input); got != tc.want {
				t.Errorf("normalizePhonetic(%q) = %q, want %q", tc.input, got, tc.want)
			}
		}

		recs := []Recording{{ID: "rec-canaria", Title: "カナリア諸島にて"}}
		got := matchRecordingPhonetically(recs, models.Track{Name: "Canaria Shōtō Nite"}, c)
		if got == nil || got.ID != "rec-canaria" {
			t.Fatalf("Canaria Shōtō Nite got %+v, want rec-canaria", got)
		}
	})

	t.Run("tie-breaking is transitive and order independent", func(t *testing.T) {
		officialRel := Release{
			ID:           "rel-off",
			Title:        "Album",
			Status:       "Official",
			ReleaseGroup: &ReleaseGroup{PrimaryType: "Album"},
		}
		recA := Recording{ID: "rec-a", Title: "きみはてんねんしょく", Length: 301000, ISRCs: []string{"JP1"}, Releases: []Release{officialRel}}
		recB := Recording{ID: "rec-b", Title: "きみはてんねんしよく", Length: 301000, ISRCs: []string{"JP2"}, Releases: []Release{officialRel}}
		recC := Recording{ID: "rec-c", Title: "きみはてんねんしょき"}

		got1 := matchRecordingPhonetically([]Recording{recA, recB, recC}, models.Track{Name: "Kimi wa Tennenshoku", DurationMs: 301000}, c)
		got2 := matchRecordingPhonetically([]Recording{recC, recB, recA}, models.Track{Name: "Kimi wa Tennenshoku", DurationMs: 301000}, c)
		if got1 == nil || got2 == nil || got1.ID != got2.ID {
			t.Fatalf("order-dependent phonetic selection: got1=%+v got2=%+v", got1, got2)
		}
	})

	t.Run("cross-variant live request does not match instrumental recording", func(t *testing.T) {
		recs := []Recording{
			{ID: "rec-inst", Title: "君は天然色 (Instrumental)", Length: 301000},
			{ID: "rec-live", Title: "君は天然色 (Live)", Length: 301000},
		}
		got := matchRecordingPhonetically(recs, models.Track{Name: "Kimi wa Tennenshoku (Live)"}, c)
		if got == nil || got.ID != "rec-live" {
			t.Fatalf("got %+v, want rec-live", got)
		}

		onlyInst := recs[:1]
		if got := matchRecordingPhonetically(onlyInst, models.Track{Name: "Kimi wa Tennenshoku (Live)"}, c); got != nil {
			t.Fatalf("expected nil when only conflicting instrumental exists, got %+v", got)
		}
	})

	t.Run("matchesExpectedAlbum strips release editions on cross-script albums", func(t *testing.T) {
		matcher := newAlbumMatcher("Arubamu", c)
		if !matcher.matches("アルバム (Deluxe Edition)") {
			t.Fatal("expected Arubamu to match アルバム (Deluxe Edition)")
		}
	})
}
