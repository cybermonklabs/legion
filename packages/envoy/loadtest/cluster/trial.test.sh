#!/usr/bin/env bash
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
LOADTEST_CLUSTER_LOADGEN=$(realpath -- "${TRIAL_TEST_LOADGEN:?set TRIAL_TEST_LOADGEN to the loadgen whose job-files prints the results}")
export LOADTEST_CLUSTER_LOADGEN
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
fail() {
  printf 'FAIL: %s\n' "$*" >&2
  [ ! -s "$work/out" ] || sed 's/^/  | /' "$work/out" >&2
  exit 1
}

mkdir -p -- "$work/bin"
export PATH=$work/bin:$PATH FAKE_DIR=$work/fake
cat >"$work/bin/kubectl" <<'FAKE'
#!/usr/bin/env bash
[ "$1" != -n ] || shift 2
printf 'kubectl %s\n' "$*" >>"$FAKE_DIR/calls"
case "$*" in
  "get configmap dispatch-scratch-campaign-sql -o json") cat "$FAKE_DIR/sql.json" ;;
  "annotate job "*) ;;
  "get configmap word-"*"-yield --ignore-not-found -o json")
    asked=$(grep -c 'get configmap word-' "$FAKE_DIR/calls")
    ((asked < ${FAKE_WORD_AT:-3})) || jq -n --arg name "$3" --arg run "${LOADTEST_RUN_NAME}" --arg uid "$JOB_UID" \
      '{kind: "ConfigMap", metadata: {name: $name, ownerReferences: [{apiVersion: "batch/v1", kind: "Job", name: $run, uid: $uid}]}}'
    ;;
  "create "*"-f -")
    n=$(($(cat "$FAKE_DIR/creates") + 1))
    echo "$n" >"$FAKE_DIR/creates"
    cat >"$FAKE_DIR/create-$n.json"
    word=$(jq -r '[.. | objects | select(.kind? == "Job")][0].spec.template.spec.containers[0].args[0]' "$FAKE_DIR/create-$n.json")
    [ "$word" != prepare ] && [ "$word" != shape ] || case ${FAKE_RULE:-refuses} in
      refuses) echo "Error from server: error when creating \"STDIN\": jobs.batch \"x\" is forbidden: ValidatingAdmissionPolicy 'dispatch-scratch-campaign-form' with binding 'b' denied request: no trial" >&2; exit 1 ;;
      role) echo 'Error from server (Forbidden): cannot create resource "jobs" in API group "batch"' >&2; exit 1 ;;
    esac
    ;;
  "delete job "*) ;;
  *) echo "the fake kubectl does not know: $*" >&2; exit 1 ;;
esac
FAKE
cat >"$work/bin/sleep" <<'FAKE'
#!/usr/bin/env bash
echo "sleep $1" >>"$FAKE_DIR/calls"
FAKE
for tool in curl gcloud python3 psql pg_dump pg_restore; do
  printf '#!/usr/bin/env bash\necho "%s $*" >>"$FAKE_DIR/calls"\nexit 1\n' "$tool" >"$work/bin/$tool"
done
chmod +x "$work/bin"/*

fresh() {
  rm -rf -- "$FAKE_DIR"
  mkdir -p -- "$FAKE_DIR"
  : >"$FAKE_DIR/calls"
  echo 0 >"$FAKE_DIR/creates"
  jq -n '{data: {"mark.sql": "select 1;\n", "guard.sql": "select 2;"}}' >"$FAKE_DIR/sql.json"
}
sum() { sha256sum | cut -d' ' -f1; }

jq -n --arg a "$(printf a | sum)" --arg b "$(printf b | sum)" '{schema: 1, seed: {dump_sha256: $a, parts: [{file: "PRIVATE part", sha256: $b, bytes: 1}], keys: "PRIVATE keys"},
  project: "PRIVATE project", window: {from: "2026-01-01T00:00:00Z", to: "2026-01-02T00:00:00Z"}}' >"$work/manifest.json"
echo '{"minutes": []}' >"$work/graph-kinds.json"
copy_args=(--namespace example-ns --instance-part c0a03-d1-c1 --delete-after 2027-01-05T00:00:00Z --tier db-custom-8-53248 --edition ENTERPRISE --storage-type PD_SSD
  --storage-gb 100 --instance-prefix dispatch-scratch- --prod-address 192.0.2.77 --seed-files-image "example.invalid/none@sha256:$(printf '0%.0s' {1..64})"
  --seed-manifest "$work/manifest.json" --seed-issue EXAMPLE-3 --mark-sql mark.sql --guard-sql guard.sql --private-projects none)
run_args() {
  printf '%s\n' --namespace example-ns --prepared dispatch-scratch-c0a03-d1-c1-madeup --instance-part "$1" --delete-after 2027-01-05T00:00:00Z --tier db-perf-optimized-N-32 \
    --edition ENTERPRISE_PLUS --storage-gb 100 --data-cache --instance-prefix dispatch-scratch- --reuse-copy "$work/copy/copy.json" --prepare-record "$work/copy/prepare.json" \
    --drop-neighbours --wave 1 --run-kind first --dispatch-commit "$(printf 'c%.0s' {1..40})" --dispatch-env EXAMPLE_ARMS=on --production-env EXAMPLE_SESSIONS=3 \
    --prewarm stop:EXAMPLE_SCOPE=x,EXAMPLE_SESSIONS=3,restart:EXAMPLE_SESSIONS=3,restart --graph-kinds "$work/graph-kinds.json"
}
mapfile -t first_args < <(run_args c0a03-d1-w1-r1)
mapfile -t second_args < <(run_args c0a03-d1-w1-r2)

job() {
  code=0
  LOADTEST_RUN_NAME=$1 LOADTEST_CLUSTER_IN_CLUSTER=1 JOB_UID=uid-1 LOADTEST_IMAGE=example.invalid/loadtest@sha256:$(printf 'd%.0s' {1..64}) \
    bash "$here/cluster.sh" "${@:2}" >"$work/out" 2>"$work/err" || code=$?
  cat "$work/err" >>"$work/out"
}
calls() { diff <(printf '%s\n' "$@") <(uniq "$FAKE_DIR/calls" | sed -E 's/(state=).*/\1/') >"$work/diff" || fail "the calls differ from the closed list: $(cat "$work/diff")"; }
printed() { diff <(printf '%s\n' "$@") <(sed -nE 's/^loadtest-file [^ ]+ ([^ ]+) end$/\1/p' "$work/out") >"$work/diff" || fail "the files in the log differ: $(cat "$work/diff")"; }

