package pages

// Helpers to load gohtml templates and render them
// forked and inspired from tangled's implementation
//https://tangled.org/@tangled.org/core/blob/master/appview/pages/pages.go

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"html/template"
	"io"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"github.com/spf13/viper"
	"github.com/teal-fm/piper/models"
)

//go:embed templates/* static/*
var Files embed.FS

// staticVersions fingerprints each embedded static file by its content.
var staticVersions = hashStatic()

func hashStatic() map[string]string {
	versions := map[string]string{}
	entries, err := fs.ReadDir(Files, "static")
	if err != nil {
		return versions
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		content, err := fs.ReadFile(Files, "static/"+entry.Name())
		if err != nil {
			continue
		}
		sum := sha256.Sum256(content)
		versions[entry.Name()] = hex.EncodeToString(sum[:])[:8]
	}
	return versions
}

// staticURL addresses an embedded asset by its content, so changing the file changes the URL.
func staticURL(name string) string {
	if version, ok := staticVersions[name]; ok {
		return "/static/" + name + "?v=" + version
	}
	return "/static/" + name
}

type Pages struct {
	cache       *TmplCache[string, *template.Template]
	templateDir string // Path to templates on disk for dev mode
	embedFS     fs.FS
}

func NewPages() *Pages {
	return &Pages{
		cache:   NewTmplCache[string, *template.Template](),
		embedFS: Files,
	}
}

func (p *Pages) fragmentPaths() ([]string, error) {
	var fragmentPaths []string
	err := fs.WalkDir(p.embedFS, "templates", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(path, ".gohtml") {
			return nil
		}
		fragmentPaths = append(fragmentPaths, path)
		return nil
	})
	if err != nil {
		return nil, err
	}

	return fragmentPaths, nil
}

func (p *Pages) pathToName(s string) string {
	return strings.TrimSuffix(strings.TrimPrefix(s, "templates/"), ".gohtml")
}

// reverse of pathToName
func (p *Pages) nameToPath(s string) string {
	return "templates/" + s + ".gohtml"
}

// parse without memoization
func (p *Pages) rawParse(stack ...string) (*template.Template, error) {
	paths, err := p.fragmentPaths()
	if err != nil {
		return nil, err
	}
	for _, s := range stack {
		paths = append(paths, p.nameToPath(s))
	}

	funcs := p.funcMap()
	top := stack[len(stack)-1]
	parsed, err := template.New(top).
		Funcs(funcs).
		ParseFS(p.embedFS, paths...)
	if err != nil {
		return nil, err
	}

	return parsed, nil
}

func (p *Pages) parse(stack ...string) (*template.Template, error) {
	key := strings.Join(stack, "|")

	if cached, exists := p.cache.Get(key); exists {
		return cached, nil
	}

	result, err := p.rawParse(stack...)
	if err != nil {
		return nil, err
	}

	p.cache.Set(key, result)
	return result, nil
}

func (p *Pages) funcMap() template.FuncMap {
	return template.FuncMap{
		"static": staticURL,
		"formatTime": func(t time.Time) string {
			if t.IsZero() {
				return "N/A"
			}
			return t.Format("Jan 02, 2006 15:04")
		},
		"formatDate": func(t time.Time) string {
			return t.Format("Jan 2, 2006")
		},
	}
}

func (p *Pages) parseBase(top string) (*template.Template, error) {
	stack := []string{
		"layouts/base",
		top,
	}
	return p.parse(stack...)
}

func (p *Pages) Static() http.Handler {

	sub, err := fs.Sub(Files, "static")
	if err != nil {
		panic(err)
	}

	return Cache(http.StripPrefix("/static/", http.FileServer(http.FS(sub))))
}

func Cache(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.Split(r.URL.Path, "?")[0]
		// We may want to change these, just took what tangled has and allows browser side caching
		if strings.HasSuffix(path, ".css") {
			// on day for css files
			w.Header().Set("Cache-Control", "public, max-age=86400")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		h.ServeHTTP(w, r)
	})
}

// Execute What loads and renders the HTML page/
func (p *Pages) Execute(name string, w io.Writer, params any) error {
	tpl, err := p.parseBase(name)
	if err != nil {
		return err
	}

	return tpl.ExecuteTemplate(w, "layouts/base", params)
}

// Shared view/template params

type NavBar struct {
	IsLoggedIn           bool
	Breadcrumb           string
	Handle               string
	DisplayName          string
	AvatarURL            string
	SpotifyUsername      string
	LastFMUsername       string
	LastFMAvatarURL      string
	ListenBrainzUsername string
	SpotifyEnabled       bool
	LastFMEnabled        bool
	ListenBrainzEnabled  bool
	AppleMusicEnabled    bool
	// *Connected report whether this user has linked the service, as opposed to
	// *Enabled, which reports whether the server offers it at all.
	SpotifyConnected      bool
	LastFMConnected       bool
	ListenBrainzConnected bool
	AppleMusicConnected   bool
	// *NeedsReconnect report whether a linked service has stopped accepting the
	// user's sign-in. *LastPlay is the last play from a linked service that has
	// stopped working or been turned off, if there is one.
	SpotifyNeedsReconnect    bool
	SpotifyLastPlay          time.Time
	AppleMusicNeedsReconnect bool
	AppleMusicLastPlay       time.Time
}

