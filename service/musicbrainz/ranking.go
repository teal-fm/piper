package musicbrainz

import (
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/teal-fm/piper/models"
)

var (
	unwantedVariantRegexp  = regexp.MustCompile(`(?i)\b(demo|live|instrumental|karaoke|music video|acoustic|remix|remixed|extended|rehearsal|rehearsals|radio edit|outtake|dj[\s\-‐–]?mix|drumless|sped[\s\-]?up|slowed|taylor'?s version|re-?recorded|rerecorded)\b`)
	untitledSubtitleRegexp = regexp.MustCompile(`(?i)^untitled(?:\s*#?\d+)?\s*\(([^)]+)\)$`)
	liveWordRegexp         = regexp.MustCompile(`(?i)\blive\b`)
	videoWordRegexp        = regexp.MustCompile(`(?i)\bvideo\b`)
)

var genericAlbumNames = map[string]struct{}{
	"greatest hits":   {},
	"best of":         {},
	"single":          {},
	"live":            {},
	"compilation":     {},
	"various artists": {},
	"untitled":        {},
	"ep":              {},
	"ost":             {},
	"soundtrack":      {},
	"demo":            {},
	"demos":           {},
	"b-sides":         {},
	"rarities":        {},
	"anthology":       {},
	"collection":      {},
	"essentials":      {},
	"remixes":         {},
	"hits":            {},
	"vol":             {},
	"volume":          {},
}

func isGenericAlbumName(album string) bool {
	norm := strings.ToLower(strings.TrimSpace(album))
	if norm == "" {
		return true
	}
	alnum := 0
	for _, r := range norm {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || (r > 127 && unicode.IsLetter(r)) {
			alnum++
		}
	}
	if alnum < 4 {
		return true
	}
	_, ok := genericAlbumNames[norm]
	return ok
}

// isOfficialAlbum checks if a release is an official album (not a compilation, EP, promo, etc.).
func isOfficialAlbum(r *Release) bool {
	if r.Status != "" && r.Status != "Official" {
		return false
	}
	if r.ReleaseGroup != nil {
		if r.ReleaseGroup.PrimaryType != "Album" {
			return false
		}
		if len(r.ReleaseGroup.SecondaryTypes) > 0 {
			return false
		}
	}
	return true
}

func normalizeTitleForMatch(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= 0xFF01 && r <= 0xFF5E:
			b.WriteRune(r - 0xFEE0)
		case r == '\u3000':
			b.WriteByte(' ')
		case r == '’' || r == '‘':
			b.WriteByte('\'')
		case r == '“' || r == '”':
			b.WriteByte('"')
		case r == '『':
			b.WriteRune('「')
		case r == '』':
			b.WriteRune('」')
		default:
			b.WriteRune(r)
		}
	}
	return strings.ToLower(strings.Join(strings.Fields(b.String()), " "))
}

var albumPunctReplacer = strings.NewReplacer(
	":", " ",
	"-", " ",
	"–", " ",
	"—", " ",
	"/", " ",
	".", " ",
	",", " ",
	"!", " ",
	"?", " ",
	"・", " ",
)

func foldAlbumPunctuation(s string) string {
	return strings.Join(strings.Fields(albumPunctReplacer.Replace(s)), " ")
}

type albumMatcher struct {
	expectedNorm  string
	targets       []string
	foldedTargets []string
	latinQueries  map[string][]phoneticQuery
	cleaner       *MetadataCleaner
	cache         map[string]bool
}

func newAlbumMatcher(album string, cleaner *MetadataCleaner) *albumMatcher {
	expectedNorm := normalizeTitleForMatch(album)
	cleaned := album
	if cleaner != nil {
		cleaned, _ = cleaner.CleanRelease(album)
	}
	cleanedNorm := normalizeTitleForMatch(cleaned)
	return newAlbumMatcherFromNorms(expectedNorm, cleanedNorm, cleaner)
}

func newAlbumMatcherFromNorms(expectedNorm, cleanedExpectedNorm string, cleaner *MetadataCleaner) *albumMatcher {
	m := &albumMatcher{
		expectedNorm: expectedNorm,
		cleaner:      cleaner,
		cache:        make(map[string]bool),
	}
	for _, t := range []string{expectedNorm, cleanedExpectedNorm} {
		if t == "" || slices.Contains(m.targets, t) {
			continue
		}
		m.targets = append(m.targets, t)
		m.foldedTargets = append(m.foldedTargets, foldAlbumPunctuation(t))
		if isMostlyLatin(t) {
			if q := buildPhoneticQueries(t, cleaner, true); len(q) > 0 {
				if m.latinQueries == nil {
					m.latinQueries = make(map[string][]phoneticQuery)
				}
				m.latinQueries[t] = q
			}
		}
	}
	return m
}

