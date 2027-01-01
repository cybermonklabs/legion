#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
root=$(cd -- "$lib/../../.." && pwd -P)
# shellcheck source=bazel/sh/test-lib.sh
. "$root/bazel/sh/test-lib.sh"
work=$(mktemp -d "${TMPDIR:-/tmp}/daemon-go-job-credentials.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT

unset "${!GIT_@}"
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_CEILING_DIRECTORIES="$work"
export GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@example.invalid
export GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@example.invalid

repo=$work/repo
bin=$work/bin
mkdir -p "$bin" "$repo/scripts/e2e/lib" "$repo/scripts/e2e/docs" "$repo/.github/scripts"
cp "$root/scripts/e2e/daemon-go-job.sh" "$root/scripts/e2e/daemon-go-job.yaml" "$repo/scripts/e2e/"
cp "$lib/daemon-go-job-bazel.py" "$lib/daemon-go-ci-only-report.jq" "$repo/scripts/e2e/lib/"
printf 'exit 0\n' >"$repo/scripts/e2e/step.sh"
# shellcheck disable=SC2016 # The backticks are Markdown's code marks.
printf 'Tools: `bash`\nCases: `a-case`\n' >"$repo/scripts/e2e/docs/step.md"
printf 'tools: []\n' >"$repo/.github/ci-tools.yaml"
printf 'ci_tools_digest() { printf %%064d 0; }\nci_tools_field() { echo 1; }\n' >"$repo/.github/scripts/ci-tools.sh"
printf '#!/usr/bin/env bash\necho postgres -c fsync=off\n' >"$repo/.github/scripts/postgres-service-settings.sh"
chmod +x "$repo/.github/scripts/postgres-service-settings.sh"
git init -q --template= -b main "$repo"
git -C "$repo" add -A
git -C "$repo" commit -qm base
git -C "$repo" update-ref refs/remotes/origin/main HEAD

export FIXTURE_TAR
FIXTURE_TAR=$(command -v tar)
for job in a-job retry-job; do
  mkdir -p "$work/$job/artifacts"
  printf '%s\n' "$job" >"$work/$job/artifacts/from-job"
  "$FIXTURE_TAR" -cf "$work/$job.tar" -C "$work/$job" artifacts
done

cat >"$bin/gcloud" <<'BASH'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$GCLOUD_CALLS"
if [ "$JOB_CASE" = exhaust ]; then
  case "$*" in
    *'/legion-snapshot/'*custom_fields.sha256*)
      if ! grep -q ' cp .*/legion-snapshot/' "$GCLOUD_CALLS" &&
        [ "$(grep -c '/legion-snapshot/.*custom_fields.sha256' "$GCLOUD_CALLS")" -le 5 ]; then
        echo 'cannot create transient scope: snapshot' >&2
        exit 1
      fi ;;
    *' cp gs://'*/verdict.tsv*) exit 1 ;;
    *' cp gs://'*/step-1.log*) echo 'cannot create transient scope: step log' >&2; exit 1 ;;
  esac
fi
if [ "$JOB_CASE" = transient ] && [[ $3 == */verdict.tsv ]] &&
  [ "$(grep -c ' cp .*verdict.tsv ' "$GCLOUD_CALLS")" = 1 ]; then
  echo 'transient scope not created: verdict read' >&2
  exit 1
fi
case "$*" in
  *' cp gs://'*/shared-cache-miss-a-job-pod*)
    if [ "$JOB_CASE" = wrong-marker ]; then printf 'foreign-job a-job-pod\n'; else printf 'a-job a-job-pod\n'; fi >"$4"
    exit 0 ;;
  *' cp gs://'*/shared-cache-miss-retry-job-pod*) printf 'retry-job retry-job-pod\n' >"$4"; exit 0 ;;