// NewNavBar builds the shared nav params from the current user, which may be
// nil when logged out or when the lookup failed.
func NewNavBar(user *models.User, isLoggedIn bool) NavBar {
	nav := NavBar{
		IsLoggedIn:          isLoggedIn,
		SpotifyEnabled:      viper.GetBool("enable_spotify"),
		LastFMEnabled:       viper.GetBool("enable_lastfm"),
		ListenBrainzEnabled: viper.GetBool("enable_listenbrainz"),
		AppleMusicEnabled:   viper.GetBool("enable_applemusic"),
	}

	if user == nil {
		return nav
	}

	if user.Handle != nil {
		nav.Handle = *user.Handle
	}
	if user.DisplayName != nil {
		nav.DisplayName = *user.DisplayName
	}
	if user.AvatarURL != nil {
		nav.AvatarURL = *user.AvatarURL
	}
	if user.SpotifyID != nil && user.Username != nil {
		nav.SpotifyUsername = *user.Username
	}
	if user.LastFMUsername != nil && *user.LastFMUsername != "" {
		nav.LastFMUsername = *user.LastFMUsername
	}
	if user.LastFMAvatarURL != nil {
		nav.LastFMAvatarURL = *user.LastFMAvatarURL
	}
	if user.ListenBrainzUsername != nil {
		nav.ListenBrainzUsername = *user.ListenBrainzUsername
	}

	nav.SpotifyConnected = user.SpotifyID != nil
	nav.LastFMConnected = nav.LastFMUsername != ""
	nav.ListenBrainzConnected = nav.ListenBrainzUsername != ""
	nav.AppleMusicConnected = user.AppleMusicUserToken != nil
	nav.SpotifyNeedsReconnect = user.SpotifyNeedsReconnect()
	nav.AppleMusicNeedsReconnect = user.AppleMusicNeedsReconnect()

	return nav
}

// WithBreadcrumb adds a breadcrumb if we're on a subpage
func (n NavBar) WithBreadcrumb(name string) NavBar {
	n.Breadcrumb = name
	return n
}

// ServiceCard describes one music service tile on the home page.
type ServiceCard struct {
	Name      string
	Icon      string
	Enabled   bool
	Connected bool
	Account   string
	AvatarURL string
	LinkURL   string
	UnlinkURL string
	// NeedsReconnect is only ever set on a connected service.
	NeedsReconnect bool
	LastPlay       time.Time
	// Instead lists other ways to record plays. It is only ever set on a
	// connected service that the server no longer offers.
	Instead []ServiceLink
}

// ServiceLink points at the page that connects a service.
type ServiceLink struct {
	Name string
	URL  string
}

// Services are the available music services that we can scrobble
// from; Apple Music doesn't actually give us a username.
func (n NavBar) Services() []ServiceCard {
	cards := []ServiceCard{
		{
			Name:      "Spotify",
			Icon:      "spotify",
			Enabled:   n.SpotifyEnabled,
			Connected: n.SpotifyConnected,
			Account:   n.SpotifyUsername,
			LinkURL:   "/login/spotify",
			UnlinkURL: "/unlink-spotify",

			NeedsReconnect: n.SpotifyNeedsReconnect,
			LastPlay:       n.SpotifyLastPlay,
		},
		{
			Name:      "Last.fm",
			Icon:      "lastfm",
			Enabled:   n.LastFMEnabled,
			Connected: n.LastFMConnected,
			Account:   n.LastFMUsername,
			AvatarURL: n.LastFMAvatarURL,
			LinkURL:   "/link-lastfm",
			UnlinkURL: "/unlink-lastfm",
		},
		{
			Name:      "Apple Music",
			Icon:      "applemusic",
			Enabled:   n.AppleMusicEnabled,
			Connected: n.AppleMusicConnected,
			LinkURL:   "/link-applemusic",
			UnlinkURL: "/unlink-applemusic",

			NeedsReconnect: n.AppleMusicNeedsReconnect,
			LastPlay:       n.AppleMusicLastPlay,
		},
		{
			Name:      "ListenBrainz",
			Icon:      "listenbrainz",
			Enabled:   n.ListenBrainzEnabled,
			Connected: n.ListenBrainzConnected,
			Account:   n.ListenBrainzUsername,
			LinkURL:   "/link-listenbrainz",
			UnlinkURL: "/unlink-listenbrainz",
		},
	}

	instead := n.scrobblers()
	for i := range cards {
		if cards[i].Connected && !cards[i].Enabled {
			cards[i].Instead = instead
		}
	}
	return cards
}

// scrobblers are the services that can record plays from any music app and
// that the user could connect now. There are none once one is connected.
func (n NavBar) scrobblers() []ServiceLink {
	if n.LastFMEnabled && n.LastFMConnected || n.ListenBrainzEnabled && n.ListenBrainzConnected {
		return nil
	}
	var links []ServiceLink
	if n.LastFMEnabled {
		links = append(links, ServiceLink{Name: "Last.fm", URL: "/link-lastfm"})
	}
	if n.ListenBrainzEnabled {
		links = append(links, ServiceLink{Name: "ListenBrainz", URL: "/link-listenbrainz"})
	}
	return links
}
