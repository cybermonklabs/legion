#!/usr/bin/env bash
set -euo pipefail
[[ $(git rev-parse HEAD) == 57b9e59688aeda5206f123bb222e81766b4794d9 ]]
[[ ${RT_SECOND_ROOT:?} == /work/second && ${RT_INPUTS:?} == /work/in ]]
cd "$RT_SECOND_ROOT"
[[ $(git rev-parse HEAD) == aa62557f101de9f42246b66d96923bda4d843016 ]]
[[ -z ${PGSERVICE:-}${PGHOSTADDR:-}${PGSERVICEFILE:-} ]]
node -e 'const u = new URL(process.env.LEGION_TEST_PG_DSN); if (!["127.0.0.1", "localhost", "[::1]"].includes(u.hostname) || u.searchParams.has("host") || u.searchParams.has("hostaddr") || !["postgres:","postgresql:"].includes(u.protocol)) throw Error("Expected the runner’s loopback PostgreSQL");'
git bundle verify "$RT_INPUTS/candidate.bundle"
git fetch "$RT_INPUTS/candidate.bundle" refs/jj/keep/806d7d46032c7eaaf5e3f8586ded923c7217d26f
git checkout --detach FETCH_HEAD
[[ $(git rev-parse HEAD) == 806d7d46032c7eaaf5e3f8586ded923c7217d26f && $(git rev-parse HEAD^{tree}) == c0dab4b263fc5c37096edabdd98b959eba63fc91 ]]
[[ $(git rev-parse HEAD^1) == 5405ab129600a57d181b817617f355d3ae094b3e && $(git rev-parse HEAD^2) == 2fcb78f7a697ab11a6b841c5b9f77b8d709caddc ]]
printf 'PRIVATE_SOURCE head=%s tree=%s published=%s main=%s\n' 806d7d46032c7eaaf5e3f8586ded923c7217d26f c0dab4b263fc5c37096edabdd98b959eba63fc91 5405ab129600a57d181b817617f355d3ae094b3e 2fcb78f7a697ab11a6b841c5b9f77b8d709caddc
[[ -z $(git status --porcelain) ]]
out=/work/marks-ended
mkdir -p "$out"
db=(env DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" DISPATCH_MIGRATION_BASE=2fcb78f7a697ab11a6b841c5b9f77b8d709caddc DISPATCH_MIGRATION_HEAD=806d7d46032c7eaaf5e3f8586ded923c7217d26f)
set -euo pipefail
work=$(mktemp -d "${TMPDIR:?}/mute-lanes.XXXXXXXX")
file="$PWD/packages/envoy/internal/dispatch/api/route_callers_parts_test.go"
cp "$file" "$work/lanes.go"
cat >> "$work/lanes.go" <<'EOF'

func TestListMuteLanes(t *testing.T) {
    for _, held := range dealtCallerParts(callerMounts(t)) {
        for _, m := range held.mounts {
            switch m.name() {
            case "GET /api/v2/me/inbox/dismissed", "GET /api/v2/me/inbox/dismissed/{kind}/{id}", "POST /api/v2/me/inbox/mute", "PATCH /api/v2/me/marks/{kind}/{id}", "GET /api/v2/me/marks/{kind}/{id}", "GET /api/v2/me/threads", "POST /api/v1/me/inbox/dismiss", "GET /api/v1/me/replies":
                t.Logf("MUTE_LANE %s %s", held.part.name(), m.name())
            }
        }
    }
}
EOF
printf '{"Replace":{"%s":"%s"}}\n' "$file" "$work/lanes.go" > "$work/overlay.json"
"${db[@]}" go -C packages/envoy test -overlay="$work/overlay.json" -count=1 -run '^TestListMuteLanes$' -v ./internal/dispatch/api | tee "$out/lanes.log"
[[ $(grep -c 'MUTE_LANE Test' "$out/lanes.log") == 16 ]]
mapfile -t targets < <(awk '/MUTE_LANE Test/{for (i=1; i<NF; i++) if ($i=="MUTE_LANE") print $(i+1)}' "$out/lanes.log" | sort -u)
[[ ${#targets[@]} -ge 6 ]]
pattern=$(IFS='|'; printf '^(%s)$' "${targets[*]}")
printf 'Unmodified source, selected caller parts %s\n' "$pattern"
git diff --exit-code
status=0
"${db[@]}" go -C packages/envoy test ./internal/dispatch/api -run "$pattern" -count=1 -timeout=16m -parallel=4 -v | tee "$out/parts.log" || status=1
for test in "${targets[@]}"; do grep -Fq -- "--- PASS: $test " "$out/parts.log" || { echo "FAILED or UNKNOWN: $test"; status=1; }; done
for route in GET_/api/v2/me/inbox/dismissed 'GET_/api/v2/me/inbox/dismissed/{kind}/{id}' POST_/api/v2/me/inbox/mute; do
  count=$(grep -Fc "/$route (" "$out/parts.log" || :) 
  [[ $count == 2 ]] || { echo "CHECK caller coverage: $route $count"; status=1; }
done
if grep -E -- '--- (FAIL|SKIP):' "$out/parts.log"; then status=1; fi
"${db[@]}" go -C packages/envoy test ./internal/dispatch/api -count=1 -timeout=10m -v -run '^TestV2RouteTour$/^(contract|unknown-keys|undeclared-members|missing-objects|unauthenticated|replays|conditional-reads)$/^(GET_|POST_|PATCH_)$/^api$/^v2$/^me$/^(inbox|marks|threads.*)$' | tee "$out/tour.log" || status=1
for route in GET_/api/v2/me/inbox/dismissed 'GET_/api/v2/me/inbox/dismissed/{kind}/{id}' POST_/api/v2/me/inbox/mute; do
  grep -Fq "PASS: TestV2RouteTour/contract/$route (" "$out/tour.log" || { echo "FAILED or UNKNOWN: tour $route"; status=1; }
done
printf 'INBOX_CALLERS parts=%d status=%d\n' "${#targets[@]}" "$status"
exit "$status"
