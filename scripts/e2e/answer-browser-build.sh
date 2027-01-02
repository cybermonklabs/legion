#!/usr/bin/env bash
set -Eeuo pipefail
umask 077

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
: "${TMPDIR:?set TMPDIR to private build scratch}"
: "${LEGION_E2E_CASE_RECEIPTS:?run as a daemon-go-job script step}"
root_bundle=$(mktemp -d "$TMPDIR/answer-browser.XXXXXXXX")
bin=$root_bundle/bin
mkdir "$bin"
revision=$(GIT_NO_LAZY_FETCH=1 git -C "$root" rev-parse HEAD)
printf '%s\n' "$revision" >"$root_bundle/revision"
cp "$root/.omp-pin" "$root_bundle/omp-pin"

go -C "$root/packages/daemon" build -trimpath -o "$bin/legion" ./cmd/legion
go -C "$root/packages/daemon" build -trimpath -o "$bin/legiond" ./cmd/legiond
go -C "$root/packages/daemon" test -c -trimpath -tags e2e -o "$bin/answer-browser.test" ./internal/daemon
go -C "$root/packages/envoy" build -trimpath -tags testhooks -o "$bin/dispatch" ./cmd/dispatch
go -C "$root/packages/envoy" build -trimpath -o "$bin/listener" ./cmd/listener
go -C "$root/packages/envoy" build -trimpath -o "$bin/cipherd" ./cmd/cipherd
go -C "$root/packages/envoy" build -trimpath -o "$bin/dev-oidc-issuer" ./cmd/dev-oidc-issuer
go -C "$root/packages/envoy" build -trimpath -o "$bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
go -C "$root/packages/envoy" build -trimpath -o "$bin/nats-server" github.com/nats-io/nats-server/v2

(
  cd "$root/packages/dispatch"
  DISPATCH_BUILD=$revision bun run build:web
  PLAYWRIGHT_BROWSERS_PATH=$root_bundle/browsers bunx playwright install chromium
)
cp -a "$root/packages/dispatch/web/dist" "$root_bundle/web"
fixture=$root_bundle/fixture
mkdir -p "$fixture" "$root_bundle/plugins"
tar -cf - -C "$root" .bun-version .omp-pin scripts/e2e/answer-browser-local.sh \
  scripts/e2e/lib packages/envoy/scripts/lib/exec-env.sh \
  packages/daemon/internal/daemon/testdata/observe_answer_process.py |
  tar -xf - -C "$fixture"
for plugin in pi-envoy pi-legion; do
  archive=$(bash "$root/scripts/e2e/lib/pack-plugin.sh" "$plugin" "$root_bundle/$plugin-pack")
  mv -- "$archive" "$root_bundle/plugins/$plugin.tgz"
done
cli=$root/packages/envoy-client/bin/dispatch.ts
if [[ ! -r $cli ]]; then cli=$root/packages/dispatch-client/bin/dispatch.ts; fi
bun build --target=bun --outfile "$root_bundle/dispatch-cli.js" "$cli"
modules=$fixture/packages/dispatch/node_modules
mkdir -p "$modules/@playwright"
issuer=$root/packages/dispatch/package.json
for package in @playwright/test playwright playwright-core; do
  manifest=$(bun -e 'const {createRequire}=require("node:module"); console.log(createRequire(process.argv[1]).resolve(process.argv[2] + "/package.json"))' "$issuer" "$package")
  cp -LR -- "$(dirname -- "$manifest")" "$modules/$package"
  issuer=$manifest
done
cp "$root/packages/dispatch/package.json" "$fixture/packages/dispatch/package.json"
[[ -s $root_bundle/web/index.html && -d $root_bundle/browsers && -x $bin/answer-browser.test ]]
(
  cd "$root_bundle"
  sha256sum bin/* > SHA256SUMS
)
printf 'Prepared stopped-answer browser inputs at %s\n' "$root_bundle"
printf '%s\n' stopped-answer-browser-inputs >>"$LEGION_E2E_CASE_RECEIPTS"
