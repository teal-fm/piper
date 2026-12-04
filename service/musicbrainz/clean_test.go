package musicbrainz

import "testing"

func TestStripTrailingRomanization(t *testing.T) {
	c := NewMetadataCleaner()

	tests := []struct {
		name     string
		input    string
		want     string
		wantDone bool
	}{
		{
			name:     "japanese with trailing romanization",
			input:    "死神 - Shinigami",
			want:     "死神",
			wantDone: true,
		},
		{
			name:     "japanese with spaces in romanization",
			input:    "猿芝居 - Saru shibai",
			want:     "猿芝居",
			wantDone: true,
		},
		{
			name:     "japanese with en dash romanization",
			input:    "まつり – Matsuri",
			want:     "まつり",
			wantDone: true,
		},
		{
			name:     "japanese with version suffix not romanization",
			input:    "死神 - Instrumental",
			want:     "死神 - Instrumental",
			wantDone: false,
		},
		{
			name:     "japanese with live suffix not romanization",
			input:    "まつり - Live",
			want:     "まつり - Live",
			wantDone: false,
		},
		{
			name:     "pure latin with dash",
			input:    "Beneath the Mask -Rain-",
			want:     "Beneath the Mask -Rain-",
			wantDone: false,
		},
		{
			name:     "pure cjk with plus",
			input:    "マルゲリータ ＋ アイナ・ジ・エンド",
			want:     "マルゲリータ ＋ アイナ・ジ・エンド",
			wantDone: false,
		},
		{
			name:     "both sides non-latin",
			input:    "死神 - しのび",
			want:     "死神 - しのび",
			wantDone: false,
		},
		{
			name:     "music video not stripped",
			input:    "死神 - Music Video",
			want:     "死神 - Music Video",
			wantDone: false,
		},
		{
			name:     "sped up not stripped",
			input:    "死神 - Sped Up",
			want:     "死神 - Sped Up",
			wantDone: false,
		},
		{
			name:     "live at budokan not stripped",
			input:    "死神 - Live at Budokan",
			want:     "死神 - Live at Budokan",
			wantDone: false,
		},
		{
			name:     "taylors version with curly apostrophe not stripped",
			input:    "死神 - Taylor’s Version",
			want:     "死神 - Taylor’s Version",
			wantDone: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := c.StripTrailingRomanization(tt.input)
			if got != tt.want || ok != tt.wantDone {
				t.Errorf("StripTrailingRomanization(%q) = (%q, %v), want (%q, %v)", tt.input, got, ok, tt.want, tt.wantDone)
			}
		})
	}
}

