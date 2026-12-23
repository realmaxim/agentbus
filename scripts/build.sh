#!/bin/sh
# Builds agentbus for every system into dist/. Needs Go.
cd "$(dirname "$0")/.." && for t in windows-amd64 linux-amd64 linux-arm64 macos-arm64 macos-amd64; do os=${t%-*}; [ "$os" = windows ] && exe=.exe || exe=; [ "$os" = macos ] && os=darwin; CGO_ENABLED=0 GOOS=$os GOARCH=${t#*-} go build -trimpath -ldflags "-s -w" -o "dist/agentbus-$t$exe" ./src && echo "dist/agentbus-$t$exe" || exit 1; done