func (m *albumMatcher) matches(releaseTitle string) bool {
	if m == nil || len(m.targets) == 0 {
		return false
	}
	if cached, ok := m.cache[releaseTitle]; ok {
		return cached
	}
	res := m.matchesUncached(releaseTitle)
	m.cache[releaseTitle] = res
	return res
}

func (m *albumMatcher) matchesUncached(releaseTitle string) bool {
	relNorm := normalizeTitleForMatch(releaseTitle)
	if relNorm == "" {
		return false
	}
	cleanedRel := releaseTitle
	if m.cleaner != nil {
		cleanedRel, _ = m.cleaner.CleanRelease(releaseTitle)
	}
	cleanedRelNorm := normalizeTitleForMatch(cleanedRel)
	foldedRel := foldAlbumPunctuation(relNorm)
	foldedCleanedRel := foldAlbumPunctuation(cleanedRelNorm)

	relIsLatin := isMostlyLatin(releaseTitle)
	relIsNonLatin := hasPhoneticNonLatin(releaseTitle)

	for i, target := range m.targets {
		if relNorm == target || cleanedRelNorm == target {
			return true
		}
		if foldedTarget := m.foldedTargets[i]; foldedTarget != "" &&
			(foldedRel == foldedTarget || foldedCleanedRel == foldedTarget) {
			return true
		}
		if relIsNonLatin {
			if queries, ok := m.latinQueries[target]; ok {
				if sim, thresh := scorePhoneticTitleMatch(queries, releaseTitle, m.cleaner, true); sim >= thresh && sim >= 0.80 {
					return true
				}
			}
		} else if hasPhoneticNonLatin(target) && relIsLatin {
			if matchReleasePhonetically(releaseTitle, target, m.cleaner) >= 0.80 {
				return true
			}
		}
	}
	return false
}

func matchesExpectedAlbum(releaseTitle, expectedNorm, cleanedExpectedNorm string, cleaner *MetadataCleaner) bool {
	return newAlbumMatcherFromNorms(expectedNorm, cleanedExpectedNorm, cleaner).matchesUncached(releaseTitle)
}

func durationDiffMs(trackMs, lengthMs int64) (int64, bool) {
	if trackMs <= 0 || lengthMs <= 0 {
		return 0, false
	}
	diff := trackMs - lengthMs
	if diff < 0 {
		diff = -diff
	}
	return diff, true
}

var variantReplacer = strings.NewReplacer(
	"-", " ",
	"‐", " ",
	"–", " ",
	"'", "",
	"’", "",
)

func normalizeVariantToken(tok string) string {
	s := strings.Join(strings.Fields(variantReplacer.Replace(strings.ToLower(tok))), " ")
	switch s {
	case "remixed":
		return "remix"
	case "rehearsals":
		return "rehearsal"
	case "rerecorded", "re recorded":
		return "rerecorded"
	default:
		return s
	}
}

func extractNormalizedVariants(normTitle string) []string {
	raw := unwantedVariantRegexp.FindAllString(normTitle, -1)
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, tok := range raw {
		canon := normalizeVariantToken(tok)
		if canon != "" && !slices.Contains(out, canon) {
			out = append(out, canon)
		}
	}
	return out
}

func containsAllVariants(have, want []string) bool {
	for _, w := range want {
		if !slices.Contains(have, w) {
			return false
		}
	}
	return true
}

type recordingReleaseSummary struct {
	releaseMatchBonus         int
	hasOfficialAlbum          bool
	hasOfficialRelease        bool
	hasOfficialNonCompNonLive bool
	allBootlegOrLive          bool
	matchesAlbum              bool
}

func summarizeRecordingReleases(releases []Release, matcher *albumMatcher, inputHasLive bool) recordingReleaseSummary {
	summary := recordingReleaseSummary{
		allBootlegOrLive: len(releases) > 0,
	}
	for i := range releases {
		rel := &releases[i]
		officialAlbum := isOfficialAlbum(rel)
		if officialAlbum {
			summary.hasOfficialAlbum = true
		}
		if rel.Status == "Official" {
			summary.hasOfficialRelease = true
		}

		isBootlegOrPromo := rel.Status == "Bootleg" || rel.Status == "Promotion" || rel.Status == "Pseudo-Release"
		isCompilation := rel.ReleaseGroup != nil && (slices.Contains(rel.ReleaseGroup.SecondaryTypes, "Compilation") ||
			slices.Contains(rel.ReleaseGroup.SecondaryTypes, "DJ-mix") ||
			slices.Contains(rel.ReleaseGroup.SecondaryTypes, "Mixtape/Street"))
		isLiveByGroup := rel.ReleaseGroup != nil && (slices.Contains(rel.ReleaseGroup.SecondaryTypes, "Live") ||
			slices.Contains(rel.ReleaseGroup.SecondaryTypes, "DJ-mix") ||
			slices.Contains(rel.ReleaseGroup.SecondaryTypes, "Mixtape/Street"))
		isStudioAlbumGroup := rel.ReleaseGroup != nil && rel.ReleaseGroup.PrimaryType == "Album" && len(rel.ReleaseGroup.SecondaryTypes) == 0
		isLiveOrMix := isLiveByGroup || (!isStudioAlbumGroup && liveWordRegexp.MatchString(normalizeTitleForMatch(rel.Title)))

		if rel.Status != "Bootleg" && !isLiveByGroup {
			summary.allBootlegOrLive = false
		}
		if !isBootlegOrPromo && !isCompilation && !(isLiveOrMix && !inputHasLive) {
			summary.hasOfficialNonCompNonLive = true
		}

		if matcher != nil && matcher.matches(rel.Title) {
			summary.matchesAlbum = true
			if officialAlbum && summary.releaseMatchBonus < 25 {
				summary.releaseMatchBonus = 25
			} else if summary.releaseMatchBonus < 15 {
				summary.releaseMatchBonus = 15
			}
		}
	}
	return summary
}

