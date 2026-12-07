---
"piper": patch
---

treat 404 as missing status record

- reference pds returns 400 for missing record, alt pds impl. like tranquil returns 404. piper fails to create initial status record on 404
