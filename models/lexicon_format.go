package models

import (
	"net/url"
	"strings"
)

const mbidURIPrefix = "mbid:"

var serviceDomainAliases = map[string]string{
	"apple":        "music.apple.com",
	"applemusic":   "music.apple.com",
	"lastfm":       "last.fm",
	"listenbrainz": "listenbrainz.org",
	"spotify":      "spotify.com",
}

func FormatMBIDURI(id *string) *string {
	if id == nil {
		return nil
	}

	trimmed := strings.TrimSpace(*id)
	if trimmed == "" {
		return nil
	}

	if strings.HasPrefix(strings.ToLower(trimmed), mbidURIPrefix) {
		trimmed = strings.TrimSpace(trimmed[len(mbidURIPrefix):])
		if trimmed == "" {
			return nil
		}
	}

	formatted := mbidURIPrefix + trimmed
	return &formatted
}

func FormatMusicServiceURI(service string) *string {
	trimmed := strings.TrimSpace(service)
	if trimmed == "" {
		return nil
	}

	normalized := strings.ToLower(trimmed)
	if alias, ok := serviceDomainAliases[normalized]; ok {
		normalized = alias
	}

	raw := normalized
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}

	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" {
		return nil
	}

	uri := "https://" + parsed.Hostname()
	return &uri
}

// FormatOriginURI returns uri when it is a syntactically valid URI. Internal
// track identity hashes are not publishable origin URIs and are omitted.
func FormatOriginURI(uriValue string) *string {
	trimmed := strings.TrimSpace(uriValue)
	if trimmed == "" {
		return nil
	}

	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme == "" {
		return nil
	}

	return &trimmed
}
