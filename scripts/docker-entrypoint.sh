#!/bin/sh
set -eu

DATA_DIR="${PIIN_DATA:-/data}"

# On container PaaS (Render, Fly.io, Railway) and host bind mounts, freshly mounted
# persistent volumes are often owned by root:root. Fix ownership once if running as
# root, then drop privileges to non-root uid/gid 65532 so PID 1 is unprivileged piin.
if [ "$(id -u)" = "0" ]; then
  mkdir -p "$DATA_DIR"
  find "$DATA_DIR" \( ! -user 65532 -o ! -group 65532 \) -exec chown 65532:65532 {} + 2>/dev/null || chown -R 65532:65532 "$DATA_DIR"
  chmod 700 "$DATA_DIR" 2>/dev/null || true
  exec su-exec 65532:65532 /usr/local/bin/piin "$@"
fi

exec /usr/local/bin/piin "$@"