func TestCleanRecording(t *testing.T) {
	c := NewMetadataCleaner()

	tests := []struct {
		name     string
		input    string
		want     string
		wantDone bool
	}{
		{
			name:     "does not strip trailing romanization directly",
			input:    "弾きこもり - Hikikomori",
			want:     "弾きこもり - Hikikomori",
			wantDone: false,
		},
		{
			name:     "preserves pure cjk",
			input:    "在這裡等你",
			want:     "在這裡等你",
			wantDone: false,
		},
		{
			name:     "preserves mixed cjk and latin feature without dropping cjk",
			input:    "死神 (feat. XYZ)",
			want:     "死神",
			wantDone: true,
		},
		{
			name:     "strips remaster guff",
			input:    "Owner of a Lonely Heart (2013 Remaster)",
			want:     "Owner of a Lonely Heart",
			wantDone: true,
		},
		{
			name:     "preserves meaningful parenthetical",
			input:    "7 Minutes in Heaven (Atavan Halen)",
			want:     "7 Minutes in Heaven (Atavan Halen)",
			wantDone: false,
		},
		{
			name:     "strips japanese plus collaborator",
			input:    "マルゲリータ ＋ アイナ・ジ・エンド",
			want:     "マルゲリータ",
			wantDone: true,
		},
		{
			name:     "preserves english plus title",
			input:    "Love + War",
			want:     "Love + War",
			wantDone: false,
		},
		{
			name:     "preserves Taylor's Version recording suffix",
			input:    "Love Story (Taylor's Version)",
			want:     "Love Story (Taylor's Version)",
			wantDone: false,
		},
		{
			name:     "preserves Re-Recorded recording suffix",
			input:    "Song Name (Re-Recorded)",
			want:     "Song Name (Re-Recorded)",
			wantDone: false,
		},
		{
			name:     "strips full-width official music video",
			input:    "夜に駆ける【Official Music Video】",
			want:     "夜に駆ける",
			wantDone: true,
		},
		{
			name:     "strips full-width instrumental",
			input:    "曲名（Instrumental）",
			want:     "曲名",
			wantDone: true,
		},
		{
			name:     "strips full-width remastered year",
			input:    "曲名（Remastered 2020）",
			want:     "曲名",
			wantDone: true,
		},
		{
			name:     "preserves full-width non-guff version",
			input:    "曲名（別バージョン）",
			want:     "曲名（別バージョン）",
			wantDone: false,
		},
		{
			name:     "preserves full-width non-guff language tag",
			input:    "夜に駆ける（英語）",
			want:     "夜に駆ける（英語）",
			wantDone: false,
		},
		{
			name:     "strips stacked feature and remaster suffixes",
			input:    "Song Title (feat. Guest) (2023 Remaster)",
			want:     "Song Title",
			wantDone: true,
		},
		{
			name:     "strips bracketed with-artist feature",
			input:    "Where Are Ü Now (with Justin Bieber)",
			want:     "Where Are Ü Now",
			wantDone: true,
		},
		{
			name:     "preserves unbracketed with in song title",
			input:    "Dance With Me",
			want:     "Dance With Me",
			wantDone: false,
		},
		{
			name:     "strips stacked acoustic and remaster suffixes",
			input:    "Song (Acoustic) [2024 Remaster]",
			want:     "Song",
			wantDone: true,
		},
		{
			name:     "does not match ver inside Never",
			input:    "Song (Never)",
			want:     "Song (Never)",
			wantDone: false,
		},
		{
			name:     "does not match live inside Alive",
			input:    "Song (Alive)",
			want:     "Song (Alive)",
			wantDone: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := c.CleanRecording(tt.input)
			if got != tt.want || ok != tt.wantDone {
				t.Errorf("CleanRecording(%q) = (%q, %v), want (%q, %v)", tt.input, got, ok, tt.want, tt.wantDone)
			}
		})
	}
}

func TestCleanRelease(t *testing.T) {
	c := NewMetadataCleaner()

	tests := []struct {
		name     string
		input    string
		want     string
		wantDone bool
	}{
		{
			name:     "deluxe version",
			input:    "90125 (Deluxe Version)",
			want:     "90125",
			wantDone: true,
		},
		{
			name:     "remastered",
			input:    "So (Remastered)",
			want:     "So",
			wantDone: true,
		},
		{
			name:     "stacked edition and remaster",
			input:    "Lighght (Deluxe Edition) [2024 Remaster]",
			want:     "Lighght",
			wantDone: true,
		},
		{
			name:     "non-guff parenthetical preserved",
			input:    "Album (Part 2)",
			want:     "Album (Part 2)",
			wantDone: false,
		},
		{
			name:     "plain album unchanged",
			input:    "Transatlanticism",
			want:     "Transatlanticism",
			wantDone: false,
		},
		{
			name:     "preserves drumless edition",
			input:    "Random Access Memories (Drumless Edition)",
			want:     "Random Access Memories (Drumless Edition)",
			wantDone: false,
		},
		{
			name:     "preserves instrumental version",
			input:    "Album (Instrumental Version)",
			want:     "Album (Instrumental Version)",
			wantDone: false,
		},
		{
			name:     "preserves Taylor's Version release suffix",
			input:    "Fearless (Taylor's Version)",
			want:     "Fearless (Taylor's Version)",
			wantDone: false,
		},
		{
			name:     "preserves Re-Recorded release suffix",
			input:    "Greatest Album (Re-Recorded)",
			want:     "Greatest Album (Re-Recorded)",
			wantDone: false,
		},
		{
			name:     "preserves live with UTF-8 em dash boundary",
			input:    "Album (Live—Tokyo)",
			want:     "Album (Live—Tokyo)",
			wantDone: false,
		},
		{
			name:     "preserves live after earlier substring match",
			input:    "Album (Deliverance Live Edition)",
			want:     "Album (Deliverance Live Edition)",
			wantDone: false,
		},
		{
			name:     "does not match disc inside Discourse",
			input:    "Album (Discourse)",
			want:     "Album (Discourse)",
			wantDone: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := c.CleanRelease(tt.input)
			if got != tt.want || ok != tt.wantDone {
				t.Errorf("CleanRelease(%q) = (%q, %v), want (%q, %v)", tt.input, got, ok, tt.want, tt.wantDone)
			}
		})
	}
}

