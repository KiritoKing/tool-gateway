#!/usr/bin/env bash
# Build in a fresh directory and include only tracked, public runtime files.
set -euo pipefail
version=$(cat VERSION)
bash scripts/version.sh "$version" "$version" >/dev/null
out=${1:?expected a new output directory}
mkdir "$out"
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
git archive HEAD README.md REUSE.md examples checks | tar -x -C "$stage"
for target in linux-amd64 darwin-arm64; do
  GOOS=${target%-*} GOARCH=${target#*-} CGO_ENABLED=0 \
    go build -mod=readonly -buildvcs=false -trimpath -ldflags='-s -w' -o "$stage/gateway" .
  (cd "$stage" && shasum -a 256 gateway > SHA256SUMS)
  tar -C "$stage" -czf "$out/tool-gateway-$version-$target.tar.gz" \
    README.md REUSE.md examples checks SHA256SUMS gateway
done
(cd "$out" && shasum -a 256 ./*.tar.gz > SHA256SUMS && shasum -a 256 -c SHA256SUMS)
