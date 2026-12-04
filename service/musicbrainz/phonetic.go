package musicbrainz

import (
	"strings"
	"sync"
	"unicode"

	"github.com/ikawaha/kagome-dict/ipa"
	"github.com/ikawaha/kagome/v2/tokenizer"
	"github.com/mozillazg/go-pinyin"
	"github.com/teal-fm/piper/models"
	"golang.org/x/text/unicode/norm"
)

var (
	jpTokenizerOnce sync.Once
	jpTokenizer     *tokenizer.Tokenizer
	jpTokenizerErr  error
)

func getJPTokenizer() (*tokenizer.Tokenizer, error) {
	jpTokenizerOnce.Do(func() {
		jpTokenizer, jpTokenizerErr = tokenizer.New(ipa.Dict(), tokenizer.OmitBosEos())
	})
	return jpTokenizer, jpTokenizerErr
}

func isMostlyLatin(s string) bool {
	hasLatin := false
	for _, r := range s {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) ||
			unicode.Is(unicode.Hangul, r) || unicode.Is(unicode.Cyrillic, r) {
			return false
		}
		if unicode.Is(unicode.Latin, r) {
			hasLatin = true
		}
	}
	return hasLatin
}

func hasCJK(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) {
			return true
		}
	}
	return false
}

func hasHangul(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Hangul, r) {
			return true
		}
	}
	return false
}

func hasCyrillic(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Cyrillic, r) {
			return true
		}
	}
	return false
}

func hasPhoneticNonLatin(s string) bool {
	return hasCJK(s) || hasHangul(s) || hasCyrillic(s)
}

var (
	hangulLeads  = [19]string{"g", "kk", "n", "d", "tt", "r", "m", "b", "pp", "s", "ss", "", "j", "jj", "ch", "k", "t", "p", "h"}
	hangulVowels = [21]string{"a", "ae", "ya", "yae", "eo", "e", "yeo", "ye", "o", "wa", "wae", "oe", "yo", "u", "wo", "we", "wi", "yu", "eu", "ui", "i"}
	hangulTails  = [28]string{"", "k", "k", "k", "n", "n", "n", "t", "l", "k", "m", "p", "l", "l", "p", "l", "m", "p", "p", "t", "t", "ng", "t", "t", "k", "t", "p", "t"}
)

