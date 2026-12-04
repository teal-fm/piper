package musicbrainz

import (
	"testing"
	"time"
)

func TestTTLCacheLRUAndExpiration(t *testing.T) {
	t.Run("evicts least recently used entry and promotes on get", func(t *testing.T) {
		c := newTTLCache[string](2, time.Minute)
		c.set("a", "1")
		c.set("b", "2")

		// Touch "a" so "b" becomes LRU.
		if got, ok := c.get("a"); !ok || got != "1" {
			t.Fatalf("get(a) = (%q, %v), want ('1', true)", got, ok)
		}

		c.set("c", "3")

		if _, ok := c.get("b"); ok {
			t.Fatal("expected 'b' to be evicted as LRU")
		}
		if got, ok := c.get("a"); !ok || got != "1" {
			t.Fatalf("get(a) = (%q, %v), want ('1', true)", got, ok)
		}
		if got, ok := c.get("c"); !ok || got != "3" {
			t.Fatalf("get(c) = (%q, %v), want ('3', true)", got, ok)
		}
	})

	t.Run("expires entries past TTL and overwrites refresh TTL", func(t *testing.T) {
		c := newTTLCache[string](3, 15*time.Millisecond)
		c.set("old", "v1")
		time.Sleep(25 * time.Millisecond)

		if _, ok := c.get("old"); ok {
			t.Fatal("expected 'old' to be expired on get")
		}

		c.set("k", "v1")
		time.Sleep(10 * time.Millisecond)
		c.set("k", "v2")
		time.Sleep(10 * time.Millisecond)

		if got, ok := c.get("k"); !ok || got != "v2" {
			t.Fatalf("get(k) after overwrite = (%q, %v), want ('v2', true)", got, ok)
		}
	})

	t.Run("set trims expired tail entries before evicting fresh ones", func(t *testing.T) {
		c := newTTLCache[string](2, 20*time.Millisecond)
		c.set("expired", "old")
		time.Sleep(30 * time.Millisecond)
		c.set("fresh1", "1")
		c.set("fresh2", "2")

		if got, ok := c.get("fresh1"); !ok || got != "1" {
			t.Fatalf("fresh1 should remain cached, got (%q, %v)", got, ok)
		}
		if got, ok := c.get("fresh2"); !ok || got != "2" {
			t.Fatalf("fresh2 should remain cached, got (%q, %v)", got, ok)
		}
	})
}
