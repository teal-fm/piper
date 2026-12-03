package musicbrainz

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dlclark/regexp2"
)

var artistTopicSuffixRegexp = regexp.MustCompile(`(?i)\s+[-–—]\s+topic$`)

var symbols = "1234567890!@#$%^&*()-=_+[]{};\"|;'\\<>?/.,~`"

var guffParenWords = []string{
	"a cappella", "acoustic", "bonus", "censored", "clean", "club", "clubmix", "composition",
	"cut", "dance", "demo", "dialogue", "dirty", "edit", "excerpt", "explicit", "extended",
	"instrumental", "interlude", "intro", "karaoke", "live", "long", "main", "maxi", "megamix",
	"mix", "mono", "official", "orchestral", "original", "outro", "outtake", "outtakes", "piano",
	"quadraphonic", "radio", "rap", "re-edit", "reedit", "refix", "rehearsal", "reinterpreted",
	"released", "release", "remake", "remastered", "remaster", "master", "remix", "remixed",
	"remode", "reprise", "rework", "reworked", "rmx", "session", "short", "single", "skit",
	"stereo", "studio", "take", "takes", "tape", "track", "tryout", "uncensored", "unknown",
	"unplugged", "untitled", "version", "ver", "video", "vocal", "vs", "with", "without",
}

var releaseGuffParenWords = []string{
	"a cappella", "acoustic", "anniversary", "bonus", "censored", "clean", "clubmix", "club",
	"collectors", "collector", "complete", "composition", "cut", "dance", "deluxe", "demo",
	"dialogue", "dirty", "disc", "edition", "edit", "excerpt", "expanded", "explicit", "extended",
	"instrumental", "interlude", "intro", "karaoke", "live", "long", "main", "master", "maxi",
	"megamix", "mix", "mono", "official", "orchestral", "original", "outro", "outtakes", "outtake",
	"piano", "quadraphonic", "radio", "rap", "re-edit", "reedit", "refix", "rehearsal",
	"reinterpreted", "reissue", "released", "release", "remake", "remastered", "remaster",
	"remixed", "remix", "remode", "reprise", "reworked", "rework", "rmx", "session", "short",
	"single", "skit", "special", "stereo", "studio", "super", "takes", "take", "tape", "track",
	"tryout", "uncensored", "unknown", "unplugged", "untitled", "version", "ver", "video",
	"vocal", "vs", "without", "with",
}

type MetadataCleaner struct {
	recordingExpressions []*regexp2.Regexp
	releaseExpressions   []*regexp2.Regexp
	artistExpressions    []*regexp2.Regexp
	parenGuffExpr        *regexp2.Regexp
	preferredScript      string
}

func NewMetadataCleaner(preferredScript string) *MetadataCleaner {
	recordingPatterns := []string{
		`(?<title>.+?)\s+(?<enclosed>\(.+\)|\[.+\]|\{.+\}|\<.+\>)$`,
		`(?<title>.+?)\s*(?<enclosed>（.+）|【.+】)$`,
		`(?<title>.+?)\s+?(?<feat>[\[\(]?(?:feat(?:uring)?|ft)\b\.?)\s*?(?<artists>.+)\s*`,
		`(?<title>.+?)(?:\s+?[\u2010\u2012\u2013\u2014~/-])(?![^(]*\))(?<dash>.*)`,
		`(?<title>.+?)\s+[+＋]\s+(?<collab>.+)$`,
	}

	releasePatterns := []string{
		`(?<title>.+?)\s+(?<enclosed>\(.+\)|\[.+\]|\{.+\}|\<.+\>)$`,
		`(?<title>.+?)\s*(?<enclosed>（.+）|【.+】)$`,
	}

	artistPatterns := []string{
		`(?<title>.+?)(?:\s*?,)(?<comma>.*)`,
		`(?<title>.+?)(?:\s+?(&|with))(?<dash>.*)`,
	}

	compiledRecording := make([]*regexp2.Regexp, 0, len(recordingPatterns))
	for _, pattern := range recordingPatterns {
		compiledRecording = append(compiledRecording, regexp2.MustCompile(`(?i)`+pattern, 0))
	}

	compiledRelease := make([]*regexp2.Regexp, 0, len(releasePatterns))
	for _, pattern := range releasePatterns {
		compiledRelease = append(compiledRelease, regexp2.MustCompile(`(?i)`+pattern, 0))
	}

	compiledArtist := make([]*regexp2.Regexp, 0, len(artistPatterns))
	for _, pattern := range artistPatterns {
		compiledArtist = append(compiledArtist, regexp2.MustCompile(`(?i)`+pattern, 0))
	}

	return &MetadataCleaner{
		recordingExpressions: compiledRecording,
		releaseExpressions:   compiledRelease,
		artistExpressions:    compiledArtist,
		preferredScript:      preferredScript,
		parenGuffExpr:        regexp2.MustCompile(`(20[0-9]{2}|19[0-9]{2})`, 0),
	}
}