func scoreRecordingCandidate(r *Recording, inputNorm, cleanedInputNorm string, inputArtists, requestedVariants []string, inputHasLive, inputHasVideo bool, trackDurationMs int64, matcher *albumMatcher) (int, bool) {
	candNorm := normalizeTitleForMatch(r.Title)
	exactTitleMatch := candNorm != "" && (candNorm == inputNorm || (cleanedInputNorm != "" && candNorm == cleanedInputNorm))

	minScore := 75
	if exactTitleMatch {
		minScore = 60
	}
	score := r.effectiveScore()
	if r.hasScoreField() && score < minScore {
		return 0, false
	}

	if exactTitleMatch {
		score += 30
	}

	if len(inputArtists) > 0 {
		for _, ac := range r.ArtistCredit {
			if slices.Contains(inputArtists, normalizeTitleForMatch(ac.Name)) ||
				slices.Contains(inputArtists, normalizeTitleForMatch(ac.Artist.Name)) {
				score += 15
				break
			}
		}
	}

	if r.Video && !inputHasVideo {
		score -= 40
	}

	disambNorm := normalizeTitleForMatch(r.Disambiguation)
	candVariants := extractNormalizedVariants(candNorm + " " + disambNorm)
	if len(requestedVariants) > 0 {
		if containsAllVariants(candVariants, requestedVariants) {
			score += 25
			if len(candVariants) > len(requestedVariants) {
				score -= 10
			}
		} else {
			score -= 15
		}
	} else if len(candVariants) > 0 {
		score -= 30
	}

	summary := summarizeRecordingReleases(r.Releases, matcher, inputHasLive)
	score += summary.releaseMatchBonus

	if summary.hasOfficialAlbum {
		score += 15
	} else if summary.hasOfficialRelease {
		score += 5
	} else if summary.allBootlegOrLive && !inputHasLive {
		score -= 45
	}

	if len(r.ISRCs) > 0 {
		score += 15
	}
	if len(r.Releases) >= 20 {
		score += 15
	} else if len(r.Releases) >= 5 {
		score += 10
	}

	if diff, ok := durationDiffMs(trackDurationMs, int64(r.Length)); ok {
		switch {
		case diff <= 3000:
			score += 20
		case diff <= 10000:
			score += 10
		case diff > 30000:
			score -= 25
		}
	}

	return score, true
}

func selectBestRecording(recordings []Recording, track models.Track, cleaner *MetadataCleaner) *Recording {
	if len(recordings) == 0 {
		return nil
	}

	inputNorm := normalizeTitleForMatch(track.Name)
	cleanedInput := track.Name
	if cleaner != nil {
		cleanedInput, _ = cleaner.CleanRecording(track.Name)
	}
	cleanedInputNorm := normalizeTitleForMatch(cleanedInput)

	matcher := newAlbumMatcher(track.Album, cleaner)
	requestedVariants := extractNormalizedVariants(inputNorm)
	inputHasLive := liveWordRegexp.MatchString(inputNorm)
	inputHasVideo := videoWordRegexp.MatchString(inputNorm)

	inputArtists := make([]string, 0, len(track.Artist)*2)
	for _, a := range track.Artist {
		for _, part := range strings.Split(a.Name, ",") {
			if norm := normalizeTitleForMatch(part); norm != "" && !slices.Contains(inputArtists, norm) {
				inputArtists = append(inputArtists, norm)
			}
		}
		if cleaner != nil {
			if ca, changed := cleaner.CleanArtist(a.Name); changed {
				if norm := normalizeTitleForMatch(ca); norm != "" && !slices.Contains(inputArtists, norm) {
					inputArtists = append(inputArtists, norm)
				}
			}
		}
	}

	bestIdx := -1
	bestScore := 0
	for i := range recordings {
		score, ok := scoreRecordingCandidate(&recordings[i], inputNorm, cleanedInputNorm, inputArtists, requestedVariants, inputHasLive, inputHasVideo, track.DurationMs, matcher)
		if !ok {
			continue
		}
		if bestIdx == -1 || score > bestScore {
			bestIdx = i
			bestScore = score
		}
	}

	if bestIdx == -1 {
		return nil
	}
	best := recordings[bestIdx]
	return &best
}

