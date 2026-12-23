#!/usr/bin/env bash
# shellcheck disable=SC2164 # common.sh, which runs before this file in the same bash, sets -e
: "${SPECS:?}" "${BUILDS:?}"
export T="$W/run"
mkdir -p "$T/logs" "$T/results" "$T/attempts"

checkpoint() {
  (cd "$T" && tar -czf "$W/out/cases-$1.tar.gz" logs results attempts first.json pairs-*.json places.json ./*.log versions.txt 2> /dev/null) || true
  put "$W/out/cases-$1.tar.gz" || true
}
finish() {
  local rc=$?
  trap - EXIT
  printf 'exit=%s node=%s pod=%s time=%s\n' "$rc" "${NODE_NAME:-}" "$POD_NAME" "$(date -u +%FT%TZ)" | tee "$W/out/result.txt"
  checkpoint final
  put "$W/out/result.txt" || rc=1
  exit "$rc"
}
trap finish EXIT

unpack "$SPECS" "$T/src"
unpack "$TOOLS" "$T"
cp "$T/placement-timing.e2e.ts" "$T/src/packages/dispatch/e2e/"
for entry in $BUILDS; do unpack "${entry#*:}" "$T/builds/${entry%%:*}"; done
for name in dist-fixed dist-fixed-timed dist-base dist-base-timed sources-fixed dispatch-bins; do
  [ -d "$T/builds/$name" ] || { echo "BUILDS holds no $name" >&2; exit 1; }
done
mkdir -p "$T/src/packages/envoy/out/dispatch-e2e-broker"
cp "$T/builds/dispatch-bins/"* "$T/src/packages/envoy/out/dispatch-e2e-broker/"
install_bun "$T/src"
cd "$T/src"
bun install --frozen-lockfile > "$T/logs/job-install.log" 2>&1
bun run --cwd packages/dispatch build:contracts > "$T/logs/job-contracts.log" 2>&1
initdb -D "$W/pg" -U legion_test --auth=trust > "$T/logs/job-initdb.log" 2>&1
mkdir -p "$W/pgsock"
pg_ctl -D "$W/pg" -o "-p 5433 -c listen_addresses=127.0.0.1 -k $W/pgsock -c max_connections=300" -l "$T/pg.log" -w start
{
  date -u +%FT%TZ
  echo "node=${NODE_NAME:-} pod=$POD_NAME"
  nproc
  cat /sys/fs/cgroup/cpu.max /sys/fs/cgroup/memory.max 2> /dev/null || true
  node --version
  bun --version
  psql -h 127.0.0.1 -p 5433 -U legion_test -At -c 'select version()' postgres
  grep -m1 'model name' /proc/cpuinfo
  ls /ms-playwright
} > "$T/versions.txt" 2>&1
cat "$T/versions.txt"
checkpoint setup

cd "$T"
./seq.sh first.json > first.log 2>&1 << 'EOF'
fixed|selection-in-view-cost.e2e.ts|in-view boxes of S select-all 1804|
base|selection-in-view-cost.e2e.ts|in-view boxes of S select-all 1804|
EOF
checkpoint first
./pairs.sh > pairs.log 2>&1
checkpoint pairs
./seq.sh places.json > places.log 2>&1 << 'EOF'
fixed|block-places.e2e.ts|placement cost caret 1804$|
fixed|block-places.e2e.ts|placement cost select-all 1804$|
fixed-timed|placement-timing.e2e.ts|timed caret$|chromium
fixed-timed|placement-timing.e2e.ts|timed select-all$|chromium
base-timed|placement-timing.e2e.ts|timed caret$|chromium
base-timed|placement-timing.e2e.ts|timed select-all$|chromium
EOF
pg_ctl -D "$W/pg" -m fast stop
for results in $(jq -r '.[] | select(.spec == "block-places.e2e.ts" and (.grep | startswith("placement cost"))) | .results' places.json); do
  mapfile -t files < <(find "$T/results/$results" -name '*.cpuprofile' | sort -V)
  [ "${#files[@]}" -gt 0 ] || continue
  bun "$T/placement-profile.mjs" "$T/builds/dist-fixed" "$T/builds/sources-fixed" "${files[@]}" > "$T/results/$results/placement-attribution.json"
done