func hangulToRomaja(s string) string {
	var b strings.Builder
	b.Grow(len(s) * 2)
	for _, r := range s {
		if r >= 0xAC00 && r <= 0xD7A3 {
			idx := int(r - 0xAC00)
			lead := idx / 588
			vowel := (idx % 588) / 28
			tail := idx % 28
			b.WriteString(hangulLeads[lead])
			b.WriteString(hangulVowels[vowel])
			b.WriteString(hangulTails[tail])
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

var cyrillicMap = map[rune]string{
	'а': "a", 'б': "b", 'в': "v", 'г': "g", 'д': "d",
	'е': "e", 'ё': "yo", 'ж': "zh", 'з': "z", 'и': "i",
	'й': "y", 'к': "k", 'л': "l", 'м': "m", 'н': "n",
	'о': "o", 'п': "p", 'р': "r", 'с': "s", 'т': "t",
	'у': "u", 'ф': "f", 'х': "kh", 'ц': "ts", 'ч': "ch",
	'ш': "sh", 'щ': "shch", 'ъ': "", 'ы': "y", 'ь': "",
	'э': "e", 'ю': "yu", 'я': "ya",
	'є': "ye", 'і': "i", 'ї': "yi", 'ґ': "g", 'ў': "u",
}

func cyrillicToLatin(s string) string {
	var b strings.Builder
	b.Grow(len(s) * 2)
	for _, r := range s {
		if mapped, ok := cyrillicMap[unicode.ToLower(r)]; ok {
			b.WriteString(mapped)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func hasKana(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) {
			return true
		}
	}
	return false
}

var kanaDigraphs = map[string]string{
	"キャ": "kya", "キュ": "kyu", "キョ": "kyo",
	"ギャ": "gya", "ギュ": "gyu", "ギョ": "gyo",
	"シャ": "sha", "シュ": "shu", "シェ": "she", "ショ": "sho",
	"ジャ": "ja", "ジュ": "ju", "ジェ": "je", "ジョ": "jo",
	"チャ": "cha", "チュ": "chu", "チェ": "che", "チョ": "cho",
	"ヂャ": "ja", "ヂュ": "ju", "ヂョ": "jo",
	"ニャ": "nya", "ニュ": "nyu", "ニョ": "nyo",
	"ヒャ": "hya", "ヒュ": "hyu", "ヒョ": "hyo",
	"ビャ": "bya", "ビュ": "byu", "ビョ": "byo",
	"ピャ": "pya", "ピュ": "pyu", "ピョ": "pyo",
	"ミャ": "mya", "ミュ": "myu", "ミョ": "myo",
	"リャ": "rya", "リュ": "ryu", "リョ": "ryo",
	"ファ": "fa", "フィ": "fi", "フェ": "fe", "フォ": "fo", "フュ": "fyu",
	"ティ": "ti", "ディ": "di", "トゥ": "tu", "ドゥ": "du", "デュ": "dyu",
	"ウィ": "wi", "ウェ": "we", "ウォ": "wo",
	"ヴァ": "va", "ヴィ": "vi", "ヴェ": "ve", "ヴォ": "vo",
	"ツァ": "tsa", "ツィ": "tsi", "ツェ": "tse", "ツォ": "tso",
}

var kanaMonographs = map[rune]string{
	'ア': "a", 'イ': "i", 'ウ': "u", 'エ': "e", 'オ': "o",
	'ァ': "a", 'ィ': "i", 'ゥ': "u", 'ェ': "e", 'ォ': "o",
	'カ': "ka", 'キ': "ki", 'ク': "ku", 'ケ': "ke", 'コ': "ko",
	'ガ': "ga", 'ギ': "gi", 'グ': "gu", 'ゲ': "ge", 'ゴ': "go",
	'サ': "sa", 'シ': "shi", 'ス': "su", 'セ': "se", 'ソ': "so",
	'ザ': "za", 'ジ': "ji", 'ズ': "zu", 'ゼ': "ze", 'ゾ': "zo",
	'タ': "ta", 'チ': "chi", 'ツ': "tsu", 'テ': "te", 'ト': "to",
	'ダ': "da", 'ヂ': "ji", 'ヅ': "zu", 'デ': "de", 'ド': "do",
	'ナ': "na", 'ニ': "ni", 'ヌ': "nu", 'ネ': "ne", 'ノ': "no",
	'ハ': "ha", 'ヒ': "hi", 'フ': "fu", 'ヘ': "he", 'ホ': "ho",
	'バ': "ba", 'ビ': "bi", 'ブ': "bu", 'ベ': "be", 'ボ': "bo",
	'パ': "pa", 'ピ': "pi", 'プ': "pu", 'ペ': "pe", 'ポ': "po",
	'マ': "ma", 'ミ': "mi", 'ム': "mu", 'メ': "me", 'モ': "mo",
	'ヤ': "ya", 'ユ': "yu", 'ヨ': "yo",
	'ャ': "ya", 'ュ': "yu", 'ョ': "yo",
	'ラ': "ra", 'リ': "ri", 'ル': "ru", 'レ': "re", 'ロ': "ro",
	'ワ': "wa", 'ヰ': "wi", 'ヱ': "we", 'ヲ': "o", 'ン': "n",
	'ヴ': "vu", 'ヵ': "ka", 'ヶ': "ke",
}

func toKatakanaRune(r rune) rune {
	if r >= 0x3041 && r <= 0x3096 {
		return r + 0x60
	}
	return r
}

func isConsonantForSokuon(b byte) bool {
	return b >= 'b' && b <= 'z' && b != 'e' && b != 'i' && b != 'o' && b != 'u' && b != 'n'
}

func isASCIIVowel(b byte) bool {
	return b == 'a' || b == 'e' || b == 'i' || b == 'o' || b == 'u'
}

func kanaToRomaji(s string) string {
	runes := []rune(s)
	for i, r := range runes {
		runes[i] = toKatakanaRune(r)
	}

	var b strings.Builder
	b.Grow(len(s) * 2)
	pendingSokuon := false

	writeSyllable := func(syl string) {
		if pendingSokuon && len(syl) > 0 {
			if strings.HasPrefix(syl, "ch") {
				b.WriteByte('t')
			} else if isConsonantForSokuon(syl[0]) {
				b.WriteByte(syl[0])
			}
		}
		pendingSokuon = false
		b.WriteString(syl)
	}

	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == 'ッ' {
			pendingSokuon = true
			continue
		}
		if r == 'ー' {
			pendingSokuon = false
			if out := b.String(); len(out) > 0 && isASCIIVowel(out[len(out)-1]) {
				b.WriteByte(out[len(out)-1])
			}
			continue
		}
		if i+1 < len(runes) {
			if syl, ok := kanaDigraphs[string(runes[i:i+2])]; ok {
				writeSyllable(syl)
				i++
				continue
			}
		}
		if syl, ok := kanaMonographs[r]; ok {
			writeSyllable(syl)
			continue
		}
		pendingSokuon = false
		b.WriteRune(r)
	}

	return b.String()
}

func japaneseToRomaji(s string) string {
	tok, err := getJPTokenizer()
	if err != nil || tok == nil {
		return kanaToRomaji(s)
	}
	tokens := tok.Tokenize(s)
	parts := make([]string, 0, len(tokens))
	for _, t := range tokens {
		kana, ok := t.Pronunciation()
		if !ok || kana == "" || kana == "*" {
			kana, ok = t.Reading()
		}
		if !ok || kana == "" || kana == "*" {
			kana = t.Surface
		}
		rom := strings.TrimSpace(kanaToRomaji(kana))
		if rom != "" {
			parts = append(parts, rom)
		}
	}
	return strings.Join(parts, " ")
}

func chineseToPinyin(s string) string {
	args := pinyin.NewArgs()
	args.Style = pinyin.Normal
	args.Fallback = func(r rune, _ pinyin.Args) []string {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '×' {
			return []string{string(r)}
		}
		return nil
	}
	syllables := pinyin.LazyPinyin(s, args)
	return strings.Join(syllables, " ")
}

func cleanLatinChars(s string, foldPhonetic bool) string {
	decomposed := norm.NFD.String(s)
	var raw strings.Builder
	raw.Grow(len(decomposed))
	for _, r := range decomposed {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		switch {
		case r == '×':
			raw.WriteByte('x')
		case r >= 0xFF01 && r <= 0xFF5E:
			r -= 0xFEE0
			fallthrough
		default:
			if r >= 'A' && r <= 'Z' {
				r += 'a' - 'A'
			}
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
				if foldPhonetic && r == 'l' {
					r = 'r'
				}
				raw.WriteRune(r)
			}
		}
	}

	if !foldPhonetic {
		return raw.String()
	}

	str := strings.ReplaceAll(raw.String(), "ou", "o")
	var out strings.Builder
	out.Grow(len(str))
	var prev byte
	for i := 0; i < len(str); i++ {
		c := str[i]
		if isASCIIVowel(c) && c == prev {
			continue
		}
		out.WriteByte(c)
		prev = c
	}
	return out.String()
}

func normalizeLatinStrict(s string) string {
	return cleanLatinChars(s, false)
}

func normalizePhonetic(s string) string {
	return cleanLatinChars(s, true)
}

func extractDigits(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func levenshtein(a, b string) int {
	if len(a) == 0 {
		return len(b)
	}
	if len(b) == 0 {
		return len(a)
	}
	prev := make([]int, len(b)+1)
	curr := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		curr[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			del := prev[j] + 1
			ins := curr[j-1] + 1
			sub := prev[j-1] + cost
			curr[j] = min(del, ins, sub)
		}
		prev, curr = curr, prev
	}
	return prev[len(b)]
}

func phoneticSimilarity(a, b string) float64 {
	if a == "" || b == "" {
		return 0
	}
	if a == b {
		return 1
	}
	maxLen := max(len(a), len(b))
	return 1.0 - float64(levenshtein(a, b))/float64(maxLen)
}

type phoneticCandidate struct {
	phonetic string
	strict   string
}

func cleanTitleVariant(title string, cleaner *MetadataCleaner, isRelease bool) (string, bool) {
	if cleaner == nil {
		return title, false
	}
	if isRelease {
		return cleaner.CleanRelease(title)
	}
	return cleaner.CleanRecording(title)
}

func candidatePhoneticTitles(title string, cleaner *MetadataCleaner, isRelease bool) []phoneticCandidate {
	variants := []string{title}
	if cleaned, changed := cleanTitleVariant(title, cleaner, isRelease); changed && cleaned != "" {
		variants = append(variants, cleaned)
	}

	out := make([]phoneticCandidate, 0, len(variants)*3)
	for _, v := range variants {
		if norm := normalizePhonetic(v); norm != "" {
			out = append(out, phoneticCandidate{
				phonetic: norm,
				strict:   normalizeLatinStrict(v),
			})
		}
		if hasKana(v) {
			if norm := normalizePhonetic(japaneseToRomaji(v)); norm != "" {
				out = append(out, phoneticCandidate{phonetic: norm})
			}
		} else if hasCJK(v) {
			if norm := normalizePhonetic(chineseToPinyin(v)); norm != "" {
				out = append(out, phoneticCandidate{phonetic: norm})
			}
			if norm := normalizePhonetic(japaneseToRomaji(v)); norm != "" {
				out = append(out, phoneticCandidate{phonetic: norm})
			}
		}
		if hasHangul(v) {
			if norm := normalizePhonetic(hangulToRomaja(v)); norm != "" {
				out = append(out, phoneticCandidate{phonetic: norm})
			}
		}
		if hasCyrillic(v) {
			if norm := normalizePhonetic(cyrillicToLatin(v)); norm != "" {
				out = append(out, phoneticCandidate{phonetic: norm})
			}
		}
	}
	return out
}

type phoneticQuery struct {
	text         string
	strict       string
	nonLatinOnly bool
}

func buildPhoneticQueries(query string, cleaner *MetadataCleaner, isRelease bool) []phoneticQuery {
	queryNorm := normalizePhonetic(query)
	queryStrict := normalizeLatinStrict(query)
	cleanedQuery, _ := cleanTitleVariant(query, cleaner, isRelease)
	cleanedQueryNorm := normalizePhonetic(cleanedQuery)
	cleanedQueryStrict := normalizeLatinStrict(cleanedQuery)

	queries := make([]phoneticQuery, 0, 3)
	if len(queryNorm) >= 3 {
		queries = append(queries, phoneticQuery{text: queryNorm, strict: queryStrict})
	}
	if len(cleanedQueryNorm) >= 3 && (cleanedQueryNorm != queryNorm || cleanedQueryStrict != queryStrict) {
		queries = append(queries, phoneticQuery{text: cleanedQueryNorm, strict: cleanedQueryStrict})
	}
	if prefix, inner, ok := splitTrailingParenPair(cleanedQuery); ok {
		if !unwantedVariantRegexp.MatchString(normalizeTitleForMatch(inner)) {
			if prefixNorm := normalizePhonetic(prefix); len(prefixNorm) >= 4 &&
				prefixNorm != queryNorm && prefixNorm != cleanedQueryNorm {
				queries = append(queries, phoneticQuery{
					text:         prefixNorm,
					strict:       normalizeLatinStrict(prefix),
					nonLatinOnly: true,
				})
			}
		}
	}
	return queries
}

func scorePhoneticTitleMatch(queries []phoneticQuery, candidate string, cleaner *MetadataCleaner, isRelease bool) (sim float64, threshold float64) {
	candIsNonLatin := hasPhoneticNonLatin(candidate)
	candTitles := candidatePhoneticTitles(candidate, cleaner, isRelease)
	threshold = 0.78
	for _, q := range queries {
		if q.nonLatinOnly && !candIsNonLatin {
			continue
		}
		qDigits := extractDigits(q.text)
		qThresh := 0.78
		if len(q.text) < 5 {
			qThresh = 0.85
		}
		for _, ct := range candTitles {
			if qDigits != extractDigits(ct.phonetic) {
				continue
			}
			if !candIsNonLatin {
				if q.strict != "" && q.strict == ct.strict && 1.0 > sim {
					sim = 1.0
					threshold = 1.0
				}
				continue
			}
			s := phoneticSimilarity(q.text, ct.phonetic)
			if s >= qThresh && s > sim {
				sim = s
				threshold = qThresh
			}
		}
	}
	return sim, threshold
}

func matchTitlePhonetically(query, candidate string, cleaner *MetadataCleaner) float64 {
	queries := buildPhoneticQueries(query, cleaner, false)
	if len(queries) == 0 {
		return 0
	}
	sim, threshold := scorePhoneticTitleMatch(queries, candidate, cleaner, false)
	if sim < threshold {
		return 0
	}
	return sim
}

func matchReleasePhonetically(query, candidate string, cleaner *MetadataCleaner) float64 {
	queries := buildPhoneticQueries(query, cleaner, true)
	if len(queries) == 0 {
		return 0
	}
	sim, threshold := scorePhoneticTitleMatch(queries, candidate, cleaner, true)
	if sim < threshold {
		return 0
	}
	return sim
}

func matchRecordingPhonetically(recordings []Recording, track models.Track, cleaner *MetadataCleaner) *Recording {
	if len(recordings) == 0 {
		return nil
	}

	queries := buildPhoneticQueries(track.Name, cleaner, false)
	if len(queries) == 0 {
		return nil
	}

	inputNorm := normalizeTitleForMatch(track.Name)
	requestedVariants := unwantedVariantRegexp.FindAllString(inputNorm, -1)
	inputHasVideo := videoWordRegexp.MatchString(inputNorm)

	type scoredCandidate struct {
		idx      int
		sim      float64
		tieScore int
	}
	var candidates []scoredCandidate
	maxSim := 0.0

	for i := range recordings {
		r := &recordings[i]
		if r.Video && !inputHasVideo {
			continue
		}

		candNorm := normalizeTitleForMatch(r.Title)
		disambNorm := normalizeTitleForMatch(r.Disambiguation)
		if len(requestedVariants) == 0 && (unwantedVariantRegexp.MatchString(candNorm) || unwantedVariantRegexp.MatchString(disambNorm)) {
			continue
		}

		diff, hasDuration := durationDiffMs(track.DurationMs, int64(r.Length))
		if hasDuration && diff > 30000 {
			continue
		}

		sim, threshold := scorePhoneticTitleMatch(queries, r.Title, cleaner, false)
		if sim < threshold {
			continue
		}

		tieScore := 0
		for j := range r.Releases {
			if isOfficialAlbum(&r.Releases[j]) {
				tieScore += 20
				break
			}
		}
		if len(r.ISRCs) > 0 {
			tieScore += 10
		}
		if hasDuration {
			if diff <= 3000 {
				tieScore += 15
			} else if diff <= 10000 {
				tieScore += 5
			}
		}

		if sim > maxSim {
			maxSim = sim
		}
		candidates = append(candidates, scoredCandidate{idx: i, sim: sim, tieScore: tieScore})
	}

	if len(candidates) == 0 {
		return nil
	}

	best := candidates[0]
	found := false
	for _, c := range candidates {
		if c.sim < maxSim-0.02 {
			continue
		}
		if !found || c.tieScore > best.tieScore || (c.tieScore == best.tieScore && c.sim > best.sim) {
			best = c
			found = true
		}
	}

	res := recordings[best.idx]
	return &res
}
