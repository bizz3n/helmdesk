#!/usr/bin/env bash
# Build the agent for every platform that can be cross-compiled here (Windows, Linux).
# macOS has to be built on a Mac: see README.
set -euo pipefail
cd "$(dirname "$0")/../agent"
mkdir -p dist
for t in windows/amd64 windows/arm64 linux/amd64 linux/arm64; do
  os=${t%/*}; arch=${t#*/}; ext=""; ld="-s -w"
  if [ "$os" = windows ]; then ext=.exe; ld="$ld -H windowsgui"; fi
  echo "building $os/$arch"
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "$ld" -o "dist/remora-agent-$os-$arch$ext" .
done
ls -lh dist
