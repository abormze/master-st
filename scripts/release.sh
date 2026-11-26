#!/bin/sh
# Build and publish a GitHub release; running panels see it via "Check for updates".
# usage: scripts/release.sh "release notes"
set -e
cd "$(dirname "$0")/.."
V=$(sed -n 's/.*Version = "\(.*\)"/\1/p' internal/version/version.go)
mkdir -p dist
CGO_ENABLED=1 go build -trimpath -ldflags "-s -w -X masterst/internal/version.Build=$(git rev-parse --short HEAD)" -o dist/master-st-linux-amd64 ./cmd/master-st
SHA=$(sha256sum dist/master-st-linux-amd64 | cut -d' ' -f1)
SIZE=$(stat -c %s dist/master-st-linux-amd64)
NOTES=${1:-"Master ST $V"}
python3 -c 'import json,sys; print(json.dumps({"version":sys.argv[1],"url":"https://github.com/abormze/master-st/releases/download/v"+sys.argv[1]+"/master-st-linux-amd64","sha256":sys.argv[2],"size":int(sys.argv[3]),"notes":sys.argv[4]}))' "$V" "$SHA" "$SIZE" "$NOTES" > dist/latest.json
gh release create "v$V" dist/master-st-linux-amd64 dist/latest.json scripts/install.sh -R abormze/master-st --title "Master ST $V" --notes "$NOTES" --target "$(git rev-parse HEAD)"
dist/master-st-linux-amd64 -version
