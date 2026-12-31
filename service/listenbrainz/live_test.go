package listenbrainz

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/teal-fm/piper/db"
	"github.com/teal-fm/piper/models"
)

// fakeListenBrainz serves both the API and the live feed.
type fakeListenBrainz struct {
	*httptest.Server
	mu       sync.Mutex
	calls    map[string]int
	listens  map[string][]string
	playing  map[string]string
	followed map[string]bool
	conn     *websocket.Conn
	connects int
	pongs    int
	refuse   bool
	ping     bool
}

func listenJSON(name, track string, at int64, playing bool) string {
	when := fmt.Sprintf(`"listened_at":%d,"recording_msid":%q,`, at, track)
	if playing {
		when = `"playing_now":true,`
	}
	return fmt.Sprintf(`{%s"user_name":%q,"track_metadata":{"artist_name":"Artist","track_name":%q,"additional_info":{"duration_ms":60000}}}`, when, name, track)
}

func newFakeListenBrainz(t *testing.T) *fakeListenBrainz {
	f := &fakeListenBrainz{calls: map[string]int{}, listens: map[string][]string{}, playing: map[string]string{}, followed: map[string]bool{}, ping: true}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/socket.io/" {
			f.serveFeed(t, w, r)
			return
		}
		name, what, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/1/user/"), "/")
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls[name+" "+what]++
		items := f.listens[name]
		if what == "playing-now" {
			items = nil
			if f.playing[name] != "" {
				items = []string{f.playing[name]}
			}
		}
		fmt.Fprintf(w, `{"payload":{"count":%d,"listens":[%s]}}`, len(items), strings.Join(items, ","))
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeListenBrainz) serveFeed(t *testing.T, w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	refuse := f.refuse
	f.mu.Unlock()
	if refuse {
		http.Error(w, "down", http.StatusBadGateway)
		return
	}
	if q := r.URL.Query(); q.Get("EIO") != "4" || q.Get("transport") != "websocket" {
		t.Errorf("feed query = %q", r.URL.RawQuery)
	}
	if got := r.Header.Get("User-Agent"); got != "piper/test (test@example.com)" {
		t.Errorf("feed User-Agent = %q", got)
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	ctx := r.Context()
	conn.Write(ctx, websocket.MessageText, []byte(`0{"sid":"a","upgrades":[],"pingInterval":100,"pingTimeout":200}`))
	if _, data, err := conn.Read(ctx); err != nil || string(data) != "40" {
		t.Errorf("after the handshake got %q, %v", data, err)
		return
	}
	f.mu.Lock()
	f.conn, f.followed = conn, map[string]bool{}
	f.connects++
	f.mu.Unlock()
	conn.Write(ctx, websocket.MessageText, []byte(`40{"sid":"b"}`))

	pingCtx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		for pingCtx.Err() == nil {
			f.mu.Lock()
			ping := f.ping
			f.mu.Unlock()
			if ping {
				conn.Write(pingCtx, websocket.MessageText, []byte("2"))
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		f.mu.Lock()
		if string(data) == "3" {
			f.pongs++
		} else {
			var event []json.RawMessage
			var body struct{ User string }
			if json.Unmarshal(data[2:], &event) != nil || len(event) != 2 || string(event[0]) != `"json"` || json.Unmarshal(event[1], &body) != nil {
				t.Errorf("unexpected message %q", data)
			}
			f.followed[body.User] = true
		}
		f.mu.Unlock()
	}
}

func (f *fakeListenBrainz) emit(event, body string) {
	f.mu.Lock()
	conn := f.conn
	f.mu.Unlock()
	packet, _ := json.Marshal([]string{event, body})
	conn.Write(context.Background(), websocket.MessageText, append([]byte("42"), packet...))
}

func (f *fakeListenBrainz) count(call string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[call]
}

func (f *fakeListenBrainz) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func (f *fakeListenBrainz) follows(name string) func() bool {
	return func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.followed[name]
	}
}

type livePlaying struct {
	mu       sync.Mutex
	tracks   []string
	clears   int
	failures int
}

func (p *livePlaying) PublishPlayingNowWithCID(_ context.Context, _ int64, track *models.Track) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failures > 0 {
		p.failures--
		return "", fmt.Errorf("try again")
	}
	p.tracks = append(p.tracks, track.Name)
	return track.Name, nil
}

