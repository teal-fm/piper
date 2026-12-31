package listenbrainz

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/teal-fm/piper/models"
)

const (
	feedMaxMessage = 1 << 20
	feedMinBackoff = time.Second
	feedMaxBackoff = 5 * time.Minute
	// Following an account is one small message. Spread them out so connecting
	// with a lot of accounts isn't a burst.
	feedFollowPause = 50 * time.Millisecond
)

// feedNews is what the feed has said since it was last collected.
type feedNews struct {
	connected bool
	// reconnected is set when the feed came up, so anything could have been missed.
	reconnected bool
	followed    []string
	// listened holds the usernames that have a new completed listen.
	listened []string
	// playing holds the latest playing-now listen for each username.
	playing map[string]*models.ListenBrainzPayload
}

// feed follows ListenBrainz accounts over the Socket.IO connection its website
// uses. One connection can follow any number of accounts.
//
// It is a hint, not a record: ListenBrainz drops notifications under load, and
// nothing is replayed after a disconnect. Collected news is kept per account, so
// a slow reader can't make it grow without bound.
type feed struct {
	url        string
	userAgent  string
	httpClient *http.Client
	logger     *log.Logger
	minBackoff time.Duration

	mu        sync.Mutex
	names     map[string]struct{}
	connected bool
	fresh     bool
	followed  []string
	listened  map[string]struct{}
	order     []string
	playing   map[string]*models.ListenBrainzPayload

	// news and namesChanged hold at most one pending signal each.
	news         chan struct{}
	namesChanged chan struct{}
}

