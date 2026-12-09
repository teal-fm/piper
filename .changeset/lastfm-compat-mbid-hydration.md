---
"piper": patch
---

Hydrate Last.fm-compatible scrobbles and now-playing updates from MusicBrainz even when the client supplies `mbid`, resolving missing artist MBIDs, release MBID, ISRC, and duration (with fallback to metadata search if the supplied ID does not resolve as a recording).