func isLowConfidenceRecording(r *Recording, track models.Track, cleaner *MetadataCleaner) bool {
	if r == nil {
		return false
	}

	inputNorm := normalizeTitleForMatch(track.Name)
	inputHasLive := liveWordRegexp.MatchString(inputNorm)
	inputHasVideo := videoWordRegexp.MatchString(inputNorm)
	requestedVariants := extractNormalizedVariants(inputNorm)

	if r.Video && !inputHasVideo {
		return true
	}
	if len(requestedVariants) == 0 && (len(extractNormalizedVariants(normalizeTitleForMatch(r.Title))) > 0 ||
		len(extractNormalizedVariants(normalizeTitleForMatch(r.Disambiguation))) > 0) {
		return true
	}
	if len(r.Releases) == 0 {
		return false
	}

	matcher := newAlbumMatcher(track.Album, cleaner)
	summary := summarizeRecordingReleases(r.Releases, matcher, inputHasLive)

	if !summary.hasOfficialNonCompNonLive && !summary.matchesAlbum {
		return true
	}
	if len(r.ISRCs) == 0 && matcher.expectedNorm != "" && !summary.matchesAlbum && !hasPhoneticNonLatin(r.Title) {
		return true
	}
	return false
}

// GetBestRelease selects the 'best' release from a list based on specific criteria.
// expectedAlbum is the album name we're looking for (e.g., from the user's listening data).
func (s *Service) GetBestRelease(releases []Release, trackTitle string, expectedAlbum string) *Release {
	if len(releases) == 0 {
		return nil
	}
	if len(releases) == 1 {
		r := releases[0]
		return &r
	}

	// Clone before sorting so concurrent HydrateTrack calls sharing cached
	// recordings never mutate the same backing slice.
	releases = slices.Clone(releases)

	sort.SliceStable(releases, func(i, j int) bool {
		dateA := releases[i].Date
		dateB := releases[j].Date
		validDateA := len(dateA) >= 4
		validDateB := len(dateB) >= 4

		if validDateA && !validDateB {
			return true
		}
		if !validDateA && validDateB {
			return false
		}
		if dateA != dateB {
			return dateA < dateB
		}
		if releases[i].Title != releases[j].Title {
			return releases[i].Title < releases[j].Title
		}
		return releases[i].ID < releases[j].ID
	})

	matcher := newAlbumMatcher(expectedAlbum, &s.cleaner)

	// 1. If we have an expected album name, prefer Official studio album, then
	// untagged album, then any Official release (e.g. Greatest Hits compilation).
	if len(matcher.targets) > 0 {
		for _, requireOfficialStatus := range []bool{true, false} {
			for i := range releases {
				release := &releases[i]
				if matcher.matches(release.Title) && isOfficialAlbum(release) &&
					(!requireOfficialStatus || release.Status == "Official") {
					return release
				}
			}
		}
		for i := range releases {
			release := &releases[i]
			if matcher.matches(release.Title) && release.Status == "Official" {
				return release
			}
		}
	}

	// 2. Oldest official album release where country is 'XW' or 'US' and title != trackTitle.
	for _, requireOfficialStatus := range []bool{true, false} {
		for i := range releases {
			release := &releases[i]
			if (release.Country == "XW" || release.Country == "US") && release.Title != trackTitle && isOfficialAlbum(release) &&
				(!requireOfficialStatus || release.Status == "Official") {
				return release
			}
		}
	}

	// 3. Oldest official album release where title != trackTitle.
	for _, requireOfficialStatus := range []bool{true, false} {
		for i := range releases {
			release := &releases[i]
			if release.Title != trackTitle && isOfficialAlbum(release) &&
				(!requireOfficialStatus || release.Status == "Official") {
				return release
			}
		}
	}

	// 4. Oldest official release (any type) where title != trackTitle.
	for i := range releases {
		release := &releases[i]
		if release.Title != trackTitle && release.Status == "Official" {
			return release
		}
	}

	// 5. Any release where title != trackTitle.
	for i := range releases {
		release := &releases[i]
		if release.Title != trackTitle {
			return release
		}
	}

	// 6. Oldest release overall.
	s.logger.Printf("Could not find a suitable release for '%s', picking oldest: '%s' (%s)", trackTitle, releases[0].Title, releases[0].ID)
	r := releases[0]
	return &r
}
