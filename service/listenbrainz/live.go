package listenbrainz

import (
	"context"
	"time"

	"github.com/teal-fm/piper/models"
)

const (
	// With the feed up, every account is still checked this often, in case
	// ListenBrainz dropped a notification.
	liveCheckInterval = 3 * time.Hour
	liveRetryInterval = time.Minute
	// How long a song without a known length can be playing before we ask.
	livePlayingUnknown = 10 * time.Minute
	livePlayingGrace   = 30 * time.Second
)

// liveTracker decides which account to ask ListenBrainz about next. The API
// allows one request a second, so it only asks when there's a reason to:
//
//   - the feed says someone finished a listen (one request)
//   - a song should have ended and nothing followed it (one request)
//   - an account hasn't been checked for a few hours, or the feed was down (two)
//
// Completed listens always come from the API, never from the feed. The sync
// cursor then only moves past listens that were really fetched, and a missed
// notification costs time, not data. Everything here runs on one goroutine.
type liveTracker struct {
	*Service
	feed          *feed
	checkInterval time.Duration
	retryInterval time.Duration
	playingGrace  time.Duration

	nextQueue int
	connected bool
	users     map[int64]*models.User
	byName    map[string][]int64
	playing   map[int64]*models.ListenBrainzPayload
	listened  userQueue
	checks    userQueue
	nextCheck map[int64]time.Time
	// playingEnds is when to ask whether an account has stopped playing.
	playingEnds map[int64]time.Time
}

// userQueue is a first in, first out queue that holds each user once.
type userQueue struct {
	order  []int64
	queued map[int64]struct{}
}

func (q *userQueue) push(id int64) {
	if _, ok := q.queued[id]; ok {
		return
	}
	if q.queued == nil {
		q.queued = make(map[int64]struct{})
	}
	q.queued[id] = struct{}{}
	q.order = append(q.order, id)
}

func (q *userQueue) pop() (int64, bool) {
	if len(q.order) == 0 {
		return 0, false
	}
	id := q.order[0]
	q.order = q.order[1:]
	delete(q.queued, id)
	return id, true
}

// StartLiveTracker follows linked accounts over the live feed at liveURL until
// ctx is done. While the feed is down it checks them every interval, like
// StartListeningTracker.
func (s *Service) StartLiveTracker(ctx context.Context, liveURL string, interval time.Duration) {
	// The shared client's timeout would also end a healthy connection.
	client := *s.httpClient
	client.Timeout = 0
	newLiveTracker(s, newFeed(liveURL, s.userAgent, &client, s.logger)).run(ctx, interval)
}

func newLiveTracker(s *Service, f *feed) *liveTracker {
	return &liveTracker{
		Service:       s,
		feed:          f,
		checkInterval: liveCheckInterval,
		retryInterval: liveRetryInterval,
		playingGrace:  livePlayingGrace,
		playing:       make(map[int64]*models.ListenBrainzPayload),
		nextCheck:     make(map[int64]time.Time),
		playingEnds:   make(map[int64]time.Time),
	}
}

func (t *liveTracker) run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	t.loadUsers()
	go t.feed.run(ctx)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		select {
		case <-t.feed.news:
			t.takeNews()
		case <-ticker.C:
			t.loadUsers()
			t.queueDue()
		default:
		}
		if t.next(ctx) {
			continue
		}
		select {
		case <-ctx.Done():
		case <-t.feed.news:
			t.takeNews()
		case <-ticker.C:
			t.loadUsers()
			t.queueDue()
		}
	}
}

func (t *liveTracker) loadUsers() {
	linked, err := t.db.GetAllUsersWithListenBrainz()
	if err != nil {
		t.logger.Printf("Could not load linked users: %v", err)
		return
	}
	previous := t.users
	t.users = make(map[int64]*models.User, len(linked))
	t.byName = make(map[string][]int64, len(linked))
	names := make(map[string]struct{}, len(linked))
	for _, user := range linked {
		if user.ListenBrainzUsername == nil {
			continue
		}
		name := *user.ListenBrainzUsername
		t.users[user.ID] = user
		t.byName[name] = append(t.byName[name], user.ID)
		names[name] = struct{}{}
		old := previous[user.ID]
		if old == nil || *old.ListenBrainzUsername != name || *old.ListenBrainzToken != *user.ListenBrainzToken {
			delete(t.playing, user.ID)
			delete(t.playingEnds, user.ID)
			t.UnloadUser(user.ID)
			t.nextCheck[user.ID] = time.Time{}
			t.checks.push(user.ID)
		}
	}
	for id := range t.nextCheck {
		if _, ok := t.users[id]; !ok {
			delete(t.nextCheck, id)
			delete(t.playing, id)
			delete(t.playingEnds, id)
		}
	}
	t.forgetUnlinked(linked)
	t.feed.follow(names)
}

