#!/usr/bin/env bash
# Run against a pinned Xray checkout with the corresponding rate-limit patch applied.
set -euo pipefail
lab=$(cd "$(dirname "$0")" && pwd)
cd "${1:?usage: bash profile-build.sh /absolute/path/to/patched/src}"
test -f app/dispatcher/ratelimit.go || { echo "missing Xray rate-limit patch" >&2; exit 1; }
export CGO_ENABLED=0 GOTOOLCHAIN=${GOTOOLCHAIN:-go1.27.4}
git rev-parse HEAD
go version

tmp=$(mktemp -d)
trap 'rm -f "$tmp/profile.go" "$tmp/overlay.json"; rmdir "$tmp"' EXIT
sed '/^\/\/go:build ignore$/d' "$lab/profile.go" > "$tmp/profile.go"
python3 - "$tmp/profile.go" > "$tmp/overlay.json" <<'PY'
import json, os, sys
print(json.dumps({"Replace": {os.path.abspath("main/rw_lab_profile.go"): sys.argv[1]}}))
PY
go build -mod=readonly -trimpath -overlay="$tmp/overlay.json" -o ../xray-prof ./main
sha256sum ../xray-prof
