set -euo pipefail
out=/work/stackout; prev=$RT_SECOND_ROOT
mkdir -p "$out/bin" "$out/previous"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
(cd packages/dispatch && bun run build:contracts && bun run build:web)
mkdir -p "$out/web-head"; cp -a packages/dispatch/web/dist "$out/web-head/dist"
bash packages/envoy/scripts/dev-stack.sh --build-only "$out/bin"
cd "$prev"; git log -1 --format='previous: %H %s'
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
(cd packages/dispatch && bun run build:contracts && bun run build:web)
mkdir -p "$out/web-previous"; cp -a packages/dispatch/web/dist "$out/web-previous/dist"
(cd packages/envoy && GOFLAGS=-ldflags=-w go build -o "$out/previous/dispatch" ./cmd/dispatch)
find "$out" -name '*.map' -delete
cd "$out"; find . -maxdepth 2 | xargs ls -lad; sha256sum bin/dispatch previous/dispatch