func newFeed(url, userAgent string, httpClient *http.Client, logger *log.Logger) *feed {
	return &feed{
		url:          url,
		userAgent:    userAgent,
		httpClient:   httpClient,
		logger:       logger,
		minBackoff:   feedMinBackoff,
		names:        make(map[string]struct{}),
		listened:     make(map[string]struct{}),
		playing:      make(map[string]*models.ListenBrainzPayload),
		news:         make(chan struct{}, 1),
		namesChanged: make(chan struct{}, 1),
	}
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// follow sets the accounts to listen for. ListenBrainz has no way to stop
// following one, so news about accounts that were dropped is ignored instead.
func (f *feed) follow(names map[string]struct{}) {
	f.mu.Lock()
	f.names = names
	for name := range f.playing {
		if _, ok := names[name]; !ok {
			delete(f.playing, name)
		}
	}
	f.mu.Unlock()
	signal(f.namesChanged)
}

// collect returns everything since the last call.
func (f *feed) collect() feedNews {
	f.mu.Lock()
	defer f.mu.Unlock()
	news := feedNews{connected: f.connected, reconnected: f.fresh, followed: f.followed, listened: f.order, playing: f.playing}
	f.fresh = false
	f.followed = nil
	f.order = nil
	f.listened = make(map[string]struct{})
	f.playing = make(map[string]*models.ListenBrainzPayload)
	return news
}

// run stays connected until ctx is done.
func (f *feed) run(ctx context.Context) {
	backoff := f.minBackoff
	for ctx.Err() == nil {
		started := time.Now()
		err := f.connect(ctx)

		f.mu.Lock()
		wasConnected := f.connected
		f.connected = false
		f.mu.Unlock()
		signal(f.news)
		if ctx.Err() != nil {
			return
		}

		// Only a connection that lasted counts as recovered.
		if wasConnected && time.Since(started) > feedMaxBackoff {
			backoff = f.minBackoff
		}
		wait := backoff/2 + rand.N(backoff)
		f.logger.Printf("Live feed disconnected, trying again in %v: %v", wait.Round(time.Second), err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		backoff = min(backoff*2, feedMaxBackoff)
	}
}

// connect speaks just enough Engine.IO 4 and Socket.IO 5 to follow accounts.
// Each message starts with its packet type: 0 opens, 2 pings, 3 pongs and 4
// carries a Socket.IO packet, with a type of its own.
func (f *feed) connect(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	dialCtx, cancelDial := context.WithTimeout(ctx, 30*time.Second)
	defer cancelDial()
	conn, _, err := websocket.Dial(dialCtx, f.url+"?EIO=4&transport=websocket", &websocket.DialOptions{
		HTTPClient: f.httpClient,
		HTTPHeader: http.Header{"User-Agent": {f.userAgent}},
	})
	if err != nil {
		return err
	}
	defer conn.CloseNow()
	conn.SetReadLimit(feedMaxMessage)

	silence := 30 * time.Second
	for {
		readCtx, cancelRead := context.WithTimeout(ctx, silence)
		_, data, err := conn.Read(readCtx)
		cancelRead()
		if err != nil {
			return err
		}

		message := string(data)
		switch {
		case strings.HasPrefix(message, "0"):
			var open struct {
				PingInterval int `json:"pingInterval"`
				PingTimeout  int `json:"pingTimeout"`
			}
			if err := json.Unmarshal(data[1:], &open); err != nil {
				return fmt.Errorf("decoding handshake: %w", err)
			}
			// The server pings, so silence for longer than this means it's gone.
			if between := time.Duration(open.PingInterval+open.PingTimeout) * time.Millisecond; between > 0 {
				silence = between
			}
			if err := f.write(ctx, conn, "40"); err != nil {
				return err
			}
		case message == "2":
			if err := f.write(ctx, conn, "3"); err != nil {
				return err
			}
		case strings.HasPrefix(message, "40"):
			f.mu.Lock()
			f.connected, f.fresh = true, true
			f.mu.Unlock()
			go func() {
				if err := f.sendNames(ctx, conn); err != nil {
					cancel()
				}
			}()
			signal(f.news)
		case strings.HasPrefix(message, "42"):
			f.receive(data[2:])
		case strings.HasPrefix(message, "44"):
			return fmt.Errorf("refused: %.200s", message[2:])
		case strings.HasPrefix(message, "41"), message == "1":
			return errors.New("closed by ListenBrainz")
		}
	}
}

func (f *feed) write(ctx context.Context, conn *websocket.Conn, message string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return conn.Write(ctx, websocket.MessageText, []byte(message))
}

// sendNames follows every account, then each one that's linked later.
func (f *feed) sendNames(ctx context.Context, conn *websocket.Conn) error {
	sent := make(map[string]struct{})
	for {
		f.mu.Lock()
		names := f.names
		f.mu.Unlock()
		for name := range names {
			if _, ok := sent[name]; ok {
				continue
			}
			packet, err := json.Marshal([]any{"json", map[string]string{"user": name}})
			if err != nil {
				return err
			}
			if err := f.write(ctx, conn, "42"+string(packet)); err != nil {
				return err
			}
			sent[name] = struct{}{}
			// Catch up after subscribing. An earlier check can miss listens while
			// other usernames are still being sent.
			f.mu.Lock()
			f.followed = append(f.followed, name)
			f.mu.Unlock()
			signal(f.news)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(feedFollowPause):
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-f.namesChanged:
		}
	}
}

// receive notes one event. The listen inside is a JSON string, not an object.
func (f *feed) receive(packet []byte) {
	var event []json.RawMessage
	var name, body string
	if json.Unmarshal(packet, &event) != nil || len(event) < 2 ||
		json.Unmarshal(event[0], &name) != nil || json.Unmarshal(event[1], &body) != nil {
		return
	}
	var listen struct {
		UserName string `json:"user_name"`
		models.ListenBrainzPayload
	}
	if (name != "listen" && name != "playing_now") || json.Unmarshal([]byte(body), &listen) != nil {
		return
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.names[listen.UserName]; !ok {
		return
	}
	if name == "playing_now" {
		f.playing[listen.UserName] = &listen.ListenBrainzPayload
	} else if _, ok := f.listened[listen.UserName]; !ok {
		f.listened[listen.UserName] = struct{}{}
		f.order = append(f.order, listen.UserName)
	}
	signal(f.news)
}

// ValidateLiveURL accepts an empty URL, which leaves the live feed off.
func ValidateLiveURL(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "wss" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("ListenBrainz live URL must be a wss:// URL without credentials, query, or fragment")
	}
	return nil
}
