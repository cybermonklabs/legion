# shellcheck shell=bash
# shellcheck disable=SC2154 # cluster.test.sh, which sources this file, sets tmp, ns, fake, public_projects, embed_args and replay_mix_file, and its replay_mix_setup sets run and run_dir

LOADTEST_IMAGE_DOCKERFILE=packages/envoy/docker/loadtest.Dockerfile

loadtest_image_tree() {
  local tree=$1 repo line text="" stage=false copied=0 dest src match
  local -a words srcs
  repo=$(cd -- "$here/../../../.." && pwd)
  local dockerfile=$repo/$LOADTEST_IMAGE_DOCKERFILE
  [ -f "$dockerfile" ] || {
    echo "loadtest_image_tree: no $dockerfile" >&2
    return 1
  }
  while IFS= read -r line || [ -n "$line" ]; do
    [[ ! $line =~ ^[[:space:]]*# ]] || continue
    text+=" $line"
    if [[ $text == *\\ ]]; then
      text=${text%\\}
      continue
    fi
    read -ra words <<<"$text"
    text=""
    ((${#words[@]} > 0)) || continue
    case ${words[0]^^} in
      FROM)
        ! $stage || break
        [[ ${words[-2]^^} != AS || ${words[-1]} != loadtest ]] || stage=true
        ;;
      ADD)
        ! $stage || {
          echo "loadtest_image_tree: the loadtest stage of $dockerfile holds an ADD, which it does not lay out: ${words[*]}" >&2
          return 1
        }
        ;;
      COPY)
        $stage || continue
        srcs=()
        for src in "${words[@]:1}"; do
          case $src in
            --from=*) continue 2 ;;
            --*) ;;
            \[*)
              echo "loadtest_image_tree: a COPY of the loadtest stage in the JSON form, which it does not read: ${words[*]}" >&2
              return 1
              ;;
            *) srcs+=("$src") ;;
          esac
        done
        ((${#srcs[@]} >= 2)) || {
          echo "loadtest_image_tree: a COPY of the loadtest stage names no source and destination: ${words[*]}" >&2
          return 1
        }
        dest=${srcs[-1]}
        unset 'srcs[-1]'
        [[ $dest == /* ]] || {
          echo "loadtest_image_tree: a COPY of the loadtest stage to $dest, not an absolute path: ${words[*]}" >&2
          return 1
        }
        for src in "${srcs[@]}"; do
          # shellcheck disable=SC2086 # a COPY source is a pattern, which docker expands
          for match in "$repo"/$src; do
            [ -e "$match" ] || {
              echo "loadtest_image_tree: the checkout holds no $src, which a COPY of the loadtest stage names" >&2
              return 1
            }
            if [ -d "$match" ]; then
              mkdir -p -- "$tree$dest" && cp -R -- "$match/." "$tree$dest/"
            elif [[ $dest == */ ]] || ((${#srcs[@]} > 1)); then
              mkdir -p -- "$tree$dest" && cp -- "$match" "$tree${dest%/}/"
            else
              mkdir -p -- "$tree${dest%/*}" && cp -- "$match" "$tree$dest"
            fi || return 1
            copied=$((copied + 1))
          done
        done
        ;;
    esac
  done <"$dockerfile"
  ((copied > 0)) || {
    echo "loadtest_image_tree: $dockerfile has no loadtest stage that copies a file of the checkout" >&2
    return 1
  }
}

run_cluster_at() {
  local self=$1
  shift
  set +e
  bash "$self" "$@" >"$tmp/out" 2>&1
  RC=$?
  set -e
}

part_background() {

local key start end_ stub run_at pgstop stub_at roll_at bg_at dep want bad flags
replay_mix_setup "$tmp/root-background"
run_cluster replay-mix --namespace "$ns" b1 --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix exited $RC: $(cat "$tmp/out")"
start=$(grep '^background-start-b1 ' "$fake/runner-starts") || fail "replay-mix counted no owed work at the window's start"
end_=$(grep '^background-end-b1 ' "$fake/runner-starts") || fail "replay-mix counted no owed work at the window's end"
[[ $start == *"/work/loadgen background -phase start -multiple 1 -out /work/steps/b1/background-start.json -pg-file /work/secrets/background-start-b1."* ]] ||
  fail "the start's count is not loadgen background -phase start -multiple 1 on the copy's DSN by file: $start"
[[ $end_ == *"/work/loadgen background -phase end -multiple 1 -out /work/steps/b1/background-end.json -pg-file /work/secrets/background-end-b1."* ]] ||
  fail "the end's count is not loadgen background -phase end -multiple 1: $end_"
for want in "$start" "$end_"; do
  [[ $want == *"/pg-url -nats nats://nats.$ns.svc:4222" ]] ||
    fail "the count does not read the copy's NATS (-nats nats://nats.$ns.svc:4222 after -pg-file): $want"
done
bg_at=$(rline2 'background-start-b1' 'sh -c name='); run_at=$(rline 'run -source mix'); pgstop=$(rline2 pg-b1 'kill -TERM')
end_at=$(rline2 'background-end-b1' 'sh -c name=')
{ [ -n "$bg_at" ] && [ -n "$end_at" ] && ((bg_at < run_at && pgstop < end_at)); } ||
  fail "the counts are not at the window's start and end (start $bg_at, run $run_at, pg-statements stop $pgstop, end $end_at)"
grep -q '^stub-embed-b1 ' "$fake/runner-starts" || fail "a run without --background-multiple started no stub embedder"

base=$(wc -l <"$fake/kubectl.log")
run_cluster replay-mix --namespace "$ns" bm --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m \
  "${embed_args[@]}"
((RC == 0)) || fail "replay-mix with the stub embedder's flags exited $RC: $(cat "$tmp/out")"
key=$(jq -r '.secrets.stub_embed_key // empty' "$run_dir/state.json")
[[ $key =~ ^[0-9a-f]{64}$ ]] || fail "state.json holds no stub embedder key"
jq -e '.stub_embed == {answer_time: "fallback", latency: "250ms", why: "no record of production'"'"'s embedding calls holds the test'"'"'s day"}' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not record the stub embedder's answer time: $(jq -c .stub_embed "$run_dir/state.json")"
stub=$(grep '^stub-embed-bm ' "$fake/runner-starts") || fail "replay-mix started no stub embedder"
[[ $stub == *"/work/loadgen stub-embed -listen 0.0.0.0:8443 -host stub-embed.$ns.svc -cert-out /work/stub-embed/bm/cert.pem -pair /work/stub-embed/pair.pem -no-record no record of production's embedding calls holds the test's day -latency 250ms -documents-latency 100ms -key-file /work/secrets/stub-embed-bm."*"/stub-embed-key"* ]] ||
  fail "the stub embedder is not loadgen stub-embed at --embed-no-record's fallback of 250ms, each document embedding call at 100ms, with its key by file: $stub"
grep -qE "^stub-embed-bm stub-embed-key 600 700 $key\$" "$fake/runner-credentials" ||
  fail "the stub embedder read no key of mode 600 in a directory of mode 700 holding the run's key: $(grep stub-embed "$fake/runner-credentials")"
for f in kubectl.log kubectl-calls.log runner-starts; do
  ! grep -qF -- "$key" "$fake/$f" || fail "the stub embedder's key is on a command line ($f)"
done
grep -qxF "  STUB_EMBED_KEY: $key" "$fake/applied.yaml" || fail "the run's Secret does not hold the stub embedder's key"
selects "$(doc_of Service stub-embed)" "$(printf '  template:\n    metadata:\n      labels:\n        dispatch-loadtest/run: %s\n        dispatch-loadtest/role: runner\n' "$run")" ||
  fail "the Service stub-embed does not select the runner pod: $(doc_of Service stub-embed)"
{ grep -qF '"name": "stub-embed-cert"' "$fake/applied.yaml" && grep -qF 'BEGIN CERTIFICATE' "$fake/applied.yaml"; } ||
  fail "the stub embedder's certificate did not go into ConfigMap stub-embed-cert"
dep=$(doc_of Deployment dispatch)
for want in '              value: azure' "              value: https://stub-embed.$ns.svc" '              value: "embed-v-4-0"' '        - ip: "10.96.0.79"' "          hostnames: [\"stub-embed.$ns.svc\"]" '              value: /var/run/stub-embed/cert.pem' \
  '                  key: STUB_EMBED_KEY' '            name: stub-embed-cert' '  replicas: 1'; do
  grep -qxF -- "$want" <<<"$dep" || fail "the Deployment dispatch rolled to the embedder lacks '$want': $dep"
done
stub_at=$(rline2 'stub-embed-bm' 'sh -c name='); roll_at=$(awk -v s="${stub_at:-0}" 'NR > s && /rollout status deployment\/dispatch/ { print NR; exit }' "$fake/kubectl.log")
bg_at=$(rline2 'background-start-bm' 'sh -c name='); run_at=$(awk -v b="$base" 'NR > b && /run -source mix/ { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$stub_at" ] && [ -n "$roll_at" ] && [ -n "$bg_at" ] && [ -n "$run_at" ] && ((stub_at < roll_at && roll_at < bg_at && bg_at < run_at)); } ||
  fail "the order is not the stub embedder, the roll to it, the start's count, the run (stub $stub_at, roll $roll_at, count $bg_at, run $run_at)"
for want in "background-start-bm .*-phase start -multiple 1 -out /work/steps/bm/background-start.json" "background-end-bm .*-phase end -multiple 1 -out /work/steps/bm/background-end.json"; do
  grep -qE -- "^$want" "$fake/runner-starts" || fail "replay-mix did not count at multiple 1: $(grep '^background-' "$fake/runner-starts")"
done
grep -qx 'stub-embed-bm' "$fake/runner-stops" || fail "the stub embedder was not stopped at the run's end"

FAKE_RC_FAIL_JOB=background-start-bs run_cluster replay-mix --namespace "$ns" bs --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 "${embed_args[@]}" \
  --mix-hour day --duration 1m
{ ((RC == 0)) && grep -qF 'so the report has no start count' "$tmp/out"; } || fail "a count at multiple 1 that failed stopped the run: $(cat "$tmp/out")"

for bad in "--background-multiple 0 --embed-no-record none --stub-embed-latency 1s|--background-multiple '0' is not a whole number from 1 to 100" \
  "--embed-no-record none --stub-embed-latency fast|--stub-embed-latency 'fast' is not a whole number of ms or s above 0"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster replay-mix --namespace "$ns" bad --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "replay-mix took ${bad%%|*}: $(cat "$tmp/out")"
done
[ ! -d "$run_dir/steps/bad" ] || fail "a refused replay-mix made its step directory"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the background runs exited $RC: $(cat "$tmp/out")"
pass "replay-mix counts each loop's owed work at the window's start and end (loadgen background -multiple 1, on the copy's DSN by file and its NATS); it first starts the stub embedder at its stated answer time with the run's key by file, rolls Dispatch to it, counts, and stops the stub at the end; a count that fails does not stop the run; malformed background flags are refused by name before anything is applied"
}

part_background_vectors() {
local dep want counts before_at after_at roll_at run_at
replay_mix_setup "$tmp/root-background-dump"
FAKE_COPY_VECTORS="models.example.test embed-v-9" run_cluster replay-mix --namespace "$ns" bd --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day \
  --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix on a copy whose vectors another host made exited $RC: $(cat "$tmp/out")"
dep=$(doc_of Deployment dispatch)
for want in '              value: https://models.example.test' '              value: "embed-v-9"' '        - ip: "10.96.0.79"' '          hostnames: ["models.example.test"]'; do
  grep -qxF -- "$want" <<<"$dep" || fail "the Deployment dispatch on that copy lacks '$want', so its servers would drop the copy's vectors: $dep"
done
grep '^stub-embed-bd ' "$fake/runner-starts" | grep -qF -- '-host models.example.test ' || fail "the stub embedder's certificate does not cover the copy's embedder host"
counts=$(cut -d' ' -f2- "$fake/copy-vectors-runs" | grep -oE 'phase (before|after)' | tr '\n' ' ')
[ "$counts" = "phase before phase after " ] || fail "the copy's vectors were not counted once before the servers' embedder and once after the window: $counts"
before_at=$(grep -E '^[0-9]+ ' "$fake/copy-vectors-runs" | head -n1 | cut -d' ' -f1); after_at=$(grep -E '^[0-9]+ ' "$fake/copy-vectors-runs" | tail -n1 | cut -d' ' -f1)
roll_at=$(awk -v b="$base" 'NR > b && /rollout status deployment\/dispatch/ { print NR; exit }' "$fake/kubectl.log"); run_at=$(rline 'run -source mix')
{ [ -n "$before_at" ] && [ -n "$roll_at" ] && [ -n "$run_at" ] && ((before_at < roll_at && run_at < after_at)); } ||
  fail "the copy's vectors were not counted before the roll to the embedder and again after the window (counts at $before_at and $after_at, roll $roll_at, run $run_at)"
! grep -qF models.example.test "$tmp/out" || fail "replay-mix prints the copy's embedder host: $(grep -F models.example.test "$tmp/out")"
base=$(wc -l <"$fake/kubectl.log")
run_cluster replay-mix --namespace "$ns" bd2 --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "a second replay-mix on that copy exited $RC: $(cat "$tmp/out")"
before_at=$(awk '/-step \/work\/steps\/bd2 -phase before/ { print $1; exit }' "$fake/copy-vectors-runs")
after_at=$(awk '/-step \/work\/steps\/bd2 -phase after/ { print $1; exit }' "$fake/copy-vectors-runs")
roll_at=$(awk -v b="$base" 'NR > b && /rollout status deployment\/dispatch/ { print NR; exit }' "$fake/kubectl.log"); run_at=$(rline 'run -source mix')
{ [ -n "$before_at" ] && [ -n "$after_at" ] && [ -n "$roll_at" ] && [ -n "$run_at" ] && ((base < before_at && before_at < roll_at && run_at < after_at)); } ||
  fail "a second replay-mix on the copy did not count its vectors before its own roll and again after its window, so its void.embed.vectors_dropped would be unmeasured (counts at $before_at and $after_at, roll $roll_at, run $run_at): $(cat "$fake/copy-vectors-runs")"
{ grep '^stub-embed-bd2 ' "$fake/runner-starts" | grep -qF -- '-host models.example.test ' &&
  grep -qxF '              value: https://models.example.test' <<<"$(doc_of Deployment dispatch)"; } ||
  fail "a second replay-mix whose count named no host did not keep the host the copy's first run read into state.json"
replay_mix_setup "$tmp/root-background-elsewhere"
FAKE_EMBED_RESOLVES=203.0.113.9 run_cluster replay-mix --namespace "$ns" be --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
{ ((RC != 0)) && grep -qF "resolves its embedder's host to '203.0.113.9'" "$tmp/out" && ! grep -qE '^(stub-legion|replay-mix)-be ' "$fake/runner-starts"; } ||
  fail "a server that resolves its embedder's host elsewhere took load (exit $RC): $(cat "$tmp/out")"
pass "every replay-mix of a copy starts the stub embedder under the host and deployment that made the copy's vectors, counts the copy's vectors before its roll and after its window, keeping the host the copy's first run read, and sends no load unless each server resolves the embedder's host to the stub"
}

# Whether a server of the pod POD starts where getent answers READING for its embedder's host: each container that
# ends before the servers start has to end with no error.
server_starts() {
  local pod=$1 reading=$2 container word argv
  while IFS= read -r container; do
    argv=()
    while IFS= read -r word; do argv+=("$(base64 -d <<<"$word")"); done < <(jq -r '(.command + .args)[] | @base64' <<<"$container")
    FAKE_GETENT=$reading PATH=$tmp/getent-bin:$real_path "${argv[@]}" >"$tmp/init" 2>&1 || return 1
  done < <(jq -c '.initContainers[]? | select(.name == "embedder-host")' <<<"$pod")
}

part_embedder_host() {

local pod reading count_at stub_at roll_at run_at stop_at after_at
replay_mix_setup "$tmp/root-embedder-host"
FAKE_COPY_VECTORS="models.example.test embed-v-9" run_cluster replay-mix --namespace "$ns" eh --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day \
  --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix on a copy whose vectors another host made exited $RC: $(cat "$tmp/out")"

pod=$(sql_proxy_pod Deployment dispatch "$fake/applied.yaml") || fail "the Deployment dispatch does not parse as YAML"
mkdir -p "$tmp/getent-bin"
cat >"$tmp/getent-bin/getent" <<'SH'
#!/bin/sh
[ "$*" = "hosts models.example.test" ] && [ -n "$FAKE_GETENT" ] || exit 2
printf '%b' "$FAKE_GETENT"
SH
chmod +x "$tmp/getent-bin/getent"
for reading in '203.0.113.9     models.example.test\n' '10.96.0.79      models.example.test\n203.0.113.9     models.example.test\n' ''; do
  ! server_starts "$pod" "$reading" || fail "Dispatch starts, and its embed queue with it, where its embedder's host leads to '$reading', not to the stand-in's 10.96.0.79 alone"
  ! grep -qF models.example.test "$tmp/init" || fail "the check prints the embedder's host: $(cat "$tmp/init")"
done
server_starts "$pod" '10.96.0.79      models.example.test\n' || fail "Dispatch does not start where its embedder's host leads to the stand-in: $(cat "$tmp/init")"
jq -e '.initContainers[0] as $c | $c.image == .containers[0].image and ($c.resources | .requests == .limits and .requests.memory != null)
    and $c.terminationMessagePolicy == "FallbackToLogsOnError"' <<<"$pod" >/dev/null ||
  fail "the check does not run the server's image, asks for nothing of the quota, or leaves its reason out of the pod's status: $(jq -c '.initContainers[0]' <<<"$pod")"
embedder_waits "replay-mix" dispatch

count_at=$(awk 'NR == 1 { print $1 }' "$fake/copy-vectors-runs") after_at=$(awk 'NR == 2 { print $1 }' "$fake/copy-vectors-runs")
stub_at=$(rline2 'stub-embed-eh' 'sh -c name=') run_at=$(rline 'run -source mix')
roll_at=$(awk -v b="$base" 'NR > b && /rollout status deployment\/dispatch/ { print NR; exit }' "$fake/kubectl.log")
stop_at=$(awk -v r="${run_at:-0}" 'NR > r && /scale deployment dispatch --replicas 0/ { print NR; exit }' "$fake/kubectl.log")
in_order "count-before=$count_at" "stand-in=$stub_at" "first-roll=$roll_at" "load=$run_at" "servers-stopped=$stop_at" "count-after=$after_at"

replay_mix_setup "$tmp/root-embedder-identities"
FAKE_COPY_VECTORS_FAIL="the copy's vectors are of 2 identities, 3 of a43cd4fbbbfb, 1 of df5967d34238" \
  run_cluster replay-mix --namespace "$ns" er --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
{ ((RC != 0)) && grep -qF '2 identities, 3 of a43cd4fbbbfb, 1 of df5967d34238' "$tmp/out" &&
  grep -qF 'so no server was given an embedder and no load was sent' "$tmp/out"; } ||
  fail "replay-mix on a copy whose vectors two embedders made exited $RC, or gives no counts: $(cat "$tmp/out")"
! grep -qE '^(stub-embed|replay-mix)-er ' "$fake/runner-starts" && [ -z "$(rline 'rollout status deployment/dispatch')" ] ||
  fail "replay-mix on a copy whose vectors two embedders made started the stand-in, a server or the load"
pass "a run counts the copy's vectors, starts the stand-in under the host that made them, then rolls the servers, each of which starts only where that host leads to the stand-in, then sends load, and counts again once the servers stopped; a copy of two identities is refused with its counts before any of it"
}

prewindow_setup() {
fake_image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})
rates=$tmp/prewindow-webhook-rates.json utc_rates=$tmp/prewindow-webhook-rates-utc.json bgbase=$tmp/prewindow-background-base.json
jq -n '{from: "2026-11-30T04:00:00Z", to: "2026-12-01T04:00:00Z", source: "the relay'"'"'s access lines of POST /webhook/github", lines: 24,
  deliveries: [{event: "check_run", action: "completed", count: 24, hours: [range(24) | 1]}]}' >"$rates"
jq '.from = "2026-11-30T00:00:00Z" | .to = "2026-12-01T00:00:00Z"' "$rates" >"$utc_rates"
jq -n '{phase: "start", multiple: 1, at: "2026-12-20T10:00:00Z", loops: [{loop: "outbox publisher", owed: 200, unit: "events"}]}' >"$bgbase"
replay_mix_setup "$tmp/root-prewindow" --layout split --api-replicas 2 --github-fake sample --github-fake-image "$fake_image" \
  --merge-window-no-record "the test's merge window worker has no record of the day"
split_pods
export FAKE_FAST_SLEEP="$FAKE_FAST_SLEEP 1 10"
hook=$(jq -r .secrets.github_webhook_secret "$run_dir/state.json")
{ jq '.github_fake.merge_group_cancels = "cybermonklabs/legion/ci.yaml"' "$run_dir/state.json" >"$tmp/prewindow-state.json" &&
  mv "$tmp/prewindow-state.json" "$run_dir/state.json"; } || fail "could not name the copy's merge-group cancel in state.json"
}

part_prewindow() {

local fake_image rates utc_rates bgbase hook got want at prev steps cancels f image=$tmp/loadtest-image
prewindow_setup
loadtest_image_tree "$image" || fail "could not lay out the loadtest image's files in $image"
FAKE_COPY_SOURCE=seed run_cluster_at "$image/usr/local/bin/cluster.sh" replay-mix --namespace "$ns" pw --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m "${embed_args[@]}" \
  --merges-per-day 100 --webhook-rates "$rates" --background-multiple 10 --phase-duration 5m --embed-pending 1500 --background-base "$bgbase" --phase-pending 300
((RC == 0)) || fail "replay-mix --background-multiple 10, run from the loadtest image's files alone, exited $RC: $(cat "$tmp/out")"

steps=(
  "replay's personal token|$(rline 'loadgen mix-credentials')"
  "delivery settings|$(rline 'loadgen delivery-settings')"
  "file store's rewrite|$(rline 'file-store-rewrite -pg-file')"
  "Legion stand-in's settings|$(rline 'loadgen legion-settings')"
  "the pull request subscribers|$(rline2 "secrets='/work/secrets/pr-subscribers-pw." 'sh -c name=')"
  "step 0's count|$(rline2 "secrets='/work/secrets/background-before-pw." 'sh -c name=')"
  "step 1's drain|$(rline2 "secrets='/work/secrets/background-drain-pw." 'sh -c name=')"
  "step 2's hold of the Legion stand-in's publishing|$(rline "/loadgen/publishing?mode=hold")"
  "step 2's stop of the worker|$(rline 'scale deployment dispatch-worker --replicas 0')"
  "step 2's count|$(rline2 "secrets='/work/secrets/background-held-pw." 'sh -c name=')"
  "step 3's writes|$(rline2 "secrets='/work/secrets/phase-pw." 'sh -c name=')"
  "step 3's Legion copies|$(rline "/loadgen/publishing?mode=phase&copies=10&for=5m")"
  "step 3's webhook sender|$(rline2 "secrets='/work/secrets/webhooks-phase-pw." 'sh -c name=')"
  "step 3's end, a hold of the Legion stand-in's publishing again|$(awk '$1 == "hold" { n++; if (n == 2) { print $2; exit } }' "$fake/legion-publishing")"
  "phase.json into the runner|$(rline ':/work/steps/pw/phase.json')"
  "steps 5 and 6's raise and count|$(rline2 "secrets='/work/secrets/background-start-pw." 'sh -c name=')"
  "step 7's start of the worker|$(rline 'scale deployment dispatch-worker --replicas 1')"
  "step 7's Legion window|$(rline "/loadgen/publishing?mode=window")"
  "the window's run|$(rline2 "secrets='/work/secrets/replay-mix-pw." 'sh -c name=')"
  "the window's webhook sender|$(rline2 "secrets='/work/secrets/webhooks-pw." 'sh -c name=')"
  "the read of the window's attribution passes|$(rline '/work/loadgen attribution-passes ')"
  "judge-input|$(rline 'loadgen judge-input')"
)
prev=0
for at in "${steps[@]}"; do
  { [ -n "${at#*|}" ] && ((${at#*|} > prev)); } || fail "the pre-window phase's ${at%%|*} is not after what comes before it (kubectl.log lines: ${steps[*]})"
  prev=${at#*|}
done
got=$(awk -v a="$(rline2 "secrets='/work/secrets/background-before-pw." 'sh -c name=')" -v z="$(rline2 "secrets='/work/secrets/replay-mix-pw." 'sh -c name=')" \
  'NR > a && NR < z && index($0, "scale deployment dispatch --replicas ")' "$fake/kubectl.log")
[ -z "$got" ] || fail "the pre-window phase ran step 4, scaling the api and rooms pods' Deployment dispatch: $got"
got=$(awk -v b="$base" 'NR > b && (index($0, "drive-x7k2p") || index($0, "/work/loadgen open-docs"))' "$fake/kubectl.log")
{ [ -z "$got" ] && [ ! -e "$fake/drive-job.log" ]; } ||
  fail "the pre-window phase ran the open-documents drive or listed the copy's documents for it: $got $(cat "$fake/drive-job.log" 2>/dev/null)"
got=$(awk -v b="$base" 'NR > b && (index($0, "/work/loadgen phase-probe") || index($0, "/work/phase-run.sock") || index($0, "/work/phase-webhooks.sock"))' "$fake/kubectl.log")
[ -z "$got" ] || fail "the pre-window phase ran a receipt probe or read the Legion stand-in's receipt record: $got"
for f in phase-rooms phase-rooms.json phase-probes phase-legion.json; do
  { [ ! -e "$run_dir/steps/pw/$f" ] && [ ! -e "$fake/runner/work/steps/pw/$f" ]; } ||
    fail "the pre-window phase wrote $f, a record of the drive, the receipt probes or the Legion stand-in's receipts"
done
got=$(grep '^replay-mix-pw ' "$fake/runner-starts") || fail "the window ran no loadgen run"
[[ $got == *" -attribution-stage 120 -attribution-repos cybermonklabs/legion,theorem-labs/agent-infra "* ]] ||
  fail "the window's run on a seed's copy does not stage 120 stored pull requests in the merge window repositories as its window opens: $got"
! grep -qF 'loadgen attribution-stage' "$fake/kubectl.log" || fail "a job of its own stages the attribution pass, outside the window's run"
grep -qF "replay-mix pw: the run stages 120 stored pull requests for delivery reconcile's next attribution pass as its window opens" "$tmp/out" ||
  fail "the run does not say it stages 120 stored pull requests"
# shellcheck disable=SC2016 # "$f" is the runner's own shell variable, matched as written.
grep -qxF -- '-pg-file "$f" -step /work/steps/pw sh' "$fake/attribution-passes-runs" ||
  fail "the window's attribution passes were not read into the step on the copy's DSN: $(cat "$fake/attribution-passes-runs" 2>/dev/null)"
[ "$(grep -c '^background-start-pw ' "$fake/runner-starts")" = 1 ] || fail "the window's start was counted again after the phase counted it: $(grep '^background-start-pw ' "$fake/runner-starts")"

cancels=$(jq -r '.github_fake.merge_group_cancels // ""' "$run_dir/state.json")
[ -n "$cancels" ] || fail "the run's copy names no merge-group cancel, so its counts carry none to test: $(jq -c .github_fake "$run_dir/state.json")"
for want in "-phase before -multiple 10 -url http://dispatch.$ns.svc:8766 -token-file /work/secrets/background-before-pw." \
  "-phase drain -multiple 10 -url http://dispatch.$ns.svc:8766 -token-file /work/secrets/background-drain-pw." \
  "-phase held -multiple 10 -out /work/steps/pw/background-held.json -pg-file /work/secrets/background-held-pw." \
  "-phase start -multiple 10 -before /work/steps/pw/background-before.json -held /work/steps/pw/background-held.json -phase-record /work/steps/pw/phase.json -out /work/steps/pw/background-start.json -pg-file /work/secrets/background-start-pw."; do
  got=$(grep -F -- "/work/loadgen background $want" "$fake/runner-starts") || fail "the phase ran no loadgen background $want: $(grep '^background-' "$fake/runner-starts")"
  [[ $got == *"/pg-url -nats nats://nats.$ns.svc:4222 -merge-group-cancels $cancels" ]] ||
    fail "the phase's count does not read the copy's NATS with the merge-group cancels its Dispatch runs ($cancels): $got"
done
grep -qF -- '-out /work/steps/pw/background-drain.json' <<<"$(grep '^background-drain-pw ' "$fake/runner-starts")" || fail "step 1 writes no background-drain.json"
grep -qE -- " -copy /work/copy/copy.json -api-pods [1-9][0-9]* -embed-pending 1500 -embed-floor 0 -out /work/steps/pw/background-before.json " <<<"$(grep '^background-before-pw ' "$fake/runner-starts")" ||
  fail "step 0 names not the copy's copy.json, no api pod count, no pending target or, on a seed's copy, whose seed was embedded before the copy, not the floor of 0: $(grep '^background-before-pw ' "$fake/runner-starts")"
grep -qF "replay-mix pw: the pre-window phase at multiple 10, T 5m, step 0's target 1500 pending embeddings above its floor of 0: a seed copy, embedded before the copy" "$tmp/out" ||
  fail "the phase does not name step 0's floor of 0 on a seed's copy and why: $(grep -F 'pre-window phase at' "$tmp/out")"
[ "$(cut -d' ' -f1 "$fake/legion-publishing" | tr '\n' ' ')" = "hold phase&copies=10&for=5m hold window " ] ||
  fail "the Legion stand-in was not told hold, the phase's copies, a joining hold and the window, in that order: $(cat "$fake/legion-publishing" 2>/dev/null)"

got=$(grep '^phase-pw ' "$fake/runner-starts") || fail "step 3 started no loadgen run"
for want in "/work/loadgen run -source mix " " -out /work/steps/pw/phase " " -mix /work/steps/pw/mix-2026-11-30.json " \
  " -mix-hour peak -rate-multiple 1 -session-multiple 1 " " -duration 5m " " -phase-copies 10 " " -step-parts webhooks " \
  " -merges-per-day 100 -merge-heads /work/copy/seeded-heads.json -merge-settings /work/copy/delivery-settings.json -github-fake http://github-fake.$ns.svc:9022 "; do
  [[ $got == *"$want"* ]] || fail "step 3's loadgen run lacks '$want': $got"
done
[[ $got != *-phase-probe* ]] || fail "step 3's loadgen run waits for a receipt probe the phase does not run: $got"
got=$(grep '^webhooks-phase-pw ' "$fake/runner-starts") || fail "step 3 started no webhook sender"
[[ $got == *"/work/loadgen webhooks -listener http://listener.$ns.svc:9020/webhook/github -secret-file /work/secrets/webhooks-phase-pw."*"/github-webhook-secret -rates /work/steps/pw/webhook-rates.json -heads /work/copy/seeded-heads.json -copy /work/copy/copy.json -mix /work/steps/pw/mix-2026-11-30.json -subscribed /work/steps/pw/pr-subscribers.json -hour peak -duration 5m -phase-copies 10 -out /work/steps/pw/phase/webhooks.json" ]] ||
  fail "step 3's webhook sender is not loadgen webhooks at the run's hour for T, each delivery 10 times, on the subscribed pull requests, into the phase's directory: $got"
got=$(grep '^webhooks-pw ' "$fake/runner-starts") || fail "the window started no webhook sender"
[[ $got == *" -subscribed /work/steps/pw/pr-subscribers.json -hour peak -duration 6470s -rate-multiple 10 -nats nats://nats.$ns.svc:4222 -out /work/steps/pw/webhooks.json" ]] ||
  fail "the window's webhook sender may not send for as long as loadgen run may take (its lists' 3600 s, the warm-up's 30, the window's 120, 20 and 2700), at the run's multiple, on the subscribed pull requests, reading what waits on the copy's NATS: $got"
at=$(awk -v b="$base" 'NR > b && index($0, "cat /work/logs/replay-mix-pw.rc") { n = NR } END { print n }' "$fake/kubectl.log")
prev=$(rline2 'kill -TERM' ' sh webhooks-pw')
got=$(awk -v b="${prev:-0}" 'b > 0 && NR > b && index($0, "cat /work/logs/webhooks-pw.rc") { print NR; exit }' "$fake/kubectl.log")
want=$(rline '/work/loadgen judge-input')
{ [ -n "$at" ] && [ -n "$prev" ] && [ -n "$got" ] && [ -n "$want" ] && ((at < prev && prev < got && got < want)); } ||
  fail "the order is not the end of loadgen run, the sender's SIGTERM, the wait for its end, the reading of the step's files (kubectl.log lines: ${at:-none}, ${prev:-none}, ${got:-none}, ${want:-none})"
{ [ "$(grep -cx webhooks-pw "$fake/runner-stops")" = 1 ] && ! grep -qF 'job webhooks-pw: the wait is past its deadline' "$tmp/out"; } ||
  fail "the window's sender was not stopped once, by the end of the run: $(grep -F webhooks-pw "$tmp/out")"
! grep -qx webhooks-phase-pw "$fake/runner-stops" || fail "a phase's sender that ended by its own T was sent a SIGTERM"
got=$(grep '^pr-subscribers-pw ' "$fake/runner-starts") || fail "replay-mix started no loadgen pr-subscribers"
[[ $got == *"/work/loadgen pr-subscribers -listener http://listener.$ns.svc:9020 -listener-token-file /work/secrets/pr-subscribers-pw."*"/listener-token -nats nats://nats.$ns.svc:4222 -heads /work/copy/seeded-heads.json -copy /work/copy/copy.json -multiple 10 -out /work/steps/pw/pr-subscribers.json" ]] ||
  fail "the subscribers are not loadgen pr-subscribers at the run's multiple on the seeded heads with the listener's token by file: $got"
grep -qx 'pr-subscribers-pw' "$fake/runner-stops" || fail "replay-mix did not stop loadgen pr-subscribers: $(cat "$fake/runner-stops" 2>/dev/null)"
got=$(grep '^replay-mix-pw ' "$fake/runner-starts") || fail "the window ran no loadgen run"
[[ $got == *" -step-parts pod_restarts,pg_statements,hub_store,layout,background,stand_ins,bus_stream,ci_lane,outbox,pr_subscribers,phase,webhooks,attribution "* ]] ||
  fail "the window's run does not declare each harness part, including the CI lane, the outbox, the phase, webhook sender and, on a seed's copy, the attribution pass: $got"
[[ $got != *-phase-copies* ]] || fail "the window's run sends copies of each write: $got"
for want in webhooks-phase-pw webhooks-pw; do
  grep -qE "^$want github-webhook-secret 600 700 $hook\$" "$fake/runner-credentials" ||
    fail "the sender $want read no webhook secret of mode 600 in a directory of mode 700 holding the listener's: $(grep webhook "$fake/runner-credentials")"
done
! grep -qF -- "$hook" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/runner-starts" "$tmp/out" 2>/dev/null || fail "the webhook secret is on a recorded command line or in the output"
{ cmp -s "$rates" "$fake/runner/work/steps/pw/webhook-rates.json" && cmp -s "$bgbase" "$fake/runner/work/steps/pw/background-base.json"; } ||
  fail "replay-mix did not put --webhook-rates and --background-base into the runner's step directory"

jq -e --slurpfile st "$run_dir/state.json" --argjson mix "$(jq -n --arg f "${replay_mix_file##*/}" --arg s "$(sha256sum "$replay_mix_file" | cut -d' ' -f1)" '{file: $f, sha256: $s}')" '$st[0].stub_embed != null
  and . == {multiple: 10, duration: "5m", embed_pending: 1500, embed_floor: 0, embed_floor_why: "a seed copy, embedded before the copy", stub_embed: $st[0].stub_embed, pods: [], mix: $mix}' \
  "$run_dir/steps/pw/phase.json" >/dev/null ||
  fail "phase.json does not keep M, T, the target, the floor and why and state.json's stub embedder record and the phase's mix by its SHA-256 with an empty list of pods and no cutoff, clock or probe: $(cat "$run_dir/steps/pw/phase.json" 2>/dev/null)"
cmp -s "$run_dir/steps/pw/phase.json" "$fake/runner/work/steps/pw/phase.json" || fail "phase.json did not reach the runner's step directory"
{ grep -qF 'rollout.json phase.json background-before.json background-drain.json background-held.json background-base.json webhooks.json' "$fake/kubectl.log" &&
  grep -qF ' outbox-healthz.json outbox-watch.jsonl goroutines-*.log ' "$fake/kubectl.log" && grep -qF 'for f in phase-rooms.json phase-legion.json phase/meta.json ' "$fake/kubectl.log" &&
  grep -qE '^pw [^ ]+ .* background-start\.json background-end\.json( |$)' "$fake/job-files-runs"; } ||
  fail "replay-mix does not ship the phase's files and the window sender's record with the step's files"

! grep -qF -- ' server-log-read -dir /var/run/server-log -timestamps -since-time=' "$fake/kubectl.log" || fail "a pre-window phase that passed read the Dispatch pods' logs"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the pre-window run exited $RC: $(cat "$tmp/out")"
pass "replay-mix --background-multiple, run from the loadtest image's files alone, runs the pre-window phase's steps 0 to 3 and 5 to 7 in order before the window: the counts at M on the copy's DSN by file and its NATS, step 0's floor 0 on a seed's copy, the worker stopped for step 2's count, step 3's writes and the merges each sent M times with the webhook sender sending each delivery M times on the listener's secret by file, the Legion stand-in's copies held again once they end, phase.json (M, T, the target, the floor and why, state.json's stub embedder record and an empty list of pods) put where judge-input reads, the raise and the start's count, the worker started, then the window with its sender at the run's multiple, whose run on a seed's copy stages 120 stored pull requests as its window opens (-attribution-stage) and declares the attribution part, and after it loadgen attribution-passes into the step; it runs no step 4, no open-documents drive and no receipt probe"
}

part_prewindow_failures() {

local fake_image rates utc_rates bgbase hook got mark deadline_err unbound_err settle_failed ci_read pod
prewindow_setup
deadline_err="cistore: the watch of the keys of #41 at $(printf 'b%.0s' {1..40}) ended before it delivered them all: context deadline exceeded"
unbound_err='NATS is not connected, so the CI record reader cannot be bound yet'
settle_failed='level=WARN msg="dispatch: settle the check states of an issue" issue=BGW-2 error="read whether BGW-2 exists: conn closed (SQLSTATE 57P01)"'
ci_read='level=WARN msg="dispatch: read the CI record of a head whose check states are owed; the issue is settled again later"'
printf '%s\n' \
  '2026-12-20T10:00:01.000000000Z time=2026-12-20T10:00:01.000Z level=INFO msg="dispatch: check states settled" issue=BGW-1 marks=1 events=0' \
  "2026-12-20T10:00:02.000000000Z time=2026-12-20T10:00:02.000Z $ci_read issue=BGW-4 repo=acme/app head=bbbb error=\"$deadline_err\"" \
  "2026-12-20T10:00:04.000000000Z time=2026-12-20T10:00:04.000Z $settle_failed" \
  '2026-12-20T10:00:05.000000000Z time=2026-12-20T10:00:05.000Z level=WARN msg="dispatch: refresh the term statistics" error=x' >"$fake/podlog.dispatch-a1"
printf '%s\n' \
  "2026-12-20T10:00:01.500000000Z time=2026-12-20T10:00:01.500Z $ci_read issue=BGW-5 repo=acme/app head=cccc error=\"$deadline_err\"" \
  "2026-12-20T10:00:06.000000000Z time=2026-12-20T10:00:06.000Z $ci_read issue=BGW-6 repo=acme/app head=eeee error=\"$unbound_err\"" >"$fake/podlog.dispatch-worker-w1"
mark=$(wc -l <"$fake/kubectl.log")
FAKE_RC_FAIL_JOB=background-drain-pf run_cluster replay-mix --namespace "$ns" pf --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 "${embed_args[@]}" \
  --mix-hour peak --duration 2m --background-multiple 10 --phase-duration 5m --embed-pending 1500 --webhook-no-record "the test's day holds no delivery"
{ ((RC != 0)) && grep -qF 'replay-mix pf: the pre-window phase stopped at its count at drain: loadgen background -phase drain ended with 1' "$tmp/out"; } ||
  fail "a step 1 that failed did not stop the run naming it: exit $RC: $(tail -n 3 "$tmp/out")"
! grep -qE '^(background-held-pf|phase-pf|replay-mix-pf) ' "$fake/runner-starts" || fail "the run went on past a failed step 1: $(grep -- '-pf ' "$fake/runner-starts")"
! awk -v b="$mark" 'NR > b' "$fake/kubectl.log" | grep -q 'scale deployment dispatch-worker --replicas 0' || fail "the run stopped the worker after a failed step 1"
got=$(awk -v b="$mark" 'NR > b' "$fake/kubectl.log")
for pod in dispatch-a1 dispatch-a2 dispatch-worker-w1; do
  grep -qE -- "^-n $ns exec $pod -c envoy-dispatch -- /opt/loadgen/loadgen server-log-read -dir /var/run/server-log -timestamps -since-time=[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z\$" <<<"$got" ||
    fail "the failed count did not read $pod's log since the phase began in namespace $ns: $(grep -F " exec $pod " "$fake/kubectl.log")"
done
grep -qE "^cluster.sh: replay-mix pf: the check states settler's failures in the Dispatch pods' logs since the pre-window phase began at [0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z: 3 failed reads of a head's CI record and 1 other lines\$" "$tmp/out" ||
  fail "the failed count did not say it found 3 failed CI reads and 1 other line of the check states settler since the phase began: $(cat "$tmp/out")"
got=$run_dir/logs/settler-pf.log
printf '%s\n' "2026-12-20T10:00:01.500000000Z dispatch-worker-w1 time=2026-12-20T10:00:01.500Z $ci_read issue=BGW-5 repo=acme/app head=cccc error=\"$deadline_err\"" \
  "2026-12-20T10:00:02.000000000Z dispatch-a1 time=2026-12-20T10:00:02.000Z $ci_read issue=BGW-4 repo=acme/app head=bbbb error=\"$deadline_err\"" \
  "2026-12-20T10:00:04.000000000Z dispatch-a1 time=2026-12-20T10:00:04.000Z $settle_failed" \
  "2026-12-20T10:00:06.000000000Z dispatch-worker-w1 time=2026-12-20T10:00:06.000Z $ci_read issue=BGW-6 repo=acme/app head=eeee error=\"$unbound_err\"" | cmp - "$got" ||
  fail "$got does not hold the settler's four lines alone, in time order across the pods: $(cat "$got")"
grep -qF "replay-mix pf: those lines stand in $got of the pod $HOSTNAME; the SQLSTATE codes in them: SQLSTATE 57P01 in 1" "$tmp/out" ||
  fail "the failed count does not say where the lines stand and which SQLSTATE codes they hold: $(cat "$tmp/out")"
! grep -qE 'BGW-[0-9]|acme/app|conn closed|check states settled|refresh the term statistics' "$tmp/out" || fail "the failed count printed the text of a line: $(cat "$tmp/out")"
grep -qF 'ended with 1: fake runner log (see ' "$tmp/out" || fail "the failed count did not print the end of its own log: $(tail -n 3 "$tmp/out")"
identity_state '.from_snapshot = "copy-1"'
printf '%s\n' '2026-12-20T10:00:03.000000000Z time=2026-12-20T10:00:03.000Z level=WARN msg="dispatch: settle the check states of an issue" issue=BGW-7 error="settle PRIVATE-7159: ERROR: canceling statement (SQLSTATE 57014)"' >>"$fake/podlog.dispatch-a1"
FAKE_RC_FAIL_JOB=background-drain-pz run_cluster replay-mix --namespace "$ns" pz --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 "${embed_args[@]}" \
  --mix-hour peak --duration 2m --background-multiple 10 --phase-duration 5m --embed-pending 1500 --webhook-no-record "the test's day holds no delivery"
{ ((RC != 0)) && grep -qF 'loadgen background -phase drain ended with 1: class unclassified, stage replay-mix, image ' "$tmp/out" &&
  grep -qF ": 3 failed reads of a head's CI record and 2 other lines" "$tmp/out" &&
  grep -qF "those lines stand in $run_dir/logs/settler-pz.log of the pod $HOSTNAME; the SQLSTATE codes in them: SQLSTATE 57014 in 1, SQLSTATE 57P01 in 1" "$tmp/out"; } ||
  fail "on a dump's database the failed count does not give the counts and the SQLSTATE codes of what it read: exit $RC: $(tail -n 5 "$tmp/out")"
! grep -qE 'fake runner log|PRIVATE-7159|acme/app|issue=BGW|the watch of the keys|NATS is not connected' "$tmp/out" ||
  fail "on a dump's database the failed count prints its own log or the Dispatch pods': $(cat "$tmp/out")"
identity_state 'del(.from_snapshot)'
FAKE_RC_FAIL_JOB=webhooks-phase-ps run_cluster replay-mix --namespace "$ns" ps --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 "${embed_args[@]}" \
  --mix-hour peak --duration 2m --webhook-rates "$rates" --background-multiple 10 --phase-duration 5m --embed-pending 1500
{ ((RC != 0)) && grep -qF 'replay-mix ps: the pre-window phase stopped at step 3: its webhook sender ended with 1' "$tmp/out"; } ||
  fail "a step 3 sender that failed did not stop the run naming it: exit $RC: $(tail -n 3 "$tmp/out")"
{ [ ! -e "$run_dir/steps/ps/phase.json" ] && ! grep -qE '^(background-start-ps|replay-mix-ps) ' "$fake/runner-starts"; } ||
  fail "the run went on past a failed step 3 sender"
FAKE_RC_FAIL_JOB=phase-pr run_cluster replay-mix --namespace "$ns" pr --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 "${embed_args[@]}" \
  --mix-hour peak --duration 2m --webhook-rates "$rates" --webhook-hour 05 --webhook-rate-multiple 3 --background-multiple 10 --phase-duration 5m --embed-pending 1500
{ ((RC != 0)) && grep -qF 'replay-mix pr: the pre-window phase stopped at step 3: its loadgen run ended with 1' "$tmp/out"; } ||
  fail "a step 3 whose loadgen run failed did not stop the run naming it: exit $RC: $(tail -n 3 "$tmp/out")"
got=$(grep '^webhooks-phase-pr ' "$fake/runner-starts") || fail "step 3 with --webhook-hour started no webhook sender"
[[ $got == *" -hour 05 -duration 5m -phase-copies 10 -out "* && $got != *" -rate-multiple "* && $(grep '^phase-pr ' "$fake/runner-starts") == *" -mix-hour peak "* ]] ||
  fail "step 3's webhook sender is not at --webhook-hour and the phase's own multiple, or the phase's requests left --mix-hour: $got; $(grep '^phase-pr ' "$fake/runner-starts")"
[ "$(grep -cx webhooks-phase-pr "$fake/runner-stops")" = 1 ] || fail "a run that ended in step 3 left its webhook sender running: $(cat "$fake/runner-stops")"
FAKE_PR_SUBSCRIBERS_DOWN=1 run_cluster replay-mix --namespace "$ns" pd --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 "${embed_args[@]}" \
  --mix-hour peak --duration 2m --background-multiple 10 --phase-duration 5m --embed-pending 1500 --webhook-no-record "the test's day holds no delivery"
{ ((RC != 0)) && grep -qF 'replay-mix pd: loadgen pr-subscribers wrote no record of its sessions and ended with 0, so no pull request is subscribed; its log is /work/logs/pr-subscribers-pd.log' "$tmp/out"; } ||
  fail "subscribers that registered no session did not stop the run naming them: exit $RC: $(tail -n 3 "$tmp/out")"
! grep -qE '^(background-before-pd|replay-mix-pd) ' "$fake/runner-starts" || fail "the run went on past subscribers that registered no session"
FAKE_LIVE_JOB=phase-pl FAKE_LEGION_PUBLISHING_FAIL=phase run_cluster replay-mix --namespace "$ns" pl --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 "${embed_args[@]}" \
  --mix-hour peak --duration 2m --background-multiple 10 --phase-duration 5m --embed-pending 1500 --webhook-rates "$rates"
{ ((RC != 0)) && grep -qF "replay-mix pl: the Legion daemons' stand-in did not take publishing mode phase&copies=10&for=5m" "$tmp/out"; } ||
  fail "a Legion stand-in that refused the phase's copies did not stop the run naming it: exit $RC: $(tail -n 3 "$tmp/out")"
phase_pid=$(cat "$fake/runner/work/logs/phase-pl.pid" 2>/dev/null) || phase_pid=""
{ grep -q '^phase-pl ' "$fake/runner-starts" && [[ $phase_pid =~ ^[0-9]+$ ]]; } || fail "step 3 started no replay of the phase's writes before the Legion stand-in was told to publish"
for ((i = 0; i < 50; i++)); do kill -0 "$phase_pid" 2>/dev/null || break; sleep 0.1; done
! kill -0 "$phase_pid" 2>/dev/null || {
  kill -KILL "$phase_pid"
  fail "the phase's replay, process $phase_pid, still ran after the Legion stand-in's refusal had ended the run, so it went on writing to the copy"
}
since=$(date -u -d "@$(cut -d' ' -f2 "$fake/load-starts/phase-pl")" +%Y-%m-%dT%H:%M:%SZ)
[ "$(sed -n '/did not take publishing mode/,$p' "$tmp/out" | tail -n +2)" = "cluster.sh: the run ends before the replay of its pre-window phase's writes, the runner job phase-pl, which is sent its SIGTERM
cluster.sh: the copy holds the writes that phase-pl has sent since $since (state.json phase_writes), and a step repeated on this copy comes on top of them" ] ||
  fail "the run did not end with the Legion stand-in's refusal, then the stop of the phase's replay and the writes that the copy holds: $(tail -n 6 "$tmp/out")"
jq -e --arg t "$since" '.phase_writes.pl == $t' "$run_dir/state.json" >/dev/null || fail "state.json does not say since when the copy holds the writes of a refused phase: $(jq -c .phase_writes "$run_dir/state.json")"
! grep -q '^replay-mix-pl ' "$fake/runner-starts" || fail "the window started past the Legion stand-in's refusal"
refused_at=$(awk 'index($0, "/loadgen/publishing?mode=phase&") { n = NR } END { print n }' "$fake/kubectl.log")
later=$(awk -v r="$refused_at" 'NR > r && (index($0, "sh -c name=") || index($0, "scale deployment") || index($0, "/loadgen/publishing?mode="))' "$fake/kubectl.log")
[ -z "$later" ] || fail "step 3 or the window went on past the Legion stand-in's refusal: $later"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the pre-window phase's failure runs exited $RC: $(cat "$tmp/out")"
pass "the pre-window phase stops the run naming why at a failed step 1 count (counting the check states settler's failures in the Dispatch pods' logs since the phase began and giving their SQLSTATE codes alone, on a dump's database too, and keeping the lines in time order in a file that it names), a failed step 3 sender, a failed step 3 loadgen run (whose webhook sender is then stopped), subscribers that registered no session and a Legion stand-in that refused the phase's copies, whose replay of the phase's writes is then gone, with the time since when the copy holds them in state.json and nothing else started"
}

part_prewindow_lists() {
local fake_image rates utc_rates bgbase hook override load at what args
prewindow_setup
# shellcheck disable=SC2016 # expanded by cluster.sh's shell when the override runs
override="$lists_clock
$log_bounds"'
eval "real_$(declare -f stub_legion_publishing)"
stub_legion_publishing() { printf "%s %s\n" "$(now)" "$2" >>"$FAKE_DIR/../phase-helpers"; real_stub_legion_publishing "$@"; }
eval "real_$(declare -f replay_webhooks_start)"
replay_webhooks_start() { printf "%s %s\n" "$(now)" "$2" >>"$FAKE_DIR/../phase-helpers"; real_replay_webhooks_start "$@"; }'
args=(--mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 "${embed_args[@]}" --mix-hour peak --duration 2m
  --webhook-rates "$rates" --background-multiple 10 --phase-duration 5m --embed-pending 1500)
rm -f -- "$tmp/phase-helpers" "$fake/bounds"
date +%s >"$fake/clock"
FAKE_LISTS_SECONDS=1800 run_cluster_override "$override" replay-mix --namespace "$ns" pl "${args[@]}"
((RC == 0)) || fail "a pre-window phase with lists of 1800 s exited $RC: $(tail -n 5 "$tmp/out")"
read -r _ load _ <"$fake/load-starts/phase-pl"
for what in "phase&copies=10&for=5m" webhooks-phase-pl; do
  at=$(awk -v w="$what" '$2 == w { print $1; exit }' "$tmp/phase-helpers")
  [ -n "$at" ] || fail "the phase never started $what: $(cat "$tmp/phase-helpers")"
  ((at >= load)) || fail "the phase's helper $what started $((load - at)) s before the phase's load, whose lists took 1800 s, so its 300 s ended before the writes"
done
grep -qx 'wait phase-pl 3020' "$fake/bounds" || fail "the phase's own limit, from its load's start, is not its 300 s, 20 and 2700: $(grep phase-pl "$fake/bounds")"
rm -f -- "$tmp/phase-helpers"
FAKE_LISTS_SECONDS=1000000 run_cluster_override "$override" replay-mix --namespace "$ns" pk "${args[@]}"
((RC != 0)) || fail "replay-mix passed a pre-window phase whose lists never ended: $(tail -n 5 "$tmp/out")"
grep -qF "replay-mix pk: the pre-window phase's replay was still making its lists from the copy after 3600 s (REPLAY_LISTS_SECONDS), so it was stopped and no load was sent" "$tmp/out" ||
  fail "the failed phase does not name its lists, their limit and that no load was sent: $(tail -n 5 "$tmp/out")"
grep -qx phase-pk "$fake/runner-stops" || fail "the phase's replay got no SIGTERM at its lists' limit: $(cat "$fake/runner-stops" 2>/dev/null)"
! grep -F "the runner job phase-pk, which is sent its SIGTERM" "$tmp/out" || fail "the run's end stops the phase's replay a second time, after its lists' limit stopped it"
! grep -E '^(webhooks-phase|replay-mix)-pk ' "$fake/runner-starts" || fail "a phase that sent no load started its webhook sender or the window"
! grep -F ' phase&' "$tmp/phase-helpers" || fail "a phase that sent no load had the Legion stand-in publish its copies"
FAKE_LISTS_SECONDS=1000000 FAKE_RC_FAIL_JOB=phase-pj run_cluster_override "$override" replay-mix --namespace "$ns" pj "${args[@]}"
((RC != 0)) || fail "replay-mix passed a pre-window phase whose replay ended during its lists: $(tail -n 5 "$tmp/out")"
grep -qF "replay-mix pj: the pre-window phase stopped at step 3: its loadgen run ended with 1 before its load began" "$tmp/out" ||
  fail "the failed phase does not say that its replay ended before its load: $(tail -n 5 "$tmp/out")"
pass "the pre-window phase counts its own limit, its webhook sender and the Legion stand-in's copies from its load's start, 1800 s of lists after the program's; it stops a replay that has not made its lists within 3600 s, and names one that ended during them"
}

part_prewindow_copies() {

local fake_image rates utc_rates bgbase hook got
prewindow_setup
run_cluster replay-mix --namespace "$ns" pn --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 "${embed_args[@]}" \
  --mix-hour peak --duration 2m --background-multiple 10 --phase-duration 5m --embed-pending 1500 --webhook-no-record "the test's day holds no delivery" \
  --background-base "$bgbase" --phase-pending 300
((RC == 0)) || fail "replay-mix --webhook-no-record exited $RC: $(tail -n 3 "$tmp/out")"
grep -qF "replay-mix pn: no webhook sender runs, in the pre-window phase or the window, since the named day holds no delivery to production's listener: the test's day holds no delivery" "$tmp/out" ||
  fail "replay-mix --webhook-no-record did not say why no sender runs: $(grep -F webhook "$tmp/out")"
! grep -qE '^webhooks(-phase)?-pn ' "$fake/runner-starts" || fail "replay-mix --webhook-no-record started a webhook sender"
got=$(grep '^phase-pn ' "$fake/runner-starts") || fail "the phase with no webhook record ran no loadgen run"
[[ $got != *-step-parts* ]] || fail "a phase with no webhook sender declared a sender report: $got"
grep -qF -- ' -embed-pending 1500 -embed-floor 1200 ' <<<"$(grep '^background-before-pn ' "$fake/runner-starts")" ||
  fail "step 0 on a dump's copy does not keep the floor of four times --phase-pending 300: $(grep '^background-before-pn ' "$fake/runner-starts")"
jq -e '.embed_floor == 1200 and .embed_floor_why == "a copy of a restored dump, whose raise needs a standing backlog of four times --phase-pending 300"' "$run_dir/steps/pn/phase.json" >/dev/null ||
  fail "phase.json on a dump's copy does not name the floor of 1200 and why: $(jq -c '{embed_floor, embed_floor_why}' "$run_dir/steps/pn/phase.json" 2>/dev/null)"
got=$(grep '^replay-mix-pn ' "$fake/runner-starts") || fail "the run on a dump's copy ran no loadgen run"
{ [[ $got != *attribution* ]] && ! grep -qF -- '-step /work/steps/pn' "$fake/attribution-passes-runs" 2>/dev/null &&
  ! grep -qF 'replay-mix pn: the run stages' "$tmp/out"; } ||
  fail "a run on a dump's copy staged the attribution pass, read it or named its part: $got; $(cat "$fake/attribution-passes-runs" 2>/dev/null)"
FAKE_SENDER_ENDED_EARLY=1 run_cluster replay-mix --namespace "$ns" pe --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 "${embed_args[@]}" \
  --mix-hour peak --duration 2m --webhook-rates "$rates"
((RC == 0)) || fail "a webhook sender that ended by itself failed the run: exit $RC: $(tail -n 3 "$tmp/out")"
{ grep -qF "replay-mix pe: the webhook sender had ended by itself, with exit 0, before loadgen run did, so it was sent no SIGTERM" "$tmp/out" &&
  ! grep -qx webhooks-pe "$fake/runner-stops"; } ||
  fail "a webhook sender that ended before the run did was sent a stop, or the run did not say so: $(grep -F 'webhook sender' "$tmp/out")"
FAKE_RC_FAIL_JOB=replay-mix-px run_cluster replay-mix --namespace "$ns" px --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 "${embed_args[@]}" \
  --mix-hour peak --duration 2m --webhook-rates "$rates" --webhook-hour 05 --webhook-rate-multiple 2.5
got=$(grep '^webhooks-px ' "$fake/runner-starts") || fail "a run with --webhook-hour and --webhook-rate-multiple started no webhook sender"
[[ $got == *" -hour 05 "*" -rate-multiple 2.5 "* && $(grep '^replay-mix-px ' "$fake/runner-starts") == *" -mix-hour peak "*" -rate-multiple 10 "* ]] ||
  fail "the window's deliveries are not at --webhook-hour and --webhook-rate-multiple, or its requests left --mix-hour and --rate-multiple: $got; $(grep '^replay-mix-px ' "$fake/runner-starts")"
{ grep -qF 'replay-mix px: loadgen run ended with exit 1' "$tmp/out" && [ "$(grep -cx webhooks-px "$fake/runner-stops")" = 1 ] &&
  ! grep -qF 'job webhooks-px: the wait is past its deadline' "$tmp/out"; } ||
  fail "a loadgen run that failed did not end its webhook sender at once: $(grep -F px "$tmp/out" | tail -n 5)"
FAKE_COPY_MULTIPLE=5 run_cluster replay-mix --namespace "$ns" pm --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 "${embed_args[@]}" \
  --mix-hour peak --duration 2m --background-multiple 10 --phase-duration 5m --embed-pending 1500 --webhook-rates "$rates"
{ ((RC != 0)) && grep -qF "replay-mix: --background-multiple 10 is above the copy's multiple 5 (/work/copy/copy.json in the runner)" "$tmp/out"; } ||
  fail "replay-mix took a --background-multiple above the copy's multiple: exit $RC: $(tail -n 3 "$tmp/out")"
[ ! -d "$run_dir/steps/pm" ] || fail "replay-mix made its step directory before refusing a --background-multiple above the copy's multiple"
FAKE_COPY_SOURCE=seed run_cluster replay-mix --namespace "$ns" pa --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 "${embed_args[@]}" \
  --mix-hour peak --duration 2m --background-multiple 10 --phase-duration 5m --embed-pending 1500 --webhook-rates "$rates"
{ ((RC != 0)) && grep -qF "replay-mix: run $run's copy is of a seed, so its run stages stored pull requests for delivery reconcile's attribution pass" "$tmp/out" &&
  grep -qF -- "give --merges-per-day (which gives the copy its delivery settings) on a copy brought up with --github-fake; nothing was started" "$tmp/out"; } ||
  fail "a run on a seed's copy with no --merges-per-day was not refused naming --merges-per-day and --github-fake: exit $RC: $(tail -n 3 "$tmp/out")"
{ [ ! -d "$run_dir/steps/pa" ] && ! grep -qE '^(background-before|replay-mix)-pa ' "$fake/runner-starts"; } ||
  fail "replay-mix started something of a run on a seed's copy it refused"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the pre-window phase's runs on the copy's kind exited $RC: $(cat "$tmp/out")"
pass "with --webhook-no-record no sender runs, in the pre-window phase or the window; a dump's copy keeps step 0's floor of four times --phase-pending and names it in phase.json, and stages and reads nothing of the attribution pass; a webhook sender that ended before the run did is named and sent no stop, and one beside a loadgen run that failed is stopped at once; and a --background-multiple above the copy's multiple and a seed's run with no --merges-per-day are refused before the step is made"
}

part_prewindow_lost_drive() {

local fake_image rates utc_rates bgbase hook got
prewindow_setup
FAKE_DRIVE_PARTIAL=1 FAKE_LEGION_RECEIPTS='{"attempts":0}' run_cluster_override 'DRIVE_BESIDE_WARMUP=1s DRIVE_HOLD_MARGIN_SECONDS=2' replay-mix --namespace "$ns" lu \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 "${embed_args[@]}" --mix-hour peak --duration 2m --background-multiple 10 --phase-duration 5m \
  --embed-pending 1500 --webhook-no-record "the test's day holds no delivery"
((RC == 0)) || fail "a pre-window phase beside a drive that syncs 1 of its sockets and a Legion stand-in that answers no receipt ledger stopped the run: exit $RC: $(tail -n 5 "$tmp/out")"
{ [ -f "$run_dir/steps/lu/phase.json" ] && grep -q '^background-start-lu ' "$fake/runner-starts" && grep -q '^replay-mix-lu ' "$fake/runner-starts"; } ||
  fail "the run did not write phase.json, count the window's start and run the window: $(grep -- '-lu ' "$fake/runner-starts")"
got=$(awk -v a="$(rline2 "secrets='/work/secrets/background-before-lu." 'sh -c name=')" -v z="$(rline2 "secrets='/work/secrets/replay-mix-lu." 'sh -c name=')" \
  'NR > a && NR < z && (index($0, "scale deployment dispatch --replicas ") || index($0, "drive-x7k2p") || index($0, "/work/loadgen open-docs") || index($0, "/work/loadgen phase-probe"))' "$fake/kubectl.log")
{ [ -z "$got" ] && [ ! -e "$fake/drive-job.log" ]; } ||
  fail "the pre-window phase ran step 4, the open-documents drive or a receipt read: $got $(cat "$fake/drive-job.log" 2>/dev/null)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the pre-window phase beside a drive that never holds exited $RC: $(cat "$tmp/out")"
pass "the pre-window phase goes on to its start count and the window where a drive would sync 1 of its sockets and the Legion stand-in would answer no receipt ledger: it runs no open-documents drive, no step 4 and no receipt read, so none of them stops it"
}

part_reuse_copy_ids() {

local reuse_file copy_id injected=$tmp/copy-id-injected checker=$tmp/work/copy-id-checker fault
local -a args ids
reuse_up "$tmp/root-reuse-copy-ids"
mkdir -p "${checker%/*}"
cat >"$checker" <<'CHECKER'
#!/usr/bin/env bash
printf '%s\0' "$@" >"$FAKE_DIR/reuse-copy-id-args"
CHECKER
chmod +x "$checker"
# shellcheck disable=SC2016 # expanded by the command under test
fault='runner_exec() {
  if [ "${1:-}" = -i ] && [ "${2:-}" = sh ] && [ "${3:-}" = -c ] &&
    [[ ${4:-} == *"/work/loadgen copy -check-complete "* ]]; then
    copy_is_ours "the runner pod" || return 1
    shift
    local -a cmd=("$@")
    cmd[2]=${cmd[2]//\/work/$FAKE_DIR/runner/work}
    cmd[2]=${cmd[2]//"$FAKE_DIR/runner/work/loadgen"/$CLUSTER_TEST_COPY_CHECKER}
    mkdir -p "$FAKE_DIR/runner/work"
    "${cmd[@]}"
  else
    copy_exec "$RUNNER_POD" runner "the runner pod" "$@"
  fi
}'
ids=("snapshot:20261225" "-snapshot:20261225" "snapshot:$(printf 'x%.0s' {1..160})" $'snapshot:20261225\nsecond-line')
ids+=("snapshot:20261225 \$(touch $injected)" "snapshot:20261225 ; touch $injected" "snapshot:20261225 \$(touch $injected) \`touch $injected\` ; touch $injected # ' \" \\ * ? [x] \$HOME")
for copy_id in "${ids[@]}"; do
  jq -n --arg id "$copy_id" '{schema: 1, copy_id: $id, finished_at: "2026-12-01T05:00:00Z"}' >"$reuse_file"
  rm -f -- "$fake/reuse-copy-id-args" "$fake/guard-runs"
  CLUSTER_TEST_COPY_CHECKER=$checker run_cluster_override "$fault" start --namespace "$ns" --reuse-copy "$reuse_file" --private-projects none --public-projects "$public_projects"
  ((RC == 0)) || fail "start --reuse-copy refused an opaque copy ID: exit $RC: $(cat "$tmp/out")"
  grep -q 'copy -check-target -target cloudsql' "$fake/guard-runs" ||
    fail "start --reuse-copy ran no target guard for the opaque copy ID"
  [ -f "$fake/reuse-copy-id-args" ] || fail "the copy ID never reached the completeness command"
  mapfile -d '' -t args <"$fake/reuse-copy-id-args"
  { ((${#args[@]} >= 4)) && [ "${args[0]}" = copy ] && [ "${args[1]}" = -check-complete ] &&
    [ "${args[-2]}" = -copy-id ] && [ "${args[-1]}" = "$copy_id" ]; } ||
    fail "the completeness command did not receive the exact copy ID as one data argument: $(printf '<%q> ' "${args[@]}")"
  [ ! -e "$injected" ] || fail "the completeness shell executed part of the copy ID"
  cmp -s "$reuse_file" "$fake/runner/work/copy/copy.json" || fail "reuse changed the copy record before staging it"
done
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after opaque copy IDs exited $RC: $(cat "$tmp/out")"
pass "start --reuse-copy passes colon, leading-dash, long, multiline and command-shaped copy IDs unchanged to the executed completeness command as one argument, executes none of their contents and stages the unchanged copy record"
}

part_prewindow_refusals() {

local fake_image rates utc_rates bgbase hook bad flags
prewindow_setup
for bad in "--phase-duration 5m|--phase-duration belongs to --background-multiple" \
  "--embed-pending 1500|--embed-pending belongs to --background-multiple" \
  "--background-base $bgbase|--background-base belongs to --background-multiple" \
  "--background-multiple 101|--background-multiple '101' is not a whole number from 1 to 100" \
  "--background-multiple 10|--background-multiple needs --phase-duration" \
  "--background-multiple 10 --phase-duration 5m|--background-multiple needs --embed-pending" \
  "--background-multiple 10 --phase-duration 5x --embed-pending 1500|--phase-duration '5x' is not a whole number of s, m or h" \
  "--background-multiple 10 --phase-duration 5m --embed-pending 999|--embed-pending '999' is not a whole number above 1000" \
  "--background-multiple 10 --phase-duration 5m --embed-pending 1000|--embed-pending '1000' is not a whole number above 1000" \
  "--background-multiple 1 --phase-duration 5m --embed-pending 1500 --background-base $bgbase|--background-base belongs to a multiple above 1" \
  "--background-multiple 10 --phase-duration 5m --embed-pending 1500 --background-base $tmp/no-such-base.json|--background-base '$tmp/no-such-base.json' is not a file" \
  "--background-multiple 10 --phase-duration 5m --embed-pending 1500 --background-base $rates|is not the start counts of a run at multiple 1" \
  "--background-multiple 10 --phase-duration 5m --embed-pending 1500 --background-base $bgbase|--background-base needs --phase-pending" \
  "--background-multiple 10 --phase-duration 5m --embed-pending 1500 --phase-pending 300|--phase-pending belongs to --background-base" \
  "--background-multiple 10 --phase-duration 5m --embed-pending 1500 --background-base $bgbase --phase-pending 3x|--phase-pending '3x' is not a whole number" \
  "--background-multiple 10 --phase-duration 5m --embed-pending 1500 --background-base $bgbase --phase-pending 400|--embed-pending '1500' is not a whole number above 1600" \
  "--webhook-rates $tmp/no-such-rates.json|--webhook-rates '$tmp/no-such-rates.json' is not a file" \
  "--webhook-rates $bgbase|is not loadgen webhook-rates' file of a day's deliveries" \
  "--webhook-rates $rates --webhook-no-record none|--webhook-rates and --webhook-no-record were both given" \
  "--webhook-hour peak|--webhook-hour belongs to --webhook-rates" \
  "--webhook-no-record none --webhook-rate-multiple 10|--webhook-rate-multiple belongs to --webhook-rates" \
  "--webhook-rates $rates --webhook-hour day|--webhook-hour 'day' is not peak or a UTC hour (00 to 23)" \
  "--webhook-rates $rates --webhook-hour 24|--webhook-hour '24' is not peak or a UTC hour (00 to 23)" \
  "--webhook-rates $rates --webhook-rate-multiple 0|--webhook-rate-multiple '0' is not a number above 0" \
  "--webhook-rates $utc_rates|--webhook-rates '$utc_rates' is of 2026-11-30T00:00:00Z to 2026-12-01T00:00:00Z, not of the mix's named day, 2026-11-30T04:00:00Z to 2026-12-01T04:00:00Z" \
  "--background-multiple 10 --phase-duration 5m --embed-pending 1500|needs --webhook-rates FILE, the named day's deliveries to production's listener, or --webhook-no-record WHY"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster replay-mix --namespace "$ns" bad --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "replay-mix took ${bad%%|*}, or refused it otherwise than '${bad#*|}': exit $RC: $(tail -n 3 "$tmp/out")"
done
local other_day=$tmp/mix-2026-11-29.json
jq '.source = {from: "2026-11-29T04:00:00Z", to: "2026-11-30T04:00:00Z"}' "$replay_mix_file" >"$other_day"
run_cluster replay-mix --namespace "$ns" bad --mix "$agents_mix_file" --rate-multiple 12.5 --session-multiple 12.5 --mix-hour peak --duration 1m "${embed_args[@]}" \
  --schedule "$replay_schedule_file" --background-multiple 10 --phase-duration 5m --embed-pending 1500 --phase-mix "$other_day" --webhook-rates "$rates"
{ ((RC != 0)) && grep -F -- "--webhook-rates" "$tmp/out" | grep -qF -- "--phase-mix '$other_day'"; } ||
  fail "replay-mix took --webhook-rates of another day than --phase-mix's: exit $RC: $(tail -n 3 "$tmp/out")"
[ ! -d "$run_dir/steps/bad" ] || fail "a refused replay-mix made its step directory"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the pre-window runs exited $RC: $(cat "$tmp/out")"

replay_mix_setup "$tmp/root-prewindow-all"
for bad in "--background-multiple 2 --phase-duration 1m --embed-pending 1500|whose step 2 stops the worker role alone, and run $run has layout all" \
  "--webhook-rates $rates|and run $run names no --github-fake"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster replay-mix --namespace "$ns" bad --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "replay-mix took ${bad%%|*}: exit $RC: $(tail -n 3 "$tmp/out")"
done
run_cluster replay-mix --namespace "$ns" bad --mix "$agents_mix_file" --rate-multiple 12.5 --session-multiple 12.5 --mix-hour peak --duration 1m "${embed_args[@]}" --schedule "$replay_schedule_file"
{ ((RC != 0)) && grep -F -- '--github-fake' "$tmp/out" | grep -qF forward-merge; } ||
  fail "replay-mix took a mix that holds the forward-merge route on a copy with no GitHub fake: exit $RC: $(tail -n 3 "$tmp/out")"
[ ! -d "$run_dir/steps/bad" ] || fail "a refused replay-mix made its step directory"
cp -- "$run_dir/state.json" "$tmp/prewindow-all-state.json" || fail "could not keep the run's state.json"
jq '.layout = "split"' "$tmp/prewindow-all-state.json" >"$run_dir/state.json" || fail "could not mark the run's layout split in state.json"
run_cluster replay-mix --namespace "$ns" nofake --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}" \
  --background-multiple 2 --phase-duration 1m --embed-pending 1500
{ ((RC != 0)) && grep -qF -- "and run $run names no --github-fake: with no GitHub App Dispatch binds none of them (delivery.StartIntakes)" "$tmp/out"; } ||
  fail "a pre-window phase on a split copy with no GitHub fake was not refused naming why its delivery intakes could not be counted: exit $RC: $(tail -n 3 "$tmp/out")"
{ [ ! -d "$run_dir/steps/nofake" ] && ! grep -qE '^background-before-nofake ' "$fake/runner-starts"; } || fail "replay-mix started something of a pre-window phase with no GitHub fake"
mv -- "$tmp/prewindow-all-state.json" "$run_dir/state.json" || fail "could not put the run's state.json back"
FAKE_COPY_SOURCE=seed run_cluster replay-mix --namespace "$ns" nf --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
{ ((RC != 0)) && grep -qF "replay-mix: run $run's copy is of a seed" "$tmp/out" && grep -qF -- "give --merges-per-day (which gives the copy its delivery settings) on a copy brought up with --github-fake" "$tmp/out"; } ||
  fail "a run on a seed's copy with no GitHub fake was not refused naming --merges-per-day and --github-fake: exit $RC: $(tail -n 3 "$tmp/out")"
{ [ ! -d "$run_dir/steps/nf" ] && ! grep -qE '^replay-mix-nf ' "$fake/runner-starts"; } || fail "replay-mix started something of a run on a seed's copy with no GitHub fake"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused pre-window runs exited $RC: $(cat "$tmp/out")"
pass "replay-mix refuses before the step is made each malformed phase or sender flag, a phase on layout all, rates of another day than the mix's or the phase's mix, a sender or a mix with the forward-merge route with no GitHub fake, a pre-window phase on a split copy with no GitHub fake, and a seed's run with no --merges-per-day or no --github-fake"
}

part_prewindow_stop_pods() {

local d tick fault
jq -n '{items: [
  {metadata: {name: "dispatch-old", uid: "00000000-0000-4000-a000-000000000001", labels: {"dispatch-loadtest/deployment": "dispatch"}}},
  {metadata: {name: "rooms-old", uid: "00000000-0000-4000-a000-000000000002", labels: {"dispatch-loadtest/deployment": "dispatch-rooms"}}}
]}' >"$fake/stop-old.json"
jq '.items |= map(.metadata.uid = (if .metadata.name == "dispatch-old" then "00000000-0000-4000-a000-000000000003" else "00000000-0000-4000-a000-000000000004" end))' \
  "$fake/stop-old.json" >"$fake/stop-replacement.json"
printf '0\n' >"$fake/stop-clock"
jq -n '{kind: "List", items: [("dispatch", "dispatch-rooms") | {kind: "Deployment", metadata: {name: .}}]}' |
  kubectl -n "$ns" apply --server-side -f - || fail "the setup could not apply the Deployments that step 4 scales"
# shellcheck disable=SC2016 # expanded by the command under test
fault='dispatch_replicas() { printf "dispatch 1\ndispatch-rooms 1\ndispatch-worker 1\n"; }
copy_is_ours() { return 0; }
prewindow_clock_at() {
  local tick
  read -r tick <"$FAKE_DIR/stop-clock"
  tick=$((tick + 1))
  printf "%s\n" "$tick" >"$FAKE_DIR/stop-clock"
  printf "2026-12-25T10:00:00.%09dZ\n" "$tick"
}
kube() {
  local d file
  case ${1:-} in
    get)
      d=${4##*dispatch-loadtest/deployment=}
      file=$FAKE_DIR/stop-old.json
      if [ -f "$FAKE_DIR/stop-scaled-$d" ]; then
        if [ "$d" = dispatch ] || [ -f "$FAKE_DIR/stop-polled" ]; then
          file=$FAKE_DIR/stop-replacement.json
        fi
      fi
      jq --arg d "$d" ".items |= map(select(.metadata.labels[\"dispatch-loadtest/deployment\"] == \$d))" "$file"
      ;;
    scale)
      printf "%s %s\n" "$3" "$(cat "$FAKE_DIR/stop-clock")" >>"$FAKE_DIR/stop-scales"
      : >"$FAKE_DIR/stop-scaled-$3"
      kubectl -n "$NS" "$@" >/dev/null
      ;;
    *) return 98 ;;
  esac
}
sleep() { : >"$FAKE_DIR/stop-polled"; }
scale_to() { printf "%s %s\n" "$1" "$2" >>"$FAKE_DIR/stop-restored"; }
main() {
  RUN=lt-20261225t100000-abcd
  NS=$FAKE_NS
  replay_phase_stop_pods uid-fixture >"$FAKE_DIR/stop-result.json"
}'
run_cluster_override "$fault"
((RC == 0)) || fail "step 4 did not recognize old UIDs gone behind same-name replacements: $(cat "$tmp/out")"
jq -e '.cutoff == "2026-12-25T10:00:00.000000003Z"
  and [.pods[] | [.pod, .uid, .deployment, .last_present_at, .gone_at]] == [
    ["dispatch-old", "00000000-0000-4000-a000-000000000001", "dispatch", "2026-12-25T10:00:00.000000001Z", "2026-12-25T10:00:00.000000006Z"],
    ["rooms-old", "00000000-0000-4000-a000-000000000002", "dispatch-rooms", "2026-12-25T10:00:00.000000005Z", "2026-12-25T10:00:00.000000008Z"]]
  and (has("rooms_stopped_at") | not)' \
  "$fake/stop-result.json" >/dev/null ||
  fail "step 4 lost the pre-scale cutoff, an old UID's last presence before its first absence, or waited on a replacement name: $(cat "$fake/stop-result.json")"
while read -r d tick; do
  jq -e --arg d "$d" --arg t "$(printf '2026-12-25T10:00:00.%09dZ' "$tick")" \
    '.pods[] | select(.deployment == $d) | .scaled_at == $t' "$fake/stop-result.json" >/dev/null ||
    fail "step 4 captured $d scaled_at after its scale invocation"
done <"$fake/stop-scales"
[ "$(sort "$fake/stop-restored")" = $'dispatch 1\ndispatch-rooms 1' ] ||
  fail "step 4 did not restore both deployments after the old UIDs disappeared"
jq 'del(.items[1].metadata.uid)' "$fake/stop-old.json" >"$fake/stop-missing-uid.json"
mv -- "$fake/stop-missing-uid.json" "$fake/stop-old.json"
rm -f -- "$fake/stop-scaled-dispatch" "$fake/stop-scaled-dispatch-rooms" "$fake/stop-scales" "$fake/stop-restored"
run_cluster_override "$fault"
{ ((RC != 0)) && [ ! -e "$fake/stop-scales" ] && [ ! -e "$fake/stop-restored" ] &&
  grep -qF "deployment dispatch-rooms listed pod 'rooms-old' without a valid pod name and UID before step 4" "$tmp/out"; } ||
  fail "step 4 did not refuse a missing old-pod UID before scaling: exit $RC: $(cat "$tmp/out")"
pass "step 4 records a common pre-scale cutoff and each scale invocation timestamp, bounds each old pod UID's stop by the start of the read that last listed it and the end of the read that first did not, follows old pod UIDs through same-name replacements, waits for a surviving old UID, restores both deployments and refuses a missing UID before scaling"
}

part_prewindow_receipt_clocks() {

local fault tool=$tmp/phase-probe-bin before after previous=0
mkdir -p "$tool"
cat >"$tool/kubectl" <<'PROBE'
#!/usr/bin/env bash
printf . >>"$FAKE_DIR/kubectl-count"
[ "$1" = -n ] && [ "$2" = "$FAKE_NS" ] || printf '%s\n' "$*" >>"$FAKE_DIR/kubectl-no-ns.log"
printf '%s\n' "$*" >>"$FAKE_DIR/kubectl.log"
case ${*: -1} in
  /work/phase-run.sock)
    n=0
    while IFS= read -r line; do
      n=$((n + 1))
      if [ "$n" = 1 ]; then
        printf 'error socket not ready\n'
      elif [ -f "$FAKE_DIR/probe-ended" ]; then
        printf '18446744073709551615\n'
      else
        printf '2\n'
      fi
    done
    ;;
  /work/phase-webhooks.sock) exit 1 ;;
  http://127.0.0.1:8782/loadgen/phase-events)
    while IFS= read -r line; do
      printf '7\n'
    done
    ;;
  *) exit 98 ;;
esac
PROBE
chmod +x "$tool/kubectl"
# shellcheck disable=SC2016 # expanded by the command under test
fault='main() {
  NS=$FAKE_NS
  copy_exec() { printf "%s\n" "$*" >>"$FAKE_DIR/probe-stale-removals"; }
  PREWINDOW_PROBES_DIR=$FAKE_DIR/probe-evidence
  PREWINDOW_PROBE_SECONDS=0.01
  PATH=$CLUSTER_TEST_PROBE_BIN:$PATH
  trap prewindow_probe_abort EXIT
  prewindow_uptime_ns 123.45 >"$FAKE_DIR/probe-clock-value"
  if prewindow_uptime_ns 123.x >"$FAKE_DIR/probe-clock-invalid"; then return 97; fi
  prewindow_probe_start run runner-probe runner /work/phase-run.sock
  local deadline=$((EPOCHSECONDS + 5))
  until [ "$(wc -l <"$PREWINDOW_PROBES_DIR/run.samples")" -ge 2 ]; do
    ((EPOCHSECONDS < deadline)) || return 96
    sleep 0.01
  done
  : >"$FAKE_DIR/probe-ended"
  prewindow_probe_ended run
  prewindow_probe_finish run
  prewindow_probe_start webhooks runner-probe runner /work/phase-webhooks.sock
  prewindow_probe_finish webhooks
  prewindow_probe_start legion runner-probe runner http://127.0.0.1:8782/loadgen/phase-events
  deadline=$((EPOCHSECONDS + 5))
  until [ "$(wc -l <"$PREWINDOW_PROBES_DIR/legion.samples")" -ge 1 ]; do
    ((EPOCHSECONDS < deadline)) || return 95
    sleep 0.01
  done
  prewindow_probe_ended legion
  prewindow_probe_finish legion
  prewindow_probe_records >"$FAKE_DIR/probe-result.json"
  ((${#PREWINDOW_PROBE_PIDS[@]} == 0))
}'
CLUSTER_TEST_PROBE_BIN=$tool run_cluster_override "$fault"
((RC == 0)) || fail "causal receipt probe capture failed or left a sampler: $(cat "$tmp/out")"
grep -qF -- 'rm -f -- /work/phase-run.sock /work/phase-run.sock.final' "$fake/probe-stale-removals" ||
  fail "the causal probe did not remove the previous socket and final count before its first sample"
! grep -qF -- 'http://127.0.0.1:8782' "$fake/probe-stale-removals" || fail "the HTTP causal probe tried to remove a socket named by its URL"
grep -qF -- 'phase-probe -url http://127.0.0.1:8782/loadgen/phase-events' "$fake/kubectl.log" ||
  fail "the HTTP causal probe did not read the producer's counter by URL: $(cat "$fake/kubectl.log")"
[ "$(cat "$fake/probe-clock-value")" = 946684923450000000 ] ||
  fail "BOOTTIME centiseconds were not mapped exactly to the fixed epoch"
jq -e '.run.samples[0].events == 0 and .run.samples[0].error == "error socket not ready"
  and .run.samples[-1].error == null
  and (.run.ended_after_ns | test("^[0-9]+$"))
  and (.webhooks.samples | length == 1)
  and .webhooks.samples[0].events == 0 and (.webhooks.samples[0].error | length > 0)
  and (.legion.samples | length > 0) and all(.legion.samples[]; .events == 7 and .error == null)
  and (.legion.ended_after_ns | test("^[0-9]+$"))' \
  "$fake/probe-result.json" >/dev/null ||
  fail "causal probes lost initial errors, final sample or broken-stream evidence: $(cat "$fake/probe-result.json")"
grep -qF -- '"events":18446744073709551615' "$fake/probe-result.json" ||
  fail "the causal probe rounded a uint64 event count through jq"
while IFS=$'\t' read -r before after; do
  [[ $before =~ ^[0-9]+$ && $after =~ ^[0-9]+$ ]] ||
    fail "a causal count has no coordinator bracket"
  ((before >= previous && after >= before && before % 10000000 == 0 && after % 10000000 == 0)) ||
    fail "the causal probe bracket is unordered or not a BOOTTIME centisecond floor: $before $after"
  previous=$after
done < <(jq -r '.run.samples[] | [.before_ns, .after_ns] | @tsv' "$fake/probe-result.json")
pass "causal phase probes keep socket-start and broken-stream errors, read a producer's counter by socket or by URL without removing a URL as a socket, bracket counts in one BOOTTIME domain, preserve uint64 counts exactly, take a final process-ended sample and reap samplers"
}
