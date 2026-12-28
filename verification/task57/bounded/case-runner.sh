#!/usr/bin/env bash
set -euo pipefail
arm=${1:?baseline or treatment}
revision=${2:?exact revision}
cd "${RT_SECOND_ROOT:?}"
if [[ -f "$RT_INPUTS/candidate-bundle" ]]; then
  git bundle verify "$RT_INPUTS/candidate-bundle"
  git -c protocol.file.allow=always fetch "$RT_INPUTS/candidate-bundle" '+refs/reminder-proof/5cedd85fc028e6b9c8171f6eb8d744b2fef1b5a6-startup:refs/reminder-proof/candidate'
  git -c advice.detachedHead=false checkout --detach "$revision"
fi
test "$(git rev-parse HEAD)" = "$revision"
printf 'Browser arm %s uses actual checkout %s\n' "$arm" "$revision"
test "$(git rev-parse 'HEAD^')" = 5cedd85fc028e6b9c8171f6eb8d744b2fef1b5a6
test "$(git rev-parse 'HEAD^{tree}')" = e118fa636d92dfefc23882a471cda21455062752
test -z "$(git status --porcelain --untracked-files=no)"
printf 'Browser tree %s base %s\n' "$(git rev-parse 'HEAD^{tree}')" "$(git rev-parse 'HEAD^')"
git log -1 --format='%H %s'
sha256sum scripts/e2e/envoy-session-delivery.sh
cp "$RT_INPUTS/browser-driver" scripts/e2e/reminder57-browser.ts
sha256sum scripts/e2e/reminder57-browser.ts
python3 -c '
from pathlib import Path
p = Path("scripts/e2e/lib/live-conversation-pi.ts")
source = p.read_text()
anchor = "export default function liveConversation(pi: PiApi): void {\n"
assert source.count(anchor) == 1
fixture = """  pi.registerCommand("reminder57-historical", {
    description: "Admit one legacy async result without job metadata in the isolated fixture",
    handler: async (body, ctx) => {
      await pi.sendMessage(
        { customType: "async-result", content: JSON.parse(body), display: true },
        { deliverAs: "steer", triggerTurn: false }
      );
      await ctx.sessionManager.ensureOnDisk();
    },
  });
  pi.registerCommand("reminder57-cancelled", {
    description: "Admit a cancelled result fixture because native cancellation does not deliver a result",
    handler: async (_args, ctx) => {
      await pi.sendMessage(
        {
          customType: "async-result",
          content: "<system-notice>\\nREMINDER57-CANCELLED-FIXTURE\\n</system-notice>",
          details: { jobs: [{ jobId: "bg_959", type: "bash", status: "cancelled", durationMs: 3600 }] },
          display: true,
        },
        { deliverAs: "steer", triggerTurn: false }
      );
      await ctx.sessionManager.ensureOnDisk();
    },
  });
"""
p.write_text(source.replace(anchor, anchor + fixture))
'
git diff -- scripts/e2e/lib/live-conversation-pi.ts
/work/bin/rt-npm-cache bun install --frozen-lockfile
mkdir -p node_modules/@legion
if [[ ! -e node_modules/@legion/contracts && ! -L node_modules/@legion/contracts ]]; then
  ln -s "$PWD/packages/contracts" node_modules/@legion/contracts
fi
(cd -- packages/dispatch && bun run build:contracts)
bun -e 'import { AGENT_STREAM_LIMITS } from "@legion/contracts"; if (!(AGENT_STREAM_LIMITS.historyMessages > 0)) throw new Error("Invalid history limit"); console.log(`Built contract history limit ${AGENT_STREAM_LIMITS.historyMessages}`)'
proxy_dir=$(mktemp -d "$TMPDIR/reminder-proxy.XXXXXXXX")
curl -qfsSL --max-time 60 https://archive.ubuntu.com/ubuntu/pool/main/s/socat/socat_1.8.0.0-4ubuntu0.1_amd64.deb -o "$proxy_dir/socat.deb"
curl -qfsSL --max-time 60 https://archive.ubuntu.com/ubuntu/pool/main/t/tcp-wrappers/libwrap0_7.6.q-33_amd64.deb -o "$proxy_dir/libwrap.deb"
printf '%s  %s\n' \
  46e854289b6b1c97e28be5d9293bea61e8633d00d6a65d9513f019c7232696fe "$proxy_dir/socat.deb" \
  36118b862539868408ee056411d6e470068d14c46e5296b29bfb744770f5d2ce "$proxy_dir/libwrap.deb" | sha256sum --check --strict
mkdir -p "$proxy_dir/bin"
dpkg-deb -x "$proxy_dir/socat.deb" "$proxy_dir"
dpkg-deb -x "$proxy_dir/libwrap.deb" "$proxy_dir"
printf '#!/bin/sh\nLD_LIBRARY_PATH="%s" exec "%s" "$@"\n' \
  "$proxy_dir/lib/x86_64-linux-gnu:$proxy_dir/usr/lib/x86_64-linux-gnu" \
  "$proxy_dir/usr/bin/socat" >"$proxy_dir/bin/socat"
chmod 0755 "$proxy_dir/bin/socat"
PATH="$proxy_dir/bin:$PATH" socat -V
expected_pin=github:cybermonklabs/oh-my-pi@18.18.6-sami.20261225-051717
test "$(tr -d '\n' < .omp-pin)" = "$expected_pin"
runtime_dir=$(mktemp -d "$TMPDIR/reminder-omp.XXXXXXXX")
tar -xzf "$RT_INPUTS/pinned-omp" -C "$runtime_dir" --strip-components=1
runtime="$runtime_dir/bin/omp"
printf 'Exact checkout Oh My Pi pin %s\n' "$expected_pin"
sha256sum "$runtime"
"$runtime" --version
bins=$(mktemp -d "$TMPDIR/reminder-services.XXXXXXXX")
printf 'Preparing service executables at %s from %s\n' "$(date -u +%FT%TZ)" "$(git rev-parse HEAD)"
(
  cd "$RT_SECOND_ROOT/packages/envoy"
  go build -o "$bins/natsd" ./internal/testnats/cmd/natsd
  go build -o "$bins/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
  go build -tags testhooks -o "$bins/envoy-dispatch" ./cmd/dispatch
  go build -o "$bins/dev-oidc-issuer" ./cmd/dev-oidc-issuer
  go build -o "$bins/envoy-listener" ./cmd/listener
)
(cd "$RT_SECOND_ROOT/packages/daemon" && go build -o "$bins/legion" ./cmd/legion)
sha256sum "$bins"/*
printf 'Starting original boundary driver at %s\n' "$(date -u +%FT%TZ)"
exec env LEGION_TEST_OMP="$runtime" PATH="$proxy_dir/bin:$PATH" \
  SESSION_DELIVERY_NATSD_BIN="$bins/natsd" SESSION_DELIVERY_FIXTUREBUCKETS_BIN="$bins/fixturebuckets" \
  SESSION_DELIVERY_DISPATCH_BIN="$bins/envoy-dispatch" SESSION_DELIVERY_OIDC_ISSUER_BIN="$bins/dev-oidc-issuer" \
  SESSION_DELIVERY_LISTENER_BIN="$bins/envoy-listener" SESSION_DELIVERY_LEGION_BIN="$bins/legion" \
  bun scripts/e2e/reminder57-browser.ts "$arm" "$revision"
