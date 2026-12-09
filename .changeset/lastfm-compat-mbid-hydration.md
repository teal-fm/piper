---
"piper": patch
---

Hydrate Last.fm-compatible scrobbles and now-playing updates from MusicBrainz even when the client supplies `mbid`, resolving both recording MBIDs (`rid`) and Last.fm track MBIDs (`tid`) to populate canonical recording, artist, and release MBIDs, ISRC, and duration (falling back to metadata search if the supplied ID does not resolve).