func TestStripTrailingLatinParen(t *testing.T) {
	c := NewMetadataCleaner()
	tests := []struct {
		name     string
		input    string
		want     string
		wantDone bool
	}{
		{name: "korean with english paren", input: "봄날 (Spring Day)", want: "봄날", wantDone: true},
		{name: "japanese with english paren", input: "夜に駆ける (Racing into the Night)", want: "夜に駆ける", wantDone: true},
		{name: "pure latin paren unchanged", input: "7 Minutes in Heaven (Atavan Halen)", want: "7 Minutes in Heaven (Atavan Halen)", wantDone: false},
		{name: "cjk with guff paren unchanged", input: "死神 (Remix)", want: "死神 (Remix)", wantDone: false},
		{name: "cjk with live location paren unchanged", input: "봄날 (Live at Seoul)", want: "봄날 (Live at Seoul)", wantDone: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := c.StripTrailingLatinParen(tt.input)
			if got != tt.want || ok != tt.wantDone {
				t.Errorf("StripTrailingLatinParen(%q) = (%q, %v), want (%q, %v)", tt.input, got, ok, tt.want, tt.wantDone)
			}
		})
	}
}

func TestCleanArtist(t *testing.T) {
	c := NewMetadataCleaner()
	tests := []struct {
		name     string
		input    string
		want     string
		wantDone bool
	}{
		{name: "youtube topic hyphen", input: "YOASOBI - Topic", want: "YOASOBI", wantDone: true},
		{name: "youtube topic en dash", input: "Fei Yu-Ching – Topic", want: "Fei Yu-Ching", wantDone: true},
		{name: "collab ampersand split", input: "Monster Siren Records & Guest", want: "Monster Siren Records", wantDone: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := c.CleanArtist(tt.input)
			if got != tt.want || ok != tt.wantDone {
				t.Errorf("CleanArtist(%q) = (%q, %v), want (%q, %v)", tt.input, got, ok, tt.want, tt.wantDone)
			}
		})
	}
}

func TestExtractTrailingNativeTitle(t *testing.T) {
	c := NewMetadataCleaner()
	tests := []struct {
		name     string
		input    string
		want     string
		wantDone bool
	}{
		{name: "korean in ascii paren", input: "Spring Day (봄날)", want: "봄날", wantDone: true},
		{name: "japanese in ascii paren", input: "Racing into the Night (夜に駆ける)", want: "夜に駆ける", wantDone: true},
		{name: "chinese after hyphen", input: "Yi Jian Mei - 一翦梅", want: "一翦梅", wantDone: true},
		{name: "korean in full-width paren", input: "Spring Day（봄날）", want: "봄날", wantDone: true},
		{name: "pure latin paren unchanged", input: "Don't You (Forget About Me)", want: "Don't You (Forget About Me)", wantDone: false},
		{name: "native first dual title unchanged", input: "봄날 (Spring Day)", want: "봄날 (Spring Day)", wantDone: false},
		{name: "guff suffix unchanged", input: "Song - Instrumental", want: "Song - Instrumental", wantDone: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := c.ExtractTrailingNativeTitle(tt.input)
			if got != tt.want || ok != tt.wantDone {
				t.Errorf("ExtractTrailingNativeTitle(%q) = (%q, %v), want (%q, %v)", tt.input, got, ok, tt.want, tt.wantDone)
			}
		})
	}
}

