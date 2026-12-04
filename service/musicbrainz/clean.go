package musicbrainz

import (
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dlclark/regexp2"
)

const regexpMatchTimeout = 100 * time.Millisecond

var symbols = "1234567890!@#$%^&*()-=_+[]{};\"|;'\\<>?/.,~`"

var (
	artistTopicSuffixRegexp     = regexp.MustCompile(`(?i)\s+[-–—]\s+topic$`)
	nonRomanizationSuffixRegexp = regexp.MustCompile(`(?i)\b(cover|official\s+audio|audio|lyrics?|lyric\s+video|mv)\b`)
	yearGuffRegexp              = regexp.MustCompile(`(20[0-9]{2}|19[0-9]{2})`)
)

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

var releaseGuffParenWords = slices.Concat(guffParenWords, []string{
	"anniversary", "collectors", "collector", "complete", "deluxe", "disc",
	"edition", "expanded", "reissue", "special", "super",
})

func init() {
	sortByLenDesc := func(words []string) {
		slices.SortFunc(words, func(a, b string) int {
			if len(b) != len(a) {
				return len(b) - len(a)
			}
			return strings.Compare(a, b)
		})
	}
	guffParenWords = slices.Clone(guffParenWords)
	releaseGuffParenWords = slices.Clone(releaseGuffParenWords)
	sortByLenDesc(guffParenWords)
	sortByLenDesc(releaseGuffParenWords)
}

type MetadataCleaner struct {
	recordingExpressions []*regexp2.Regexp
	releaseExpressions   []*regexp2.Regexp
	artistExpressions    []*regexp2.Regexp
}

func compileTimedRegexp2(pattern string) *regexp2.Regexp {
	re := regexp2.MustCompile(pattern, 0)
	re.MatchTimeout = regexpMatchTimeout
	return re
}

func NewMetadataCleaner() *MetadataCleaner {
	enclosedPatterns := []string{
		`(?<title>.+?)\s+(?<enclosed>\(.+\)|\[.+\]|\{.+\}|\<.+\>)$`,
		`(?<title>.+?)\s*(?<enclosed>（.+）|【.+】)$`,
	}

	recordingPatterns := append(slices.Clone(enclosedPatterns),
		`(?<title>.+?)\s+?(?<feat>[\[\(]?(?:feat(?:uring)?|ft)\b\.?)\s*?(?<artists>.+)\s*`,
		`(?<title>.+?)\s+?(?<feat>[\(\[]with\s+[^)\]]+[\)\]])$`,
		`(?<title>.+?)(?:\s+?[\u2010\u2012\u2013\u2014~/-])(?![^(]*\))(?<dash>.*)`,
		`(?<title>.+?)\s+[+＋]\s+(?<collab>.+)$`,
	)

	artistPatterns := []string{
		`(?<title>.+?)(?:\s*?,)(?<comma>.*)`,
		`(?<title>.+?)(?:\s+?(&|with))(?<dash>.*)`,
	}

	compileAll := func(patterns []string) []*regexp2.Regexp {
		out := make([]*regexp2.Regexp, 0, len(patterns))
		for _, p := range patterns {
			out = append(out, compileTimedRegexp2(`(?i)`+p))
		}
		return out
	}

	return &MetadataCleaner{
		recordingExpressions: compileAll(recordingPatterns),
		releaseExpressions:   compileAll(enclosedPatterns),
		artistExpressions:    compileAll(artistPatterns),
	}
}

func classifyScriptLetters(s string) (hasLatin, hasNonLatin bool) {
	for _, r := range s {
		if unicode.Is(unicode.Latin, r) {
			hasLatin = true
		} else if unicode.IsLetter(r) {
			hasNonLatin = true
		}
		if hasLatin && hasNonLatin {
			return hasLatin, hasNonLatin
		}
	}
	return hasLatin, hasNonLatin
}

func isWordBoundaryAt(s string, idx, matchLen int) bool {
	if idx > 0 {
		prev, _ := utf8.DecodeLastRuneInString(s[:idx])
		if unicode.IsLetter(prev) {
			return false
		}
	}
	afterIdx := idx + matchLen
	if afterIdx < len(s) {
		next, _ := utf8.DecodeRuneInString(s[afterIdx:])
		if unicode.IsLetter(next) {
			return false
		}
	}
	return true
}

func nextWordBoundary(s, word string, pos int) int {
	for pos <= len(s)-len(word) {
		rel := strings.Index(s[pos:], word)
		if rel < 0 {
			return -1
		}
		idx := pos + rel
		if isWordBoundaryAt(s, idx, len(word)) {
			return idx
		}
		_, step := utf8.DecodeRuneInString(s[idx:])
		if step <= 0 {
			step = 1
		}
		pos = idx + step
	}
	return -1
}

