set -e
cd ../dispatch
command -v bun
cd ../..
bun install --frozen-lockfile > /tmp/bun-install.log 2>&1 || { tail -n 30 /tmp/bun-install.log; exit 1; }
cd packages/dispatch
bun run build:contracts > /tmp/contracts.log 2>&1 || { tail -n 30 /tmp/contracts.log; exit 1; }
bun run build:web:test > /tmp/web.log 2>&1 || { tail -n 40 /tmp/web.log; exit 1; }
ls web/dist | head -n 5
mkdir -p "$OUT/dist" && cp -r web/dist/. "$OUT/dist/"
echo WEB_BUILT