esac
if [[ $3 == gs://*/out/* && $1 == storage && $2 == cp ]]; then
  for facts in "$JOB_STATE"/*.facts; do
    read -r attempt prefix <"$facts"
    [[ $3 == "$prefix/"* ]] || continue
    job=${facts##*/}
    job=${job%.facts}
    case "$3" in
      */verdict.tsv) printf '1\tscripts/e2e/step.sh\tPASS\tscript\n' >"$4" ;;
      */run.json)
        read -r run <"$JOB_STATE/run"
        [ "$JOB_CASE" != foreign-receipt ] || job=a-job
        jq -n --arg run "$run" --arg job "$job" '{run: $run, job: $job, step_exit_codes: [0], build_dispatch: []}' >"$4" ;;
      */artifacts.tar) cp "$JOB_STATE/../$job.tar" "$4" ;;
      *) printf '%s\n' "$job" >"$4" ;;
    esac
    exit 0
  done
  exit 1
fi
case "$*" in
  *'/legion-snapshot/'*custom_fields.sha256*|*'/gomodcache/'*custom_fields.sha256*)
    if [ -f "$JOB_STATE/a-job.json" ]; then printf '2 %064d\n' 0; exit 0; fi
    ;;&
  *'/legion-snapshot/'*custom_fields.sha256*) ! grep -q ' cp .*/legion-snapshot/' "$GCLOUD_CALLS" || printf '1 %064d\n' 0 ;;
  *custom_fields.sha256*) printf '1 %064d\n' 0 ;;
  *' objects describe '*) echo 1 ;;
esac
BASH
cat >"$bin/bazel" <<'BASH'
#!/usr/bin/env bash
BASH
cat >"$bin/tar" <<'BASH'
#!/usr/bin/env bash
case "$1" in
  -cf) : >"$2" ;;
  -xf) exec "$FIXTURE_TAR" "$@" ;;
esac
BASH
cat >"$bin/kubectl" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"$JOB_STATE/kubectl"
fail_job() {
  local job=$1 reason=PodFailurePolicy
  [ "$JOB_CASE" != wrong-reason ] || reason=BackoffLimitExceeded
  jq --arg reason "$reason" --arg msg "Container test for pod builds/$job-pod failed with exit code 75 matching FailJob rule at index 0" \
    '.status = {failed: 1, conditions: [{type: "Failed", status: "True", reason: $reason, message: $msg}]}' "$JOB_STATE/$job.json"
}
args=" $* "
case "$args" in
  *' --dry-run=server '*) printf kueue.x-k8s.io/multikueue ;;
  *' create '*)
    job=a-job
    [ ! -f "$JOB_STATE/a-job.facts" ] || job=retry-job
    python3 -c '
import json, sys, yaml
from pathlib import Path

manifest = yaml.safe_load(Path(sys.argv[1]).read_text())
state = Path(sys.argv[2])
name = sys.argv[3]
meta = manifest["metadata"]
meta.update(name=name, uid=f"{name}-uid", resourceVersion="1")
first_container = manifest["spec"]["template"]["spec"]["containers"][0]
env = {entry["name"]: entry.get("value") for entry in first_container["env"]}
if name == "a-job":
    (state / "run").write_text(env["INPUT"].split("/")[-1] + "\n")
(state / f"{name}.facts").write_text("{} {}\n".format(meta["labels"]["example.test/run"], env["OUTPUT"]))
(state / f"{name}.pins").write_text(" ".join(env[key] for key in
    ["INPUT", "CONFIG_GENERATION", "SNAPSHOT_GENERATION", "MODULES_GENERATION"]) + "\n")
(state / f"{name}.json").write_text(json.dumps({"metadata": meta, "status": {}}))
' "${@: -3:1}" "$JOB_STATE" "$job"
    if [ "$job" = retry-job ]; then
      case "$JOB_CASE" in
        cache-replay|ambiguous) echo 'create response lost' >&2; exit 1 ;;
        interrupt|conflict|reused-name|unreadable|unlisted|not-found)
          exec python3 -c 'import os, signal, sys
