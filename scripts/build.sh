#!/usr/bin/env bash
# Cross-compiles hostcog for every supported target into dist/.
#   scripts/build.sh            all targets
#   scripts/build.sh linux/arm64 windows/amd64
set -euo pipefail
cd "$(dirname "$0")/.."

version="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"
targets=("$@")
if [ ${#targets[@]} -eq 0 ]; then
  targets=(
    linux/amd64 linux/arm64
    linux/arm/7          # Raspberry Pi 2/3/4/5 with 32-bit OS, Zero 2 W 32-bit
    linux/arm/6          # Raspberry Pi 1 and Zero / Zero W
    windows/amd64 windows/arm64
    darwin/amd64 darwin/arm64
  )
fi

mkdir -p dist
for t in "${targets[@]}"; do
  IFS=/ read -r os arch arm <<<"$t"
  name="hostcog-${os}-${arch}${arm:+v$arm}"
  [ "$os" = windows ] && name="$name.exe"
  echo "building dist/$name"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" GOARM="${arm:-}" \
    go build -trimpath -ldflags "-s -w -X sprockets.tech/hostcog/internal/app.Version=$version" \
    -o "dist/$name" ./cmd/hostcog
done
