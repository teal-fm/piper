# piper

## 0.5.0

### Minor Changes

- Optionally follow linked ListenBrainz accounts over ListenBrainz's live feed, instead of asking about each one in turn. Turn it on with `LISTENBRAINZ_LIVE_URL`. ([#123](https://github.com/teal-fm/piper/pull/123))

- Show when Spotify or Apple Music has stopped accepting an account's sign-in, with the last recorded play and a link to reconnect. Before, this only reached the server log and the service still looked connected. ([#123](https://github.com/teal-fm/piper/pull/123))

### Patch Changes

- Fix Spotify play-state tracking so zero-duration tracks do not re-stamp on every poll and short tracks that cross both the stamp threshold and duration in a single poll still get stamped. ([#121](https://github.com/teal-fm/piper/pull/121))

- Wait as long as Spotify asks after a 429 before polling it again, instead of asking for every user again on the next tick. ([#123](https://github.com/teal-fm/piper/pull/123))

- Let people unlink a service after the server disables it. Suggest available Last.fm or ListenBrainz connections when neither is active. For Spotify and Apple Music, show the last recorded play date when available. ([`a9c3b10`](https://github.com/teal-fm/piper/commit/a9c3b1032174eb6afc4d9340d95ed73a25ca9f0d))

## 0.4.0

### Minor Changes

- **Breaking:** the Docker image now runs as user and group ID `1000` instead of the Alpine system defaults. Existing volumes or bind mounts need their ownership updated, e.g. `docker compose run --rm --user root --entrypoint chown piper -R 1000:1000 /db`. ([#116](https://github.com/teal-fm/piper/pull/116))

### Patch Changes

- Allow the Last.fm-compatible API to fall back across supplied credential parameters (`sk`, `token`, `api_key`, and `Authorization`) when an earlier parameter holds a placeholder value rather than rejecting the request before checking the remaining parameters. ([#119](https://github.com/teal-fm/piper/pull/119))

- Hydrate Last.fm-compatible scrobbles and now-playing updates from MusicBrainz even when the client supplies `mbid`, resolving both recording MBIDs (`rid`) and Last.fm track MBIDs (`tid`) to populate canonical recording, artist, and release MBIDs, ISRC, and duration (falling back to metadata search if the supplied ID does not resolve). ([#117](https://github.com/teal-fm/piper/pull/117))

- Handle uppercase or empty `mbid:` prefixes in `FormatMBIDURI` and reject hostless or query-bearing inputs in `FormatMusicServiceURI`. ([#115](https://github.com/teal-fm/piper/pull/115))

- Ignore empty or whitespace-only `music_service`, `origin_url`, `spotify_id`, `lastfm_track_url`, and `youtube_id` fields in ListenBrainz `additional_info`, and normalize `spotify:track:` URIs and full YouTube URLs without double-prefixing. ([#120](https://github.com/teal-fm/piper/pull/120))

## 0.3.1

### Patch Changes

- Import every Last.fm scrobble since the last sync instead of only the newest, saving them oldest first so a failed save is retried on the next poll. Scrobbles that share a second are each kept once, and long catch-ups resume over several polls. Re-playing the same track after stopping now shows it as playing again. ([#113](https://github.com/teal-fm/piper/pull/113))

- treat 404 as missing status record ([#112](https://github.com/teal-fm/piper/pull/112))

  - reference pds returns 400 for missing record, alt pds impl. like tranquil returns 404. piper fails to create initial status record on 404

## 0.3.0

### Minor Changes

- Improve MusicBrainz track matching with multi-script metadata preservation, phonetic CJK/Hangul/Cyrillic catalog lookup, Work-alias native title fallback, release-scoped supergroup matching, stronger candidate ranking and low-confidence deferral, and a last-resort Deezer ISRC fallback. ([#110](https://github.com/teal-fm/piper/pull/110))

## 0.2.3

### Patch Changes

- Retry clearing ListenBrainz now-playing status when a temporary failure leaves it visible. ([#106](https://github.com/teal-fm/piper/pull/106))

- Keep ListenBrainz imports from duplicating a listen when its inferred MusicBrainz recording changes. ([#107](https://github.com/teal-fm/piper/pull/107))

## 0.2.2

### Patch Changes

- Look up the ISRC for Spotify tracks when the currently-playing response omits it, so MusicBrainz metadata and artwork are found again. ([#103](https://github.com/teal-fm/piper/pull/103))

## 0.2.1

### Patch Changes

- Fill missing Apple Music ISRC and duration from the catalog even when a recent play already has a share URL. ([#100](https://github.com/teal-fm/piper/pull/100))

- Request a fresh Apple Music token when linking an account so users can recover after changing their Apple ID password. Fix unlinking from the Apple Music link page. ([#101](https://github.com/teal-fm/piper/pull/101))

## 0.2.0

### Minor Changes

- Add a Last.fm-compatible scrobbling API at `/2.0/`. It supports `track.scrobble`, `track.updateNowPlaying`, `auth.getToken`, `auth.getSession`, and `auth.getMobileSession`, using piper API keys as Last.fm API and session keys. Responses are XML by default and JSON with `format=json`; accepted scrobbles are stored under a separate `lastfm-compat` source so they do not move the Last.fm poller's import cursor, hydrated with MusicBrainz metadata, and published to the user's PDS. ([#99](https://github.com/teal-fm/piper/pull/99))

## 0.1.1

### Patch Changes

- 0261687: Raise the minimum Go version to 1.26.10 and update the Docker and Nix toolchains to include upstream security fixes.

## 0.1.0

### Minor Changes

- ed691d4: Expand the NixOS module with service enable flags and a separate Last.fm polling interval, improve secret validation and data-directory setup, and update the Nix package build.
- 5a75e72: add listenbrainz support

### Patch Changes

- 7773191: Add Changesets release PRs, versioned Docker images for AMD64 and ARM64, and GitHub releases with changelogs and installation instructions. The `latest` Docker tag now follows stable releases; use `main` to track development builds.
- e007420: Include the seven-character Git commit in the submission agent for source builds and main Docker images.