func TestStripTrailingNonLatinParen(t *testing.T) {
	c := NewMetadataCleaner()
	tests := []struct {
		name     string
		input    string
		want     string
		wantDone bool
	}{
		{name: "latin with korean paren", input: "Gangnam Style (강남스타일)", want: "Gangnam Style", wantDone: true},
		{name: "latin with same-script variant unchanged", input: "Gangnam Style (Sped Up)", want: "Gangnam Style (Sped Up)", wantDone: false},
		{name: "mixed latin+non-latin left unchanged", input: "봄날 Spring (봄)", want: "봄날 Spring (봄)", wantDone: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := c.StripTrailingNonLatinParen(tt.input)
			if got != tt.want || ok != tt.wantDone {
				t.Errorf("StripTrailingNonLatinParen(%q) = (%q, %v), want (%q, %v)", tt.input, got, ok, tt.want, tt.wantDone)
			}
		})
	}
}

func TestSplitBilingualArtist(t *testing.T) {
	c := NewMetadataCleaner()
	tests := []struct {
		name         string
		input        string
		wantNonLatin string
		wantLatin    string
		wantOK       bool
	}{
		{name: "cjk then english multi-word", input: "宇宙人 Cosmos People", wantNonLatin: "宇宙人", wantLatin: "Cosmos People", wantOK: true},
		{name: "with topic suffix", input: "宇宙人 Cosmos People - Topic", wantNonLatin: "宇宙人", wantLatin: "Cosmos People", wantOK: true},
		{name: "english then cjk", input: "Cosmos People 宇宙人", wantNonLatin: "宇宙人", wantLatin: "Cosmos People", wantOK: true},
		{name: "multi-word non-latin and latin", input: "藤井 風 Fujii Kaze", wantNonLatin: "藤井 風", wantLatin: "Fujii Kaze", wantOK: true},
		{name: "single ideograph plus latin", input: "嵐 ARASHI", wantNonLatin: "嵐", wantLatin: "ARASHI", wantOK: true},
		{name: "uppercase X in band name kept", input: "Monsta X 몬스타엑스", wantNonLatin: "몬스타엑스", wantLatin: "Monsta X", wantOK: true},
		{name: "short DJ prefix rejected", input: "DJ 松永", wantOK: false},
		{name: "single token mixed script rejected", input: "Official髭男dism", wantOK: false},
		{name: "collaboration word rejected", input: "m-flo loves 日之内エミ", wantOK: false},
		{name: "with collaboration rejected", input: "ArtistA with 歌手B", wantOK: false},
		{name: "and collaboration rejected", input: "ArtistA and 歌手B", wantOK: false},
		{name: "lowercase x collaboration rejected", input: "ArtistA x 歌手B", wantOK: false},
		{name: "attached ampersand rejected", input: "ArtistA &歌手B", wantOK: false},
		{name: "pure latin unchanged", input: "Tyler, The Creator", wantOK: false},
		{name: "single word cjk unchanged", input: "宇宙人", wantOK: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotNL, gotLat, gotOK := c.SplitBilingualArtist(tt.input)
			if gotOK != tt.wantOK || gotNL != tt.wantNonLatin || gotLat != tt.wantLatin {
				t.Errorf("SplitBilingualArtist(%q) = (%q, %q, %v), want (%q, %q, %v)",
					tt.input, gotNL, gotLat, gotOK, tt.wantNonLatin, tt.wantLatin, tt.wantOK)
			}
		})
	}
}
