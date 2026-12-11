#!/usr/bin/env bash
# The browser Job: the cases of the selection-cost and block-place timings, one at a time, each in
# a fresh database and a fresh stack, every case in this one pod. drive.sh runs it as
# `bash -c "$(cat common.sh job-browser.sh)"`, so common.sh's helpers are defined.
#
# The manifest gives, besides common.sh's three and NODE_NAME:
#   SPECS_OBJECT, SPECS_GENERATION, SPECS_SHA256   a `git archive` of the commit whose browser
#              rows and harness the cases run (it holds selection-in-view-cost.e2e.ts and
#              block-places.e2e.ts)
#   TOOLS_OBJECT, TOOLS_GENERATION, TOOLS_SHA256   this directory, packed by drive.sh
#   BUILDS     "<name>:<object>:<generation>:<sha256> ...", the build Job's archives: dist-fixed,
#              dist-fixed-timed, dist-base, dist-base-timed, sources-fixed and dispatch-bins
# It writes, under $OUTPUT_PREFIX$POD_NAME/, `cases-<stage>.tar.gz` after each stage (setup, first,
# pairs, final), so a lost node keeps what ran before it, and `result.txt`.
# shellcheck disable=SC2164 # common.sh, which runs first in the same bash, sets -e
: "${SPECS_OBJECT:?}" "${SPECS_GENERATION:?}" "${SPECS_SHA256:?}" "${BUILDS:?}"
: "${TOOLS_OBJECT:?}" "${TOOLS_GENERATION:?}" "${TOOLS_SHA256:?}"
export T="$W/run"
mkdir -p "$T/src" "$T/builds" "$T/logs" "$T/results" "$T/attempts"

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

fetch "$SPECS_OBJECT" "$SPECS_GENERATION" "$SPECS_SHA256" "$W/specs.tar.gz"
tar -C "$T/src" -xzf "$W/specs.tar.gz" && rm "$W/specs.tar.gz"
fetch "$TOOLS_OBJECT" "$TOOLS_GENERATION" "$TOOLS_SHA256" "$W/tools.tar.gz"
tar -C "$T" -xzf "$W/tools.tar.gz" && rm "$W/tools.tar.gz"
cp "$T/placement-timing.e2e.ts" "$T/src/packages/dispatch/e2e/"
for entry in $BUILDS; do
  IFS=: read -r name object generation sha <<< "$entry"
  fetch "$object" "$generation" "$sha" "$W/$name.tar.gz"
  mkdir -p "$T/builds/$name" && tar -C "$T/builds/$name" -xzf "$W/$name.tar.gz" && rm "$W/$name.tar.gz"
done
for name in dist-fixed dist-fixed-timed dist-base dist-base-timed sources-fixed dispatch-bins; do
  [ -d "$T/builds/$name" ] || { echo "BUILDS holds no $name" >&2; exit 1; }
done
mkdir -p "$T/src/packages/envoy/out/dispatch-e2e-broker"
cp "$T/builds/dispatch-bins/"* "$T/src/packages/envoy/out/dispatch-e2e-broker/"
install_bun "$T/src"
cd "$T/src"
bun install --frozen-lockfile > "$T/logs/job-install.log" 2>&1
bun run --cwd packages/dispatch build:contracts > "$T/logs/job-contracts.log" 2>&1
# One PostgreSQL for every case; each case makes and drops its own database in it (run-case.mjs).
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
# The selection-cost audit: the boxes y-prosemirror's in-view test reads with Mod+A.
./seq.sh first.json > first.log 2>&1 << 'EOF'
fixed|selection-in-view-cost.e2e.ts|in-view boxes of S select-all 1804|
base|selection-in-view-cost.e2e.ts|in-view boxes of S select-all 1804|
EOF
checkpoint first
# The selection-cost timing: 12 alternating pairs of the two builds.
./pairs.sh > pairs.log 2>&1
checkpoint pairs
# The block-place work: the profiled rows on the fixed build, then every placement callback timed
# on both timed builds.
./seq.sh places.json > places.log 2>&1 << 'EOF'
fixed|block-places.e2e.ts|placement cost caret 1804$|
fixed|block-places.e2e.ts|placement cost select-all 1804$|
fixed-timed|placement-timing.e2e.ts|timed caret$|PROJECT=chromium
fixed-timed|placement-timing.e2e.ts|timed select-all$|PROJECT=chromium
base-timed|placement-timing.e2e.ts|timed caret$|PROJECT=chromium
base-timed|placement-timing.e2e.ts|timed select-all$|PROJECT=chromium
EOF
pg_ctl -D "$W/pg" -m fast stop
# Each profiled row's CPU profiles, mapped through the fixed build's source maps. Each profile is
# the row's own output file; Playwright's copy under attachments/ is not read again.
for d in "$T"/results/*placement_cost*; do
  mapfile -t files < <(find "$d" -mindepth 2 -maxdepth 2 -name '*.cpuprofile' | sort -V)
  [ "${#files[@]}" -gt 0 ] || continue
  bun "$T/placement-profile.mjs" "$T/builds/dist-fixed" "$T/builds/sources-fixed" "${files[@]}" > "$d/placement-attribution.json"
done