func (mc *MetadataCleaner) DropForeignChars(text string) string {
	var b strings.Builder
	b.Grow(len(text))

	hasForeign := false
	hasLetter := false

	for _, r := range text {
		if unicode.Is(unicode.Common, r) || mc.isPreferredScript(r) {
			b.WriteRune(r)
			if unicode.IsLetter(r) {
				hasLetter = true
			}
		} else {
			hasForeign = true
		}
	}

	cleaned := strings.TrimSpace(b.String())
	if hasForeign && len(cleaned) > 0 && hasLetter {
		return cleaned
	}
	return text
}

func (mc *MetadataCleaner) isPreferredScript(r rune) bool {
	switch mc.preferredScript {
	case "Latin":
		return unicode.Is(unicode.Latin, r)
	case "Han":
		return unicode.Is(unicode.Han, r)
	case "Cyrillic":
		return unicode.Is(unicode.Cyrillic, r)
	case "Devanagari":
		return unicode.Is(unicode.Devanagari, r)
	default:
		return false
	}
}

func (mc *MetadataCleaner) IsParenTextLikelyGuff(parenText string) bool {
	return mc.isLikelyGuffWithWords(parenText, guffParenWords)
}

func (mc *MetadataCleaner) isLikelyGuffWithWords(parenText string, words []string) bool {
	pt := strings.ToLower(parenText)
	beforeLen := utf8.RuneCountInString(pt)

	for _, guff := range words {
		pt = strings.ReplaceAll(pt, guff, "")
	}

	pt, _ = mc.parenGuffExpr.Replace(pt, "", -1, -1)
	afterLen := utf8.RuneCountInString(pt)
	replaced := beforeLen - afterLen

	chars := 0
	guffChars := replaced
	for _, ch := range pt {
		if strings.ContainsRune(symbols, ch) {
			guffChars++
		}
		if unicode.IsLetter(ch) {
			chars++
		}
	}

	return guffChars > chars
}

// StripTrailingRomanization strips a trailing " - <romanization>" suffix
// (such as YouTube Music's "<native> - <latin>") when the left side has
// non-Latin letters and the right side is pure Latin non-guff text.
func (mc *MetadataCleaner) StripTrailingRomanization(text string) (string, bool) {
	separators := []string{" - ", " – ", " — "}
	bestIdx := -1
	bestLen := 0
	for _, sep := range separators {
		if idx := strings.LastIndex(text, sep); idx > bestIdx {
			bestIdx = idx
			bestLen = len(sep)
		}
	}
	if bestIdx <= 0 {
		return text, false
	}

	left := strings.TrimSpace(text[:bestIdx])
	right := strings.TrimSpace(text[bestIdx+bestLen:])
	if left == "" || right == "" {
		return text, false
	}

	leftHasNonLatin := false
	for _, r := range left {
		if unicode.IsLetter(r) && !unicode.Is(unicode.Latin, r) {
			leftHasNonLatin = true
			break
		}
	}
	if !leftHasNonLatin {
		return text, false
	}

	rightHasLatin := isPureLatinLetters(right)
	if !rightHasLatin {
		return text, false
	}

	if mc.IsParenTextLikelyGuff(right) {
		return text, false
	}

	return left, true
}

func isPureLatinLetters(s string) bool {
	hasLatin := false
	for _, r := range s {
		if unicode.IsLetter(r) {
			if !unicode.Is(unicode.Latin, r) {
				return false
			}
			hasLatin = true
		}
	}
	return hasLatin
}