signal.signal(signal.SIGTERM, signal.SIG_DFL)
os.kill(int(open(sys.argv[1]).read()), signal.SIGTERM)
os.kill(os.getpid(), signal.SIGTERM)
' "$JOB_STATE/client-pid" ;;
      esac
    fi
    if [ "${@: -1}" = json ]; then cat "$JOB_STATE/$job.json"; else printf '%s' "$job"; fi ;;
  *' get jobs -l '*)
    key=${*: -3:1}
    case "$JOB_CASE" in
      unlisted) echo 'cannot list replacement Jobs' >&2; exit 1 ;;
      not-found) printf '{"items":[]}\n'; exit 0 ;;
    esac
    jq -s --arg case "$JOB_CASE" --arg run "${key#*=}" '
      {items: [ .[] | select(.metadata.labels["example.test/run"] == $run) |
        ., (if $case == "ambiguous" then .metadata.name = "other-job" | .metadata.uid = "other-uid" else empty end)]}
    ' "$JOB_STATE"/*.json ;;
  *' get job '*)
    job="${args#* get job }"
    job=${job%% *}
    if [ "$job" = a-job ]; then
      case "$JOB_CASE" in
        ''|exhaust|transient) ;;
        *) fail_job "$job"; exit 0 ;;
      esac
    fi
    if [ "$JOB_CASE" = transient ] && [ "$(grep -c ' get job a-job ' "$JOB_STATE/kubectl")" = 1 ]; then
      echo 'transient scope not created: Job read' >&2
      exit 1
    fi
    case "$JOB_CASE" in
      repeat-miss) fail_job "$job" ;;
      interrupt) cat "$JOB_STATE/$job.json" ;;
      unreadable) echo 'cannot read the replacement Job' >&2; exit 1 ;;
      reused-name) jq '.metadata.uid = "different-uid"' "$JOB_STATE/$job.json" ;;
      conflict)
        if [ ! -s "$JOB_STATE/deletes" ]; then
          cat "$JOB_STATE/$job.json"
        else
          jq '.metadata.resourceVersion = "2" | .status.conditions = [{type: "Complete", status: "True"}]' "$JOB_STATE/$job.json"
        fi ;;
      *) jq '.status.conditions = [{type: "Complete", status: "True"}]' "$JOB_STATE/$job.json" ;;
    esac ;;
  *' delete --raw '*)
    path="${args#* delete --raw }"
    path=${path%% *}
    printf '%s %s\n' "${path##*/}" "$(jq -c .preconditions "${@: -1}")" >>"$JOB_STATE/deletes"
    if [ "$JOB_CASE" = conflict ]; then echo '409 Conflict' >&2; exit 1; fi
    rm -- "$JOB_STATE/${path##*/}.json" ;;
  *' delete job '*)
    job="${args#* delete job }"
    job=${job%% *}
    if [ "$job" = -l ]; then
      selector="${args#* delete job -l }"
      selector=${selector%% *}
      for candidate in "$JOB_STATE"/*.json; do
        if jq -e --arg key "${selector%%=*}" --arg value "${selector#*=}" \
          '.metadata.labels[$key] == $value' "$candidate" >/dev/null; then
          printf 'unconditional %s\n' "$(jq -r .metadata.name "$candidate")" >>"$JOB_STATE/deletes"
          rm -- "$candidate"
        fi
      done
      exit 0
    fi
    echo "unconditional $job" >>"$JOB_STATE/deletes"
    rm -- "$JOB_STATE/$job.json" ;;
  *) exit 1 ;;
esac
BASH
printf '#!/usr/bin/env bash\nexit 0\n' >"$bin/sleep"
cat >"$bin/envoy" <<'BASH'
#!/usr/bin/env bash
settings=$(jq '.worker.bucket = .bucket' "$LEGION_BUILD_JOB_SETTINGS") && printf '%s\n' "$settings" >"$LEGION_BUILD_JOB_SETTINGS"
echo '[]'
BASH
chmod +x "$bin"/*
export GCLOUD_CALLS JOB_STATE

client() {
  local worker=$1 bucket=${2:-example-shared}
  jq -n --arg bucket "$bucket" --argjson worker "$worker" '{bucket: $bucket, labelDomain: "example.test", managerKubeconfig: "none",
    nodeSelector: {pool: "build"}, owner: "o", project: "p", worker: $worker}' >"$work/settings.json"
  JOB_STATE=$(mktemp -d "$work/job-state.XXXXXXXX")
  GCLOUD_CALLS=$JOB_STATE/gcloud-calls
  : >"$GCLOUD_CALLS"
  : >"$JOB_STATE/deletes"
  rm -rf -- "$work/out"
  status=0
  PATH="$bin:$PATH" TMPDIR="$work" LEGION_BUILD_JOB_SETTINGS="$work/settings.json" JOB_CASE="${job_case:-}" \
    bash -c 'printf "%s\n" "$$" >"$JOB_STATE/client-pid"; exec bash "$@"' _ \
    "$repo/scripts/e2e/daemon-go-job.sh" --no-nats --ref HEAD --step script:scripts/e2e/step.sh \
    --session s --session-title "${title-t}" --out "$work/out" >"$work/client.log" 2>&1 || status=$?
}
submit() {
  local name=$1
  client "$2"
  check "$name: the run passes" "$([ "$status" = 0 ] && grep -qx 'VERDICT pass' "$work/client.log" && echo true || echo false)"
  [ "$status" = 0 ] || cat "$work/client.log"
  check "$name: it uploads to the shared bucket and the worker's" \
    "$([ -n "$(uploads_to example-shared)" ] && [ -n "$(uploads_to example-worker)" ] && echo true || echo false)"
}
refused() {
  local name=$1
  shift
  client "$@"
  check "$name: the client refuses it and calls no bucket" \
    "$([ "$status" = 2 ] && [ ! -s "$GCLOUD_CALLS" ] && echo true || echo false)"
}
calls_on() { grep -F "gs://$1/" "$GCLOUD_CALLS" || true; }
uploads_to() { calls_on "$1" | grep -F ' cp --if-generation-match=0 ' || true; }
run_manual_delete() {
  local -a command
  read -r -a command < <(sed -n 's/^.*: \(kubectl .* delete job .*\)$/\1/p' "$work/client.log") || return 1
  [ "${command[*]:0:7}" = 'kubectl --kubeconfig none -n builds delete job' ] || return 1
  JOB_CASE='' "$bin/kubectl" "${command[@]:1}"
}

account='--impersonate-service-account=stager@example.test'
worker='{"cluster": "worker-a", "bucket": "example-worker", "account": "stager@example.test"}'
submit account "$worker"
check "the worker's account: every call on the worker's bucket uses it" "$(is "$(calls_on example-worker | grep -vF -- "$account")" '')"
check "the worker's account: no call on the shared bucket uses it" "$(is "$(calls_on example-shared | grep -F -- "$account")" '')"
title='' submit changed-settings "$worker"
check "settings that name the shared bucket for the worker after the client's check: no call on it uses the account" \
  "$([ "$(jq -r .worker.bucket "$work/settings.json")" = example-shared ] && is "$(calls_on example-shared | grep -F -- "$account")" '')"
submit no-account '{"cluster": "worker-a", "bucket": "example-worker"}'
check 'no account in the settings: no call uses one' "$(is "$(grep -F -- --impersonate-service-account "$GCLOUD_CALLS")" '')"

same='{"cluster": "worker-a", "bucket": "example-shared", "account": "stager@example.test"}'
refused 'an account for the shared bucket' "$same"
refused 'an account for the shared bucket, written with a line break' "$same" $'example-shared\n'
refused 'an account for the shared bucket, written with a slash' "$same" example-shared/
refused 'an account that is a line break' '{"cluster": "worker-a", "bucket": "example-worker", "account": "\n"}'
refused 'an account without a bucket for the worker' '{"cluster": "worker-a", "account": "stager@example.test"}'

job_case=transient client "$worker"
check 'transient kubectl and gcloud reads recover the verdict and keep the completed Job' \
  "$([ "$status" = 0 ] && [ -s "$JOB_STATE/a-job.json" ] && [ ! -s "$JOB_STATE/deletes" ] &&
    [ "$(grep -c ' create -f ' "$JOB_STATE/kubectl")" = 1 ] &&
    [ "$(grep -c ' get job a-job ' "$JOB_STATE/kubectl")" = 3 ] &&
    [ "$(grep -c ' cp .*verdict.tsv ' "$GCLOUD_CALLS")" = 2 ] &&
    grep -qx 'VERDICT pass' "$work/client.log" && echo true || echo false)"

job_case=exhaust client "$worker"
check 'exhaustion keeps the completed Job and fails the verdict read after five tries' \
  "$([ "$status" = 3 ] && [ -s "$JOB_STATE/a-job.json" ] && [ ! -s "$JOB_STATE/deletes" ] &&
    [ "$(grep -c ' cp .*verdict.tsv ' "$GCLOUD_CALLS")" = 5 ] && echo true || echo false)"
for object in legion-snapshot step-1.log; do
  check "the exhausted $object call has a terminal diagnostic" \
    "$(is "$(grep -c "giving up after 5 tries: gcloud storage .*${object}" "$work/client.log")" 1)"
done

job_case=cache-replay client "$worker"
read -r first first_output <"$JOB_STATE/a-job.facts"
read -r second second_output <"$JOB_STATE/retry-job.facts"
check 'a confirmed cache miss keeps the exact failed Job and submits one replacement' \
  "$([ "$status" = 0 ] && [ -s "$JOB_STATE/a-job.json" ] && [ ! -s "$JOB_STATE/deletes" ] &&
    [ "$(grep -c ' create -f ' "$JOB_STATE/kubectl")" = 2 ] && echo true || echo false)"
check 'the replacement uses a distinct label and bucket prefix and is adopted by its label' \
  "$([ "$first" != "$second" ] && [ "$first_output" != "$second_output" ] &&
    [ "$(grep -c " get jobs -l example.test/run=$second " "$JOB_STATE/kubectl")" = 1 ] &&
    grep -q 'which this run uses' "$work/client.log" && echo true || echo false)"
read -r first_input first_config first_snapshot first_modules <"$JOB_STATE/a-job.pins"
check 'the replacement reuses the immutable input and repins both shared cache generations' \
  "$(is "$(cat "$JOB_STATE/retry-job.pins")" "$first_input $first_config 2 2")"
check 'both shared cache generations changed' "$(is "$first_snapshot $first_modules" '1 1')"
check 'verdict, receipt, both logs and artifacts come from the replacement' \
  "$([ "$status" = 0 ] && grep -qx 'VERDICT pass' "$work/client.log" &&
    [ "$(grep -c " cp $second_output/verdict.tsv " "$GCLOUD_CALLS")" = 1 ] &&
    jq -e --arg run "$first" '.run == $run and .job == "retry-job" and .job_failed_pods == 0' "$work/out/run.json" >/dev/null &&
    grep -qx retry-job "$work/out/step-1.log" && grep -qx retry-job "$work/out/step-1.stderr.log" &&
    grep -qx retry-job "$work/out/artifacts/from-job" && echo true || echo false)"

for job_case in wrong-marker wrong-reason repeat-miss ambiguous foreign-receipt; do
  client "$worker"
  creates=2
  case "$job_case" in wrong-marker|wrong-reason) creates=1 ;; esac
  check "$job_case: bounded create count, neither Job deleted, no verdict" \
    "$([ "$status" = 3 ] && [ -s "$JOB_STATE/a-job.json" ] && [ ! -s "$JOB_STATE/deletes" ] &&
      [ "$(grep -c ' create -f ' "$JOB_STATE/kubectl")" = "$creates" ] &&
      ! grep -q '^VERDICT ' "$work/client.log" && echo true || echo false)"
  case "$job_case" in
    ambiguous)
      check 'an ambiguous adoption names both matching Jobs and does not look up again' \
        "$([ "$(grep -c ' get jobs -l ' "$JOB_STATE/kubectl")" = 1 ] &&
          grep -Fwq 'retry-job' "$work/client.log" && grep -Fwq 'other-job' "$work/client.log" &&
          echo true || echo false)" ;;
    foreign-receipt)
      check 'a receipt from the original Job is refused before it reaches the output directory' \
        "$([ ! -e "$work/out/run.json" ] && grep -Fq 'run.json does not identify Job retry-job' "$work/client.log" && echo true || echo false)" ;;
  esac
done
unset job_case

for job_case in interrupt conflict; do
  client "$worker"
  check "$job_case: interrupted replacement is looked up by its own label" \
    "$([ "$status" = 143 ] && [ -s "$JOB_STATE/a-job.json" ] &&
      [ "$(grep -c ' create -f ' "$JOB_STATE/kubectl")" = 2 ] &&
      [ "$(grep -c ' get jobs -l example.test/run=.*-retry ' "$JOB_STATE/kubectl")" = 1 ] && echo true || echo false)"
  check "$job_case: only the replacement's UID and resourceVersion reach the delete" \
    "$(is "$(cat "$JOB_STATE/deletes")" 'retry-job {"uid":"retry-job-uid","resourceVersion":"1"}')"
  if [ "$job_case" = interrupt ]; then
    check 'the unfinished replacement is deleted' "$(test ! -f "$JOB_STATE/retry-job.json" && echo true || echo false)"
  else
    check 'a replacement that completed during the delete is kept' \
      "$([ -s "$JOB_STATE/retry-job.json" ] && grep -qx 'daemon-go-job: kept finished Job retry-job' "$work/client.log" && echo true || echo false)"
  fi
done
unset job_case

job_case=reused-name client "$worker"
check 'cancellation refuses a Job with the expected name and label but a different UID' \
  "$([ "$status" = 143 ] && [ -s "$JOB_STATE/a-job.json" ] && [ -s "$JOB_STATE/retry-job.json" ] &&
    [ ! -s "$JOB_STATE/deletes" ] && grep -Fq 'cannot confirm the identity of Job retry-job' "$work/client.log" && echo true || echo false)"

job_case=unreadable client "$worker"
check 'cancellation keeps both Jobs when the replacement cannot be read' \
  "$([ "$status" = 143 ] && [ -s "$JOB_STATE/a-job.json" ] && [ -s "$JOB_STATE/retry-job.json" ] &&
    [ ! -s "$JOB_STATE/deletes" ] && [ "$(grep -c ' get job retry-job ' "$JOB_STATE/kubectl")" = 5 ] &&
    echo true || echo false)"
check 'the printed command for the unreadable replacement removes only that Job' \
  "$(run_manual_delete && [ -s "$JOB_STATE/a-job.json" ] && [ ! -e "$JOB_STATE/retry-job.json" ] &&
    [ "$(cat "$JOB_STATE/deletes")" = 'unconditional retry-job' ] && echo true || echo false)"

for job_case in unlisted not-found; do
  client "$worker"
  check "$job_case: cancellation leaves both Jobs and keeps the signal status" \
    "$([ "$status" = 143 ] && [ -s "$JOB_STATE/a-job.json" ] && [ -s "$JOB_STATE/retry-job.json" ] &&
      [ ! -s "$JOB_STATE/deletes" ] && echo true || echo false)"
  check "$job_case: the printed command removes only the replacement by its label" \
    "$(run_manual_delete && [ -s "$JOB_STATE/a-job.json" ] && [ ! -e "$JOB_STATE/retry-job.json" ] &&
      [ "$(cat "$JOB_STATE/deletes")" = 'unconditional retry-job' ] && echo true || echo false)"
done
unset job_case

mkdir -p "$work/tested/scripts/e2e" "$work/step/artifacts"
# shellcheck disable=SC2016 # The step's own shell expands this.
printf 'env\necho a-case >>"$LEGION_E2E_CASE_RECEIPTS"\n' >"$work/tested/scripts/e2e/step.sh"
go_tests=postgres://postgres:ci@localhost:5432/postgres
(
  cd "$work/tested"
  # shellcheck source-path=SCRIPTDIR source=daemon-go-job-run.sh
  . "$lib/daemon-go-job-run.sh"
  psql() { :; }
  export DISPATCH_TEST_DATABASE_URL=$go_tests BROKER_TEST_DATABASE_URL=$go_tests
  export LEGION_TEST_PG_DSN=$go_tests LEGION_E2E_PG_DSN=$go_tests
  daemon_go_script_step 1 '{"script": "scripts/e2e/step.sh", "tools": ["bash"], "cases": ["a-case"]}' \
    "$go_tests" "$work/step/scratch" "$work/step" "$PATH"
) >"$work/step.log" 2>&1 || cat "$work/step.log"
check 'a script step: it has a database of its own' \
  "$(grep -q '^DATABASE_URL=.*/script_step_1?' "$work/step/step-1.log" && echo true || echo false)"
check "a script step: no variable holds the Go tests' database connection" \
  "$(is "$(grep -F "=$go_tests" "$work/step/step-1.log")" '')"

summary daemon-go-job-credentials