func (p *livePlaying) ClearPlayingNowIfCurrent(context.Context, int64, string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.clears++
	return nil
}

func (p *livePlaying) published() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Join(p.tracks, ",")
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting: %s", what)
}

func startLive(t *testing.T, database *db.DB, server *fakeListenBrainz, playing *livePlaying, change func(*liveTracker)) {
	t.Helper()
	startLiveEvery(t, 40*time.Millisecond, database, server, playing, change)
}

func startLiveEvery(t *testing.T, interval time.Duration, database *db.DB, server *fakeListenBrainz, playing *livePlaying, change func(*liveTracker)) {
	t.Helper()
	service := testService(database, server.Server, playing)
	f := newFeed("wss"+strings.TrimPrefix(server.URL, "https")+"/socket.io/", service.userAgent, server.Client(), service.logger)
	f.minBackoff = 20 * time.Millisecond
	tracker := newLiveTracker(service, f)
	if change != nil {
		change(tracker)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { tracker.run(ctx, interval); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
}

func saved(t *testing.T, database *db.DB, user *models.User, name string, at int64) bool {
	t.Helper()
	ok, err := database.HasTrackListen(user.ID, db.SourceListenBrainz, name, time.Unix(at, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

// settled waits until the first checks are over and the calls stop.
func settled(t *testing.T, server *fakeListenBrainz, name string) (listens, playing int) {
	t.Helper()
	eventually(t, name+" to be followed", server.follows(name))
	eventually(t, name+" to be checked", func() bool { return server.count(name+" listens") > 0 })
	time.Sleep(250 * time.Millisecond)
	return server.count(name + " listens"), server.count(name + " playing-now")
}

func TestLiveFeedReplacesPolling(t *testing.T) {
	database, server := testDatabase(t), newFakeListenBrainz(t)
	rob, amy := linkedUser(t, database, "rob", "a"), linkedUser(t, database, "Amy & co", "b")
	startLive(t, database, server, &livePlaying{}, nil)
	settled(t, server, "Amy & co")
	listens, playing := settled(t, server, "rob")

	time.Sleep(300 * time.Millisecond)
	if server.count("rob listens") != listens || server.count("rob playing-now") != playing {
		t.Error("still polling while the feed is up")
	}

	at := time.Now().Unix()
	server.set(func() { server.listens["rob"] = []string{listenJSON("rob", "One", at, false)} })
	server.emit("listen", listenJSON("rob", "One", at, false))
	eventually(t, "the listen to be saved", func() bool { return saved(t, database, rob, "One", at) })
	time.Sleep(100 * time.Millisecond)
	if got := server.count("rob listens"); got != listens+1 {
		t.Errorf("made %d requests for one listen, want 1", got-listens)
	}
	if server.count("rob playing-now") != playing || saved(t, database, amy, "One", at) {
		t.Error("a listen caused unrelated work")
	}
}

func TestLiveFeedPlayingNow(t *testing.T) {
	database, server, shown := testDatabase(t), newFakeListenBrainz(t), &livePlaying{}
	linkedUser(t, database, "rob", "a")
	startLive(t, database, server, shown, func(t *liveTracker) {
		t.playingGrace = 300*time.Millisecond - time.Minute // the songs last a minute
		t.retryInterval = 100 * time.Millisecond
	})
	_, asked := settled(t, server, "rob")

	server.set(func() { server.playing["rob"] = listenJSON("rob", "Two", 0, true) })
	server.emit("playing_now", listenJSON("rob", "One", 0, true))
	eventually(t, "the first song", func() bool { return shown.published() == "One" })
	server.emit("playing_now", listenJSON("rob", "Two", 0, true))
	eventually(t, "the second song", func() bool { return shown.published() == "One,Two" })
	if server.count("rob playing-now") != asked {
		t.Error("asked the API about a song the feed already described")
	}

	// It's still playing when it should have ended, so it's checked again.
	eventually(t, "a check after the song", func() bool { return server.count("rob playing-now") >= asked+2 })
	server.set(func() { delete(server.playing, "rob") })
	eventually(t, "the song to be cleared", func() bool { shown.mu.Lock(); defer shown.mu.Unlock(); return shown.clears == 1 })
	time.Sleep(50 * time.Millisecond)
	after := server.count("rob playing-now")
	time.Sleep(250 * time.Millisecond)
	if server.count("rob playing-now") != after {
		t.Error("still asking after the song was cleared")
	}
	if got := shown.published(); got != "One,Two" {
		t.Errorf("published %s", got)
	}
}

func TestLiveFeedRetriesPlayingNow(t *testing.T) {
	database, server, shown := testDatabase(t), newFakeListenBrainz(t), &livePlaying{}
	linkedUser(t, database, "rob", "a")
	startLive(t, database, server, shown, func(t *liveTracker) { t.retryInterval = 50 * time.Millisecond })
	settled(t, server, "rob")
	shown.mu.Lock()
	shown.failures = 2
	shown.mu.Unlock()
	server.set(func() { server.playing["rob"] = listenJSON("rob", "One", 0, true) })
	server.emit("playing_now", listenJSON("rob", "One", 0, true))
	eventually(t, "the retry", func() bool { return shown.published() == "One" })
}

func TestLiveFeedCatchesUpAfterReconnecting(t *testing.T) {
	database, server := testDatabase(t), newFakeListenBrainz(t)
	rob := linkedUser(t, database, "rob", "a")
	// Too slow for ordinary polling to be what finds it.
	startLiveEvery(t, time.Hour, database, server, &livePlaying{}, nil)
	settled(t, server, "rob")

	at := time.Now().Unix()
	server.set(func() {
		server.listens["rob"] = []string{listenJSON("rob", "Missed", at, false)}
		server.conn.CloseNow()
	})
	eventually(t, "the missed listen", func() bool { return saved(t, database, rob, "Missed", at) })
	eventually(t, "a second connection", func() bool { server.mu.Lock(); defer server.mu.Unlock(); return server.connects == 2 })
	eventually(t, "following again", server.follows("rob"))
}

func TestLiveFeedPollsWhileDown(t *testing.T) {
	database, server := testDatabase(t), newFakeListenBrainz(t)
	linkedUser(t, database, "rob", "a")
	server.refuse = true
	startLive(t, database, server, &livePlaying{}, nil)
	eventually(t, "polling", func() bool { return server.count("rob listens") >= 4 })
}

func TestLiveFeedNoticesSilence(t *testing.T) {
	database, server := testDatabase(t), newFakeListenBrainz(t)
	linkedUser(t, database, "rob", "a")
	startLive(t, database, server, &livePlaying{}, nil)
	settled(t, server, "rob")
	eventually(t, "pongs", func() bool {
		server.mu.Lock()
		defer server.mu.Unlock()
		return server.pongs > 2 && server.connects == 1
	})
	server.set(func() { server.ping = false })
	eventually(t, "a new connection", func() bool { server.mu.Lock(); defer server.mu.Unlock(); return server.connects > 1 })
}

func TestLiveFeedFollowsLinkChanges(t *testing.T) {
	database, server, shown := testDatabase(t), newFakeListenBrainz(t), &livePlaying{}
	rob := linkedUser(t, database, "rob", "a")
	startLive(t, database, server, shown, nil)
	settled(t, server, "rob")
	linkedUser(t, database, "amy", "b")
	settled(t, server, "amy")
	if server.connects != 1 {
		t.Errorf("connected %d times", server.connects)
	}

	if err := database.ClearListenBrainz(rob.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	before := server.count("rob listens")
	server.emit("listen", listenJSON("rob", "One", 1, false))
	server.emit("playing_now", listenJSON("rob", "One", 0, true))
	server.emit("playing_now", listenJSON("amy", "Two", 0, true))
	eventually(t, "amy's song", func() bool { return shown.published() == "Two" })
	if server.count("rob listens") != before {
		t.Error("an unlinked account was synced")
	}
}

func TestLiveFeedChecksEveryoneNowAndThen(t *testing.T) {
	database, server := testDatabase(t), newFakeListenBrainz(t)
	rob := linkedUser(t, database, "rob", "a")
	startLive(t, database, server, &livePlaying{}, func(t *liveTracker) { t.checkInterval = 400 * time.Millisecond })
	settled(t, server, "rob")
	at := time.Now().Unix()
	server.set(func() { server.listens["rob"] = []string{listenJSON("rob", "Dropped", at, false)} })
	eventually(t, "a listen the feed never mentioned", func() bool { return saved(t, database, rob, "Dropped", at) })
}

func TestFeedMergesNews(t *testing.T) {
	f := newFeed("", "", nil, nil)
	f.follow(map[string]struct{}{"rob": {}, "amy": {}})
	event := func(name, body string) []byte { packet, _ := json.Marshal([]string{name, body}); return packet }
	for i := range int64(50) {
		f.receive(event("listen", listenJSON("rob", "One", i, false)))
		f.receive(event("playing_now", listenJSON("rob", fmt.Sprint(i), 0, true)))
	}
	f.receive(event("listen", listenJSON("amy", "One", 1, false)))
	for _, bad := range []string{``, `[]`, `["listen"]`, `["listen",{}]`, `["listen","{"]`, `["listen","null"]`, `{"a":1}`, `[1,2]`, `["other","{}"]`} {
		f.receive([]byte(bad))
	}
	news := f.collect()
	if strings.Join(news.listened, ",") != "rob,amy" {
		t.Errorf("listened = %v", news.listened)
	}
	if len(news.playing) != 1 || news.playing["rob"].TrackMetadata.TrackName != "49" {
		t.Errorf("playing = %v", news.playing)
	}
	if again := f.collect(); len(again.listened)+len(again.playing) != 0 {
		t.Error("news was collected twice")
	}
}

func TestValidateLiveURL(t *testing.T) {
	for raw, ok := range map[string]bool{
		"": true, "wss://listenbrainz.org/socket.io/": true,
		"ws://listenbrainz.org/socket.io/": false, "https://listenbrainz.org/socket.io/": false,
		"wss://a:b@listenbrainz.org/": false, "wss://": false, "wss://listenbrainz.org/?EIO=4": false,
	} {
		if err := ValidateLiveURL(raw); (err == nil) != ok {
			t.Errorf("ValidateLiveURL(%q) = %v", raw, err)
		}
	}
}

func TestLiveReplacementDiscardsOldWork(t *testing.T) {
	database, server, shown := testDatabase(t), newFakeListenBrainz(t), &livePlaying{}
	old := linkedUser(t, database, "rob", "a")
	svc := testService(database, server.Server, shown)
	tracker := newLiveTracker(svc, newFeed("", "", svc.httpClient, svc.logger))
	tracker.loadUsers()
	tracker.next(t.Context())
	tracker.playing[old.ID] = &models.ListenBrainzPayload{}
	tracker.playingEnds[old.ID] = time.Now()
	tracker.listened.push(old.ID)
	if err := database.LinkListenBrainz(old.ID, "amy", "b"); err != nil {
		t.Fatal(err)
	}
	tracker.syncNext(t.Context())
	if server.count("rob listens") != 1 {
		t.Fatal("stale event fetched the old account")
	}
	tracker.loadUsers()
	if tracker.playing[old.ID] != nil || !tracker.playingEnds[old.ID].IsZero() {
		t.Fatal("retained old playback")
	}
	if !tracker.next(t.Context()) || server.count("amy listens") != 1 {
		t.Fatal("replacement missed initial sync")
	}
}

func TestLiveQueuesMakeProgressUnderLoad(t *testing.T) {
	database, server, shown := testDatabase(t), newFakeListenBrainz(t), &livePlaying{}
	busy := linkedUser(t, database, "busy", "a")
	quiet := linkedUser(t, database, "quiet", "b")
	svc := testService(database, server.Server, shown)
	tracker := newLiveTracker(svc, newFeed("", "", svc.httpClient, svc.logger))
	tracker.loadUsers()
	tracker.checks = userQueue{}
	tracker.feed.followed = []string{"quiet"}
	tracker.takeNews()
	tracker.playingEnds[quiet.ID] = time.Now()
	for range 4 {
		tracker.playing[busy.ID] = &models.ListenBrainzPayload{}
		tracker.listened.push(busy.ID)
		tracker.next(t.Context())
	}
	if server.count("busy listens") == 0 || server.count("quiet listens") == 0 || server.count("quiet playing-now") != 2 {
		t.Fatal("feed backlog starved a follow-up check, expiry, or listen")
	}
}
