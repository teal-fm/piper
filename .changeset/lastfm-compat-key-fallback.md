---
"piper": patch
---

Allow the Last.fm-compatible API to fall back across supplied credential parameters (`sk`, `token`, `api_key`, and `Authorization`) when an earlier parameter holds a placeholder value rather than rejecting the request before checking the remaining parameters.