func removeWordBounded(s string, words []string) string {
	for _, w := range words {
		if w == "" || len(w) > len(s) {
			continue
		}
		var out strings.Builder
		last := 0
		for pos := 0; ; {
			idx := nextWordBoundary(s, w, pos)
			if idx < 0 {
				break
			}
			if out.Cap() == 0 {
				out.Grow(len(s))
			}
			out.WriteString(s[last:idx])
			last = idx + len(w)
			pos = last
		}
		if last > 0 {
			out.WriteString(s[last:])
			s = out.String()
		}
	}
	return s
}

func (mc *MetadataCleaner) IsParenTextLikelyGuff(parenText string) bool {
	return mc.isLikelyGuffWithWords(parenText, guffParenWords)
}

func (mc *MetadataCleaner) isLikelyGuffWithWords(parenText string, words []string) bool {
	pt := strings.ReplaceAll(strings.ToLower(parenText), "’", "'")
	beforeLen := utf8.RuneCountInString(pt)

	pt = removeWordBounded(pt, words)
	pt = yearGuffRegexp.ReplaceAllString(pt, "")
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

func splitLastDash(text string) (left, right string, ok bool) {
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
		return "", "", false
	}
	left = strings.TrimSpace(text[:bestIdx])
	right = strings.TrimSpace(text[bestIdx+bestLen:])
	if left == "" || right == "" {
		return "", "", false
	}
	return left, right, true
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

func (mc *MetadataCleaner) isLikelyLatinNonRomanization(s string) bool {
	if mc.IsParenTextLikelyGuff(s) {
		return true
	}
	norm := normalizeTitleForMatch(s)
	return unwantedVariantRegexp.MatchString(norm) ||
		liveWordRegexp.MatchString(norm) ||
		videoWordRegexp.MatchString(norm) ||
		nonRomanizationSuffixRegexp.MatchString(norm)
}

// StripTrailingRomanization strips a trailing " - <romanization>" suffix
// (such as YouTube Music's "<native> - <latin>") when the left side has
// non-Latin letters and the right side is pure Latin non-guff text.
func (mc *MetadataCleaner) StripTrailingRomanization(text string) (string, bool) {
	left, right, ok := splitLastDash(text)
	if !ok {
		return text, false
	}

	_, leftNonLatin := classifyScriptLetters(left)
	rightLatin, rightNonLatin := classifyScriptLetters(right)
	if !leftNonLatin || !rightLatin || rightNonLatin {
		return text, false
	}
	if mc.isLikelyLatinNonRomanization(right) {
		return text, false
	}
	return left, true
}

// StripArtistTopicSuffix removes trailing YouTube Music auto-generated
// channel suffixes such as " - Topic".
func (mc *MetadataCleaner) StripArtistTopicSuffix(text string) string {
	return strings.TrimSpace(artistTopicSuffixRegexp.ReplaceAllString(strings.TrimSpace(text), ""))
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
	_, leftNonLatin := classifyScriptLetters(left)
	insideLatin, insideNonLatin := classifyScriptLetters(inside)
	if !leftNonLatin || !insideLatin || insideNonLatin {
		return text, false
	}
	if mc.isLikelyLatinNonRomanization(inside) {
		return text, false
	}
	return left, true
}

// StripTrailingNonLatinParen strips a trailing non-Latin parenthetical subtitle
// (e.g. "Gangnam Style (강남스타일)" -> "Gangnam Style") when the left side is pure Latin.
func (mc *MetadataCleaner) StripTrailingNonLatinParen(text string) (string, bool) {
	text = strings.TrimSpace(text)
	if len(text) < 4 || !mc.ParenChecker(text) {
		return text, false
	}

	left, inside, ok := splitTrailingParenPair(text)
	if !ok {
		return text, false
	}
	leftLatin, leftNonLatin := classifyScriptLetters(left)
	insideLatin, insideNonLatin := classifyScriptLetters(inside)
	if !leftLatin || leftNonLatin || !insideNonLatin || insideLatin {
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
			leftLatin, leftNonLatin := classifyScriptLetters(left)
			_, insideNonLatin := classifyScriptLetters(inside)
			if leftLatin && !leftNonLatin && insideNonLatin && !mc.IsParenTextLikelyGuff(inside) {
				return inside, true
			}
		}
	}

	if left, right, ok := splitLastDash(trimmed); ok {
		leftLatin, leftNonLatin := classifyScriptLetters(left)
		_, rightNonLatin := classifyScriptLetters(right)
		if leftLatin && !leftNonLatin && rightNonLatin && !mc.IsParenTextLikelyGuff(right) {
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

func containsAnyWord(text string, words []string) bool {
	lower := strings.ReplaceAll(strings.ToLower(text), "’", "'")
	for _, w := range words {
		if w == "" || len(w) > len(lower) {
			continue
		}
		if nextWordBoundary(lower, w, 0) >= 0 {
			return true
		}
	}
	return false
}

func groupValue(match *regexp2.Match, name string) string {
	g := match.GroupByName(name)
	if g == nil {
		return ""
	}
	return strings.TrimSpace(g.String())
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
			match, err := expr.FindStringMatch(text)
			if err != nil || match == nil {
				continue
			}

			title := groupValue(match, "title")
			var next string
			if guffy := groupValue(match, "enclosed"); guffy != "" && !containsAnyWord(guffy, protectedRecordingVariantWords) && mc.IsParenTextLikelyGuff(guffy) {
				next = title
			} else if groupValue(match, "feat") != "" {
				next = title
			} else if dash := groupValue(match, "dash"); dash != "" && mc.IsParenTextLikelyGuff(dash) {
				next = title
			} else if collab := groupValue(match, "collab"); collab != "" && title != "" {
				_, titleNonLatin := classifyScriptLetters(title)
				_, collabNonLatin := classifyScriptLetters(collab)
				if titleNonLatin || collabNonLatin {
					next = title
				}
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

func (mc *MetadataCleaner) CleanRelease(text string) (string, bool) {
	text = strings.TrimSpace(text)
	if !mc.ParenChecker(text) {
		return text, false
	}

	var changed bool
	for {
		stripped := false
		for _, expr := range mc.releaseExpressions {
			match, err := expr.FindStringMatch(text)
			if err != nil || match == nil {
				continue
			}
			title := groupValue(match, "title")
			guffy := groupValue(match, "enclosed")
			if title != "" && guffy != "" && !containsAnyWord(guffy, releaseVariantGuardWords) && mc.isLikelyGuffWithWords(guffy, releaseGuffParenWords) {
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
		match, err := expr.FindStringMatch(text)
		if err != nil || match == nil {
			continue
		}
		title := groupValue(match, "title")
		firstRune, _ := utf8.DecodeRuneInString(title)
		if utf8.RuneCountInString(title) > 2 && unicode.IsLetter(firstRune) {
			text = title
			changed = true
			break
		}
	}

	return strings.TrimSpace(text), changed
}

// SplitBilingualArtist splits space-separated bilingual artist names formatted by
// streaming services (e.g. "宇宙人 Cosmos People" or "Cosmos People 宇宙人") into
// their non-Latin and Latin components when there is a single script transition.
func (mc *MetadataCleaner) SplitBilingualArtist(text string) (nonLatinPart, latinPart string, ok bool) {
	trimmed := strings.TrimSpace(mc.StripArtistTopicSuffix(text))
	if trimmed == "" || strings.ContainsAny(trimmed, ",;、/&+＋×") {
		return "", "", false
	}
	words := strings.Fields(trimmed)
	if len(words) < 2 {
		return "", "", false
	}

	type wordScript uint8
	const (
		scriptNeutral wordScript = iota
		scriptLatin
		scriptNonLatin
	)

	var transitions int
	var prevScript wordScript
	var firstRightIdx int
	var firstSide wordScript
	for i, w := range words {
		if w == "x" {
			return "", "", false
		}
		switch strings.TrimRight(strings.ToLower(w), ".") {
		case "feat", "ft", "featuring", "loves", "with", "and", "vs":
			return "", "", false
		}
		hasLatin, hasNonLatin := classifyScriptLetters(w)
		if hasLatin && hasNonLatin {
			return "", "", false
		}
		cur := scriptNeutral
		if hasLatin {
			cur = scriptLatin
		} else if hasNonLatin {
			cur = scriptNonLatin
		}
		if cur == scriptNeutral {
			return "", "", false
		}
		if prevScript == scriptNeutral {
			prevScript = cur
			firstSide = cur
		} else if cur != prevScript {
			transitions++
			if transitions > 1 {
				return "", "", false
			}
			prevScript = cur
			firstRightIdx = i
		}
	}

	if transitions != 1 {
		return "", "", false
	}

	left := strings.Join(words[:firstRightIdx], " ")
	right := strings.Join(words[firstRightIdx:], " ")
	if firstSide == scriptNonLatin {
		nonLatinPart, latinPart = left, right
	} else {
		latinPart, nonLatinPart = left, right
	}

	latinLetters := 0
	for _, r := range latinPart {
		if unicode.Is(unicode.Latin, r) {
			latinLetters++
		}
	}
	nonLatinLetters := 0
	for _, r := range nonLatinPart {
		if unicode.IsLetter(r) && !unicode.Is(unicode.Latin, r) {
			nonLatinLetters++
		}
	}
	// Require at least 3 Latin letters so short prefixes like "DJ 松永" are not split.
	if latinLetters < 3 || nonLatinLetters < 1 {
		return "", "", false
	}
	return nonLatinPart, latinPart, true
}
