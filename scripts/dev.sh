#!/usr/bin/env bash
set -euo pipefail

binary=$(mktemp "${TMPDIR:-/tmp}/vira-control-plane.XXXXXX")
control_pid=
vite_pid=
cleanup() {
  trap - EXIT INT TERM
  for pid in "$control_pid" "$vite_pid"; do
    if [[ -n "$pid" ]]; then
      kill "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
    fi
  done
  rm -f "$binary"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

go build -o "$binary" ./cmd/control-plane
"$binary" &
control_pid=$!
(
  cd web
  exec ./node_modules/.bin/vite --host 127.0.0.1 --strictPort
) &
vite_pid=$!

status=0
wait -n "$control_pid" "$vite_pid" || status=$?
if [[ "$status" -eq 0 ]]; then
  echo "A development server exited unexpectedly." >&2
  exit 1
fi
exit "$status"
