set -euo pipefail
report=/work/receipt-evidence
mkdir -p "$report"
test "$(git rev-parse HEAD)" = d2a6a7151b2c583c934db90e5a3d865af07c2990
printf 'Receipt base %s / patch %s
' "$(git rev-parse HEAD)" "$(sha256sum /work/in/receipt.patch)"
test -n "${DISPATCH_TEST_DATABASE_URL:?}"
test -n "${LEGION_TEST_PG_DSN:?}"
git apply /work/in/receipt.patch
/work/bin/rt-npm-cache bun install --frozen-lockfile
(cd packages/contracts && bun run gen:api && bun run build)
test -x "$LEGION_TEST_OMP"
"$LEGION_TEST_OMP" --version
browser=$(cd packages/dispatch && bun -e 'console.log(require("@playwright/test").chromium.executablePath())')
"$browser" --version
base_tmp=$(mktemp -d "$TMPDIR/synthetic.XXXXXXXX")
native_ask_compat=$(mktemp -d /work/tmp/native-ask-compat.XXXXXXXX)
curl -fsSL --max-time 60 'https://deb.debian.org/debian/pool/main/s/socat/socat_1.8.0.3-1+deb13u1_amd64.deb' -o "$native_ask_compat/socat.deb"
dpkg-deb -x "$native_ask_compat/socat.deb" "$native_ask_compat/socat"
curl -fsSL --max-time 60 'https://deb.debian.org/debian/pool/main/t/tcp-wrappers/libwrap0_7.6.q-36_amd64.deb' -o "$native_ask_compat/libwrap.deb"
dpkg-deb -x "$native_ask_compat/libwrap.deb" "$native_ask_compat/socat"
mkdir -p "$native_ask_compat/bin"
printf '#!/bin/sh\nLD_LIBRARY_PATH="%s/socat/usr/lib/x86_64-linux-gnu" exec "%s/socat/usr/bin/socat" "$@"\n' "$native_ask_compat" "$native_ask_compat" | install -m 700 /dev/stdin "$native_ask_compat/bin/socat"
run_path="$native_ask_compat/bin:$PATH"
env -i PATH="$run_path" socat -V
for tool in go bun jq curl setsid psql git tar mkfifo python3; do command -v "$tool"; done
status=0
env PATH="$run_path" TMPDIR="$base_tmp" LEGION_WORKSPACE="$PWD" GOMAXPROCS=3 GOFLAGS=-p=3 GOMEMLIMIT=3600MiB SESSION_RECOVERY_CHROMIUM="$browser" SESSION_DELIVERY_OMP="$LEGION_TEST_OMP" bun scripts/e2e/envoy-session-recovery.ts receipt-never || status=$?
for file in "$base_tmp"/sr-*/{proof.jsonl,stack*.log} "$base_tmp"/sr-*/stack/logs/{build-*,bun-install*,*setup*}.log; do
  if [[ -f "$file" ]]; then cp "$file" "$report/"; if [[ "$file" = *stack.log ]]; then cat "$file"; fi; fi
done
if [[ -f "$report/proof.jsonl" ]]; then jq -c 'select(.kind=="scenario-complete")|[.host,.scenario,.id]' "$report/proof.jsonl"; else echo 'UNKNOWN: no receipt proof'; exit 2; fi
exit "$status"
