---
"piper": minor
---

**Breaking:** the Docker image now runs as user and group ID `1000` instead of the Alpine system defaults. Existing volumes or bind mounts need their ownership updated, e.g. `docker compose run --rm --user root --entrypoint chown piper -R 1000:1000 /db`.
