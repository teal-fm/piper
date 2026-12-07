# piper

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
