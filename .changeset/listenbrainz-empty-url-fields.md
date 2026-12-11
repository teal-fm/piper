---
"piper": patch
---

Ignore empty or whitespace-only `music_service`, `origin_url`, `spotify_id`, `lastfm_track_url`, and `youtube_id` fields in ListenBrainz `additional_info`, and normalize `spotify:track:` URIs and full YouTube URLs without double-prefixing.
