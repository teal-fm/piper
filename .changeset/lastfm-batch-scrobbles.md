---
"piper": patch
---

Import every Last.fm scrobble since the last sync instead of only the newest, saving them oldest first so a failed save is retried on the next poll. Scrobbles that share a second are each kept once, and long catch-ups resume over several polls. Re-playing the same track after stopping now shows it as playing again.