// StripArtistTopicSuffix removes trailing YouTube Music auto-generated
// channel suffixes such as " - Topic".
func (mc *MetadataCleaner) StripArtistTopicSuffix(text string) string {
	return strings.TrimSpace(artistTopicSuffixRegexp.ReplaceAllString(strings.TrimSpace(text), ""))
}

func splitTrailingParenPair(text string) (left, inside string, ok bool) {
	runes := []rune(strings.TrimSpace(text))
	if len(runes) < 3 {
		return "", "", false
	}
	closeCh := runes[len(runes)-1]
	var openCh rune
	switch closeCh {
	case ')':
		openCh = '('
	case ']':
		openCh = '['
	case '）':
		openCh = '（'
	case '】':
		openCh = '【'
	default:
		return "", "", false
	}

	depth := 0
	openIdx := -1
	for i := len(runes) - 1; i >= 0; i-- {
		if runes[i] == closeCh {
			depth++
		} else if runes[i] == openCh {
			depth--
			if depth == 0 {
				openIdx = i
				break
			}
		}
	}
	if openIdx <= 0 {
		return "", "", false
	}

	left = strings.TrimSpace(string(runes[:openIdx]))
	inside = strings.TrimSpace(string(runes[openIdx+1 : len(runes)-1]))
	if left == "" || inside == "" {
		return "", "", false
	}
	return left, inside, true
}

// StripTrailingLatinParen strips a trailing "(English Title)" or "[English Title]"
// suffix when the left side contains non-Latin letters and the enclosed text is
// pure Latin non-guff text (e.g. "봄날 (Spring Day)" -> "봄날").
func (mc *MetadataCleaner) StripTrailingLatinParen(text string) (string, bool) {
	text = strings.TrimSpace(text)
	if len(text) < 4 || !mc.ParenChecker(text) {
		return text, false
	}

	left, inside, ok := splitTrailingParenPair(text)
	if !ok {
		return text, false
	}
	if !containsNonLatin(left) || !isPureLatinLetters(inside) {
		return text, false
	}
	if mc.IsParenTextLikelyGuff(inside) {
		return text, false
	}
	return left, true
}

// ExtractTrailingNativeTitle extracts the non-Latin title from reversed dual-title
// strings like "Spring Day (봄날)", "Racing into the Night (夜に駆ける)", or
// "Yi Jian Mei - 一翦梅".
func (mc *MetadataCleaner) ExtractTrailingNativeTitle(text string) (string, bool) {
	trimmed := strings.TrimSpace(text)
	if trimmed != "" && mc.ParenChecker(trimmed) {
		if left, inside, ok := splitTrailingParenPair(trimmed); ok {
			if isPureLatinLetters(left) && containsNonLatin(inside) && !mc.IsParenTextLikelyGuff(inside) {
				return inside, true
			}
		}
	}

	separators := []string{" - ", " – ", " — "}
	bestIdx := -1
	bestLen := 0
	for _, sep := range separators {
		if idx := strings.LastIndex(trimmed, sep); idx > bestIdx {
			bestIdx = idx
			bestLen = len(sep)
		}
	}
	if bestIdx > 0 {
		left := strings.TrimSpace(trimmed[:bestIdx])
		right := strings.TrimSpace(trimmed[bestIdx+bestLen:])
		if left != "" && right != "" && isPureLatinLetters(left) && containsNonLatin(right) && !mc.IsParenTextLikelyGuff(right) {
			return right, true
		}
	}

	return text, false
}

func (mc *MetadataCleaner) ParenChecker(text string) bool {
	brackets := []struct {
		open, close rune
	}{
		{'(', ')'}, {'[', ']'}, {'{', '}'}, {'<', '>'}, {'（', '）'}, {'【', '】'},
	}
	for _, pair := range brackets {
		if strings.Count(text, string(pair.open)) != strings.Count(text, string(pair.close)) {
			return false
		}
	}
	return true
}

func containsNonLatin(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) && !unicode.Is(unicode.Latin, r) {
			return true
		}
	}
	return false
}