func (t *liveTracker) takeNews() {
	news := t.feed.collect()
	t.connected = news.connected
	if news.reconnected {
		t.logger.Printf("Live feed connected, following %d accounts", len(t.byName))
	}
	for _, name := range news.followed {
		for _, id := range t.byName[name] {
			t.checks.push(id)
		}
	}
	for name, listen := range news.playing {
		for _, id := range t.byName[name] {
			t.playing[id] = listen
		}
	}
	for _, name := range news.listened {
		for _, id := range t.byName[name] {
			t.listened.push(id)
		}
	}
}

func (t *liveTracker) queueDue() {
	now := time.Now()
	for id := range t.users {
		if !t.connected || !now.Before(t.nextCheck[id]) {
			t.checks.push(id)
		}
	}
}

// Rotate between queues so even a continuous stream of events leaves
// room for retries, clearing expired songs and reconciliation.
func (t *liveTracker) next(ctx context.Context) bool {
	queues := [...]func(context.Context) bool{t.publishNext, t.syncNext, t.expireNext, t.checkNext}
	for range queues {
		run := queues[t.nextQueue]
		t.nextQueue = (t.nextQueue + 1) % len(queues)
		if run(ctx) {
			return true
		}
	}
	return false
}

// A notification can arrive after unlinking but before the next user reload.
func (t *liveTracker) currentUser(id int64) *models.User {
	user := t.users[id]
	if user != nil {
		if err := t.db.CheckListenBrainzLink(user); err != nil {
			t.logger.Printf("Skipping stale or unavailable ListenBrainz link for user %d: %v", id, err)
			t.nextCheck[id] = time.Time{}
			return nil
		}
	}
	return user
}

func (t *liveTracker) publishNext(ctx context.Context) bool {
	for id, listen := range t.playing {
		delete(t.playing, id)
		if user := t.currentUser(id); user != nil {
			t.nowPlaying(ctx, user, listen)
		}
		return true
	}
	return false
}

func (t *liveTracker) syncNext(ctx context.Context) bool {
	id, ok := t.listened.pop()
	if ok {
		if user := t.currentUser(id); user != nil {
			t.finish(user, t.syncListens(ctx, user), false)
		}
	}
	return ok
}

func (t *liveTracker) expireNext(ctx context.Context) bool {
	now := time.Now()
	for id, ends := range t.playingEnds {
		if now.Before(ends) || t.playing[id] != nil {
			continue
		}
		delete(t.playingEnds, id)
		if user := t.currentUser(id); user != nil {
			t.checkPlaying(ctx, user)
		}
		return true
	}
	return false
}

func (t *liveTracker) checkNext(ctx context.Context) bool {
	id, ok := t.checks.pop()
	if ok {
		if user := t.currentUser(id); user != nil {
			t.finish(user, t.SyncUser(ctx, user), true)
			t.watchPlaying(user.ID, 0)
		}
	}
	return ok
}

func (t *liveTracker) nowPlaying(ctx context.Context, user *models.User, listen *models.ListenBrainzPayload) {
	if t.playingNowService == nil {
		return
	}
	if err := t.publishPlayingNow(ctx, user, listen); err != nil {
		t.logger.Printf("Could not publish what user %d is playing: %v", user.ID, err)
		t.playingEnds[user.ID] = time.Now().Add(t.retryInterval)
		return
	}
	length := time.Duration(syncedTrack(listen).DurationMs) * time.Millisecond
	if length <= 0 {
		length = livePlayingUnknown
	}
	// Nothing says when someone stops, only when the next song starts.
	t.playingEnds[user.ID] = time.Now().Add(length + t.playingGrace)
}

func (t *liveTracker) checkPlaying(ctx context.Context, user *models.User) {
	if err := t.syncPlayingNow(ctx, user); err != nil {
		t.logger.Printf("Could not check what user %d is playing: %v", user.ID, err)
		t.playingEnds[user.ID] = time.Now().Add(t.retryInterval)
		return
	}
	t.watchPlaying(user.ID, t.retryInterval)
}

// watchPlaying keeps asking about an account that still shows a song, so it's
// cleared once the song is over.
func (t *liveTracker) watchPlaying(userID int64, wait time.Duration) {
	t.mu.Lock()
	_, showing := t.lastSeenNowPlaying[userID]
	t.mu.Unlock()
	if !showing {
		delete(t.playingEnds, userID)
		return
	}
	if _, ok := t.playingEnds[userID]; !ok {
		if wait == 0 {
			wait = livePlayingUnknown
		}
		t.playingEnds[userID] = time.Now().Add(wait)
	}
}

// finish plans an account's next full check: soon after a failure, otherwise a
// few hours after the last one.
func (t *liveTracker) finish(user *models.User, err error, full bool) {
	if err != nil {
		t.logger.Printf("Could not sync user %d: %v", user.ID, err)
		t.nextCheck[user.ID] = time.Now().Add(t.retryInterval)
	} else if full {
		t.nextCheck[user.ID] = time.Now().Add(t.checkInterval)
	}
}
