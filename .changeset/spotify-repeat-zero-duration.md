---
"piper": patch
---

Fix Spotify play-state tracking so zero-duration tracks do not re-stamp on every poll and short tracks that cross both the stamp threshold and duration in a single poll still get stamped.
