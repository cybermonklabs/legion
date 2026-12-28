#!/usr/bin/env bash
set -euo pipefail
[[ $(git rev-parse HEAD) == 57b9e59688aeda5206f123bb222e81766b4794d9 ]]
[[ ${RT_SECOND_ROOT:?} == /work/second && ${RT_INPUTS:?} == /work/in ]]
cd "$RT_SECOND_ROOT"
[[ $(git rev-parse HEAD) == aa62557f101de9f42246b66d96923bda4d843016 ]]
[[ -z ${PGSERVICE:-}${PGHOSTADDR:-}${PGSERVICEFILE:-} ]]
node -e 'const u = new URL(process.env.LEGION_TEST_PG_DSN); if (!["127.0.0.1", "localhost", "[::1]"].includes(u.hostname) || u.searchParams.has("host") || u.searchParams.has("hostaddr") || !["postgres:","postgresql:"].includes(u.protocol)) throw Error("Expected the runner’s loopback PostgreSQL");'
git bundle verify "$RT_INPUTS/candidate.bundle"
git fetch "$RT_INPUTS/candidate.bundle" refs/jj/keep/cd9d633342fdb6a3d8fac60d11a8e02f0c5f8649
git checkout --detach FETCH_HEAD
[[ $(git rev-parse HEAD) == cd9d633342fdb6a3d8fac60d11a8e02f0c5f8649 && $(git rev-parse HEAD^{tree}) == f99a9cdcb353a66ef53697cee0aa0e1dd3635d2a ]]
[[ $(git rev-parse HEAD^1) == 806d7d46032c7eaaf5e3f8586ded923c7217d26f && $(git rev-parse HEAD^2) == d9a8040c67e03d302c1708da78c58fb7deea8205 ]]
printf 'PRIVATE_SOURCE head=%s tree=%s first_parent=%s main=%s\n' cd9d633342fdb6a3d8fac60d11a8e02f0c5f8649 f99a9cdcb353a66ef53697cee0aa0e1dd3635d2a 806d7d46032c7eaaf5e3f8586ded923c7217d26f d9a8040c67e03d302c1708da78c58fb7deea8205
[[ -z $(git status --porcelain) ]]
out=/work/marks-ended
mkdir -p "$out"
db=(env DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" DISPATCH_MIGRATION_BASE=d9a8040c67e03d302c1708da78c58fb7deea8205 DISPATCH_MIGRATION_HEAD=cd9d633342fdb6a3d8fac60d11a8e02f0c5f8649)
set -euo pipefail
work=$(mktemp -d "${TMPDIR:?}/mute-lanes.XXXXXXXX")
file="$PWD/packages/envoy/internal/dispatch/api/route_callers_parts_test.go"
cp "$file" "$work/lanes.go"
cat >> "$work/lanes.go" <<'EOF'

func TestListMuteLanes(t *testing.T) {
    for _, held := range dealtCallerParts(callerMounts(t)) {
        for _, m := range held.mounts {
            switch m.name() {
            case "GET /api/v2/me/inbox/dismissed", "GET /api/v2/me/inbox/dismissed/{kind}/{id}", "POST /api/v2/me/inbox/mute", "PATCH /api/v2/me/marks/{kind}/{id}", "GET /api/v2/me/marks/{kind}/{id}", "GET /api/v2/me/marks", "GET /api/v2/me/threads", "POST /api/v1/me/inbox/dismiss", "GET /api/v1/me/replies":
                t.Logf("MUTE_LANE %s %s", held.part.name(), m.name())
            }
        }
    }
}
EOF
printf '{"Replace":{"%s":"%s"}}\n' "$file" "$work/lanes.go" > "$work/overlay.json"
"${db[@]}" go -C packages/envoy test -overlay="$work/overlay.json" -count=1 -run '^TestListMuteLanes$' -v ./internal/dispatch/api | tee "$out/lanes.log"
[[ $(grep -c 'MUTE_LANE Test' "$out/lanes.log") == 18 ]]
mapfile -t targets < <(awk '/MUTE_LANE Test/{for (i=1; i<NF; i++) if ($i=="MUTE_LANE") print $(i+1)}' "$out/lanes.log" | sort -u)
[[ ${#targets[@]} == 17 ]]
pattern=$(IFS='|'; printf '^(%s)$' "${targets[*]}")
printf 'Unmodified source, selected caller parts %s\n' "$pattern"
git diff --exit-code
status=0
census_rc=0
"${db[@]}" go -C packages/envoy test ./internal/dispatch/store -run '^TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchema$' -count=1 -timeout=10m -v | tee "$out/reader-census.log" || census_rc=$?
printf 'MUTE_READER_CENSUS exit=%d\n' "$census_rc"
if (( census_rc != 0 )) || ! grep -Fq -- '--- PASS: TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchema (' "$out/reader-census.log"; then status=1; fi
"${db[@]}" go -C packages/envoy test ./internal/dispatch/api -run "$pattern" -count=1 -timeout=16m -parallel=4 -v | tee "$out/parts.log" || status=1
for test in "${targets[@]}"; do grep -Fq -- "--- PASS: $test " "$out/parts.log" || { echo "FAILED or UNKNOWN: $test"; status=1; }; done
check_route_receipts() {
  local lines=$1 part method path
  while read -r part method path; do
    grep -Fq -- "--- PASS: $part/${method}_$path (" <<< "$lines" || return 1
  done < <(sed -nE 's/^.*MUTE_LANE (Test[^ ]+) ([^ ]+) ([^ ]+)$/\1 \2 \3/p' "$out/lanes.log")
}
parts=$(<"$out/parts.log")
control=$(sed '/--- PASS: Test[^ /]*OnPublicWrites[0-9]*\/POST_\/api\/v2\/me\/inbox\/mute (/d' "$out/parts.log")
if [[ "$control" == "$parts" ]] || check_route_receipts "$control"; then
  echo 'Route receipt omission control did not fail'; status=1
else
  echo 'Route receipt omission control failed as expected'
fi
if check_route_receipts "$parts"; then
  echo 'MUTE_ROUTE_RECEIPTS pairs=18'
else
  echo 'MUTE_ROUTE_RECEIPTS missing a selected route/project verdict'; status=1
fi
if grep -E -- '--- (FAIL|SKIP):' "$out/parts.log"; then status=1; fi
"${db[@]}" go -C packages/envoy test ./internal/dispatch/api -count=1 -timeout=10m -v -run '^TestV2RouteTour$/^(contract|unknown-keys|undeclared-members|missing-objects|unauthenticated|replays|conditional-reads)$/^(GET_|POST_|PATCH_)$/^api$/^v2$/^me$/^(inbox|marks|threads.*)$' | tee "$out/tour.log" || status=1
for route in GET_/api/v2/me/inbox/dismissed 'GET_/api/v2/me/inbox/dismissed/{kind}/{id}' POST_/api/v2/me/inbox/mute; do
  grep -Fq "PASS: TestV2RouteTour/contract/$route (" "$out/tour.log" || { echo "FAILED or UNKNOWN: tour $route"; status=1; }
done
printf 'INBOX_CALLERS parts=%d status=%d\n' "${#targets[@]}" "$status"
exit "$status"
