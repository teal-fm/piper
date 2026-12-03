package musicbrainz

import "testing"

func TestStripTrailingRomanization(t *testing.T) {
	c := NewMetadataCleaner("Latin")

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
	c := NewMetadataCleaner("Latin")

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
	c := NewMetadataCleaner("Latin")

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
	c := NewMetadataCleaner("Latin")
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