mkdir -- "$work/copy" "$work/run"
printf 'select 1;\n' >"$work/copy/mark.sql"
printf 'select 2;' >"$work/copy/guard.sql"
LOADTEST_RUN_NAME=c0a03-d1-c1 bash "$here/cluster.sh" trial files prepare "$work/copy" "${copy_args[@]}" >"$work/out" 2>&1 || fail "the copy's files were not made"
jq -e --arg mark "$(printf 'select 1;\n' | sum)" --arg guard "$(printf 'select 2;' | sum)" '.mark.sha256 == $mark and .guard_sha256 == $guard' "$work/copy/prepare.json" >/dev/null ||
  fail "prepare.json does not hold the sums of the mark and the guard"
LOADTEST_RUN_NAME=c0a03-d1-w1-r1 bash "$here/cluster.sh" trial files shape "$work/run" "${first_args[@]}" --neighbour-profile "$work/graph-kinds.json" >"$work/out" 2>&1 ||
  fail "the run's files were not made"

rm -- "$work/copy/mark.sql" "$work/copy/guard.sql"
jq -r '.. | strings' "$work/copy"/*.json "$work/run"/*.json | LC_ALL=C sort -u | grep -vxE '[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z|[0-9a-f]{64}' |
  grep -vxF -f <(printf '%s\n' "${copy_args[@]}" "${first_args[@]}" on 3) >"$work/words" || true
diff - "$work/words" >"$work/diff" <<'EXPECTED' || fail "the made-up files hold other words than these: $(cat "$work/diff")"
192.0.2.1
ACME
BETA
built
db.cpu.max_1m
db.cpu.p95_1m
dispatch-scratch-c0a03-d1-w1-r1-madeup
fail
family.search.read.p95
load.rate_multiple
made up
made up USING gin (project_key, kind, search) WITH (fastupdate=off)
made-up
pass
passed
refused
seed
trial
void.embed.query.p95
EXPECTED

fresh
job c0a03-d1-c1 trial prepare "${copy_args[@]}"
[ "$code" = 0 ] || fail "the copy's Job ended with $code"
calls "kubectl get configmap dispatch-scratch-campaign-sql -o json"
printed instance.json copy.json prepare.json

fresh
job c0a03-d1-w1-r1 trial shape "${first_args[@]}"
[ "$code" = 0 ] || fail "the first run ended with $code"
calls "kubectl annotate job c0a03-d1-w1-r1 dispatch-loadtest/state=" "kubectl create -f -" "sleep 60" "kubectl annotate job c0a03-d1-w1-r1 dispatch-loadtest/state=" \
  "kubectl get configmap word-c0a03-d1-w1-r1-2-yield --ignore-not-found -o json" "sleep 60" \
  "kubectl get configmap word-c0a03-d1-w1-r1-2-yield --ignore-not-found -o json" "sleep 60" \
  "kubectl get configmap word-c0a03-d1-w1-r1-2-yield --ignore-not-found -o json" "kubectl delete job c0a03-d1-w1-r1-runner --ignore-not-found --wait=false"
[ "$(sed '/word-/,$d' "$FAKE_DIR/calls" | grep -c '^sleep 60$')" = 30 ] || fail "the first run does not hold its prewarm step back for 30 minutes"
jq -e '.kind == "Job" and .metadata.name == "c0a03-d1-w1-r1-runner" and (.metadata.labels["dispatch-loadtest/run"] | test("^lt-[0-9]{8}t[0-9]{6}-[0-9a-f]{4}$"))
  and (.spec.template.spec | .automountServiceAccountToken == false and has("priorityClassName") == false and has("volumes") == false and .containers[0].command[0] == "sleep")' \
  "$FAKE_DIR/create-1.json" >/dev/null || fail "the runner's Job is not the empty one: $(cat "$FAKE_DIR/create-1.json")"
printed instance.json graphs-warm.json report.json prewarm-restart.json prewarm-restart-2.json prewarm-stop.json shape.json run.json

fresh
FAKE_WORD_AT=1000000 job c0a03-d1-w1-r1 trial shape "${first_args[@]}"
[ "$code" = 1 ] && grep -q 'no word yield came' "$work/out" && ! grep -q '^loadtest-file' "$work/out" || fail "a first run with no word ended with $code"
[ "$(tail -n 1 "$FAKE_DIR/calls")" = "kubectl delete job c0a03-d1-w1-r1-runner --ignore-not-found --wait=false" ] || fail "a first run with no word left its runner"

fresh
job c0a03-d1-w1-r2 trial shape "${second_args[@]}"
[ "$code" = 0 ] || fail "the second run ended with $code"
[ ! -s "$FAKE_DIR/calls" ] || fail "the second run called $(cat "$FAKE_DIR/calls")"
printed instance.json graphs-warm.json report.json prewarm-restart.json prewarm-restart-2.json prewarm-stop.json shape.json run.json

refused() {
  fresh
  job "$1" "${@:3}"
  [ "$code" = 1 ] && grep -qF -- "$2" "$work/out" && ! grep -q '^loadtest-file' "$work/out" && [ ! -s "$FAKE_DIR/calls" ] || fail "${*:3:2} as $1 ended with $code and called: $(cat "$FAKE_DIR/calls")"
}
refused c0a03-d1-c1 "run trial alone" prepare "${copy_args[@]}"
refused c0a03-d1-w1-r1 "run trial alone" shape "${first_args[@]}"
refused c0a03-d1-c2 "run trial alone" derive --namespace example-ns
refused c9502-d1-c1 "no Job of the campaign c0a03" trial prepare "${copy_args[@]}"
refused c9502-d1-w1-r1 "no Job of the campaign c0a03" trial shape "${first_args[@]}"
refused c0a03-d1-w1-r1 "leave out -schedule" trial files shape "$work/run" "${first_args[@]}" --schedule x

wrapped() {
  code=0
  LEGION_ISSUE=EXAMPLE-2 bash "$here/cluster-trial.sh" run-job --create --name "$1" --namespace example-ns --image "example.invalid/loadtest@sha256:$(printf 'd%.0s' {1..64})" \
    --active-deadline-seconds 7200 --own-names -- "${@:2}" >"$work/out" 2>"$work/err" || code=$?
}
created() { jq -c '[.items[] | select(.kind == "Job")][0].spec.template.spec.containers[0].args[:2]' "$FAKE_DIR/create-$1.json"; }
for kind in prepare shape; do
  name=c0a03-d1-c1 args=("${copy_args[@]}")
  [ "$kind" = prepare ] || { name=c0a03-d1-w1-r1 args=("${first_args[@]}"); }
  fresh
  wrapped "$name" "$kind" "${args[@]}"
  [ "$code" = 0 ] && [ "$(cat "$work/out")" = "$name" ] || fail "the wrapper made no $kind Job (code $code): $(cat "$work/err")"
  calls "kubectl create --dry-run=server -f -" "kubectl create -f -"
  [ "$(created 1) $(created 2)" = "[\"$kind\",\"--namespace\"] [\"trial\",\"$kind\"]" ] || fail "the $kind Jobs run $(created 1), then $(created 2)"
  for rule in admits role; do
    fresh
    FAKE_RULE=$rule wrapped "$name" "$kind" "${args[@]}"
    [ "$code" = 1 ] && [ ! -s "$work/out" ] || fail "where the cluster $rule the real form, the wrapper ended with $code"
    calls "kubectl create --dry-run=server -f -"
  done
done
fresh
wrapped c0a03-d1-c1-end end-run --namespace example-ns --job c0a03-d1-c1 --at "$(date -u -d '+1 hour' +%Y-%m-%dT%H:%M:%SZ)"
[ "$code" = 0 ] || fail "the wrapper made no end-run Job: $(cat "$work/err")"
calls "kubectl create -f -"
[ "$(created 1)" = '["end-run","--namespace"]' ] || fail "the wrapper changed the end-run Job: $(created 1)"
echo "ok: the trial's Jobs call the closed list alone, print made-up files alone, and no real copy or run is made for its campaign"