func (mc *MetadataCleaner) CleanRecording(text string) (string, bool) {
	text = strings.TrimSpace(text)

	if !mc.ParenChecker(text) {
		return text, false
	}

	var changed bool
	for {
		stripped := false
		for _, expr := range mc.recordingExpressions {
			match, _ := expr.FindStringMatch(text)
			if match == nil {
				continue
			}
			groups := make(map[string]string)
			for _, name := range expr.GetGroupNames() {
				groups[name] = strings.TrimSpace(match.GroupByName(name).String())
			}

			var next string
			if guffy := groups["enclosed"]; guffy != "" && !containsProtectedRecordingVariant(guffy) && mc.IsParenTextLikelyGuff(guffy) {
				next = groups["title"]
			} else if feat := groups["feat"]; feat != "" {
				next = groups["title"]
			} else if dash := groups["dash"]; dash != "" && mc.IsParenTextLikelyGuff(dash) {
				next = groups["title"]
			} else if collab := groups["collab"]; collab != "" && groups["title"] != "" &&
				(containsNonLatin(groups["title"]) || containsNonLatin(collab)) {
				next = groups["title"]
			}

			next = strings.TrimSpace(next)
			if next != "" && len(next) < len(text) {
				text = next
				changed = true
				stripped = true
				break
			}
		}
		if !stripped {
			break
		}
	}

	return strings.TrimSpace(text), changed
}

var releaseVariantGuardWords = []string{
	"drumless", "instrumental", "live", "acoustic", "remixed", "remix", "demo",
	"karaoke", "sped up", "sped-up", "slowed", "unplugged", "orchestral", "piano",
	"taylor's version", "re-recorded", "rerecorded",
}

var protectedRecordingVariantWords = []string{
	"taylor's version", "re-recorded", "rerecorded",
}

func containsAnyWord(text string, words []string) bool {
	lower := strings.ReplaceAll(strings.ToLower(text), "’", "'")
	for _, w := range words {
		if idx := strings.Index(lower, w); idx != -1 {
			beforeOK := idx == 0 || !unicode.IsLetter(rune(lower[idx-1]))
			afterIdx := idx + len(w)
			afterOK := afterIdx == len(lower) || !unicode.IsLetter(rune(lower[afterIdx]))
			if beforeOK && afterOK {
				return true
			}
		}
	}
	return false
}

func containsSubstantiveReleaseVariant(text string) bool {
	return containsAnyWord(text, releaseVariantGuardWords)
}

func containsProtectedRecordingVariant(text string) bool {
	return containsAnyWord(text, protectedRecordingVariantWords)
}

func (mc *MetadataCleaner) CleanRelease(text string) (string, bool) {
	text = strings.TrimSpace(text)

	if !mc.ParenChecker(text) {
		return text, false
	}

	var changed bool
	for {
		stripped := false
		for _, expr := range mc.releaseExpressions {
			match, _ := expr.FindStringMatch(text)
			if match == nil {
				continue
			}
			title := strings.TrimSpace(match.GroupByName("title").String())
			guffy := strings.TrimSpace(match.GroupByName("enclosed").String())
			if title != "" && guffy != "" && !containsSubstantiveReleaseVariant(guffy) && mc.isLikelyGuffWithWords(guffy, releaseGuffParenWords) {
				text = title
				changed = true
				stripped = true
				break
			}
		}
		if !stripped {
			break
		}
	}

	return strings.TrimSpace(text), changed
}

func (mc *MetadataCleaner) CleanArtist(text string) (string, bool) {
	original := strings.TrimSpace(text)
	text = mc.StripArtistTopicSuffix(original)
	changed := text != original

	if !mc.ParenChecker(text) {
		return text, changed
	}

	for _, expr := range mc.artistExpressions {
		match, _ := expr.FindStringMatch(text)
		if match != nil {
			groups := make(map[string]string)
			for _, name := range expr.GetGroupNames() {
				groups[name] = strings.TrimSpace(match.GroupByName(name).String())
			}

			title := groups["title"]
			firstRune, _ := utf8.DecodeRuneInString(title)
			if utf8.RuneCountInString(title) > 2 && unicode.IsLetter(firstRune) {
				text = title
				changed = true
				break
			}
		}
	}

	return strings.TrimSpace(text), changed
}
