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
M=${MIRROR:-$HOME/repos/MTK-MEDIA}
if [ -d "$M/.git" ]; then
	mkdir -p "$M/master-st" && cp dist/master-st-linux-amd64 "$M/master-st/"
	python3 -c 'import json,sys; d=json.load(open("dist/latest.json")); d["url"]="https://abormze.github.io/MTK-MEDIA/master-st/master-st-linux-amd64"; json.dump(d,open(sys.argv[1],"w"))' "$M/master-st/latest.json"
	git -C "$M" add master-st/latest.json master-st/master-st-linux-amd64 && git -C "$M" commit -qm "Master ST $V update mirror" && git -C "$M" push -q
fi
dist/master-st-linux-amd64 -version
