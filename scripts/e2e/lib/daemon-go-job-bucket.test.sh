#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
e2e=$(cd -- "$lib/.." && pwd -P)
scratch=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/daemon-go-job-bucket.XXXXXXXX")
scratch=$(cd -- "$scratch" && pwd -P)
other_server=''
trap 'if [ -n "$other_server" ]; then kill -- "$other_server" 2>/dev/null || true; fi; rm -rf -- "$scratch"' EXIT
mkdir "$scratch/bin" "$scratch/tmp" "$scratch/gcs"
failed=0

expect() {
  local label=$1 got=$2 want=$3
  if [[ $got = "$want" ]]; then
    printf 'PASS %s\n' "$label"
  else
    printf 'FAIL %s: got %q, want %q\n' "$label" "$got" "$want" >&2
    failed=1
  fi
}

cat >"$scratch/bin/gcloud" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"$FAKE_GCS/calls"
[ "$1" = storage ] || exit 2
shift
args=() match='' format='' sha=''
for arg in "$@"; do
  case $arg in
    --if-generation-match=*) match=${arg#*=} ;;
    --format=*) format=${arg#*=} ;;
    --custom-metadata=sha256=*) sha=${arg#*=sha256=} ;;
    --*) ;;
    *) args+=("$arg") ;;
  esac
done
path() { local url=${1%%#*}; printf '%s/%s' "$FAKE_GCS" "${url#gs://}"; }
generation() { echo $(($(cat "$FAKE_GCS/counter") + 1)) >"$FAKE_GCS/counter" && cp "$FAKE_GCS/counter" "$1.generation"; }
missing() { echo "no object $1" >&2; exit 1; }
case "${args[0]} ${args[1]:-}" in
  cp\ *)
    src=${args[1]} dst=${args[2]}
    if [[ $src = gs://* ]]; then
      file=$(path "$src")
      [ -f "$file" ] || missing "$src"
      [[ $src != *#* || ${src#*#} = "$(cat "$file.generation")" ]] || missing "$src"
      src=$file
      if [[ ${FAKE_CANCEL_DURING_RETRY:-} = true && $src = */step-1.log && ! -e "$FAKE_GCS/salvage-first-attempt" ]]; then
        touch "$FAKE_GCS/salvage-first-attempt"
        echo 'transient scope: first exit-time copy refused' >&2
        exit 1
      fi
      if [[ ${FAKE_STALL_COPY:-} = true && $src = */step-1.log && ! -e "$FAKE_GCS/copy-started" ]]; then
        bash -c '
          finish_after_term() {
            trap "" TERM
            /bin/sleep 4
            touch "$FAKE_GCS/copy-outlived-timeout"
          }
          trap finish_after_term TERM
          printf "%s\n" "$BASHPID" >"$FAKE_GCS/copy-worker-pid"
          date +%s%3N >"$FAKE_GCS/copy-started"
          /bin/sleep 20
        ' &
        wait
      elif [[ ${FAKE_STALL_COPY:-} = true && $src = */step-1.log ]]; then
        touch "$FAKE_GCS/copy-retried"
        worker=$(<"$FAKE_GCS/copy-worker-pid")
        if read -r worker_stat 2>/dev/null <"/proc/$worker/stat" && [[ $worker_stat != *') Z '* ]]; then
          touch "$FAKE_GCS/retry-overlapped-copy-worker"
        fi
      fi
    fi
    if [[ $dst = gs://* ]]; then
      file=$(path "$dst")
      current=0
      [ ! -f "$file" ] || current=$(cat "$file.generation")
      [[ -z $match || $match = "$current" ]] || { echo "precondition failed: $dst" >&2; exit 1; }
      mkdir -p "$(dirname "$file")"
      cp "$src" "$file"
      generation "$file"
      if [ -n "$sha" ]; then printf %s "$sha" >"$file.sha256"; else rm -f "$file.sha256"; fi
    else
      cp "$src" "$dst"
    fi ;;
  'objects describe')
    file=$(path "${args[2]}")
    if [ ! -f "$file" ] && [[ ${args[2]} = */gomodcache/*.tar ]]; then
      mkdir -p "$(dirname "$file")"
      printf 'modules\n' >"$file"
      generation "$file"
      sha256sum <"$file" | cut -d ' ' -f1 | tr -d '\n' >"$file.sha256"
    fi
    [ -f "$file" ] || missing "${args[2]}"
    case $format in
      'value(generation)') cat "$file.generation" ;;
      'value(generation,custom_fields.sha256)') printf '%s\t%s\n' "$(cat "$file.generation")" "$(cat "$file.sha256" 2>/dev/null)" ;;
      'value(size)') stat -c %s "$file" ;;
      *) exit 2 ;;
    esac ;;
  'objects update')
    [ -f "$(path "${args[2]}")" ] || missing "${args[2]}" ;;
  'objects list')
    if [ -f "$(path "${args[2]}")" ]; then printf '[{"name": "%s"}]\n' "${args[2]}"; else echo '[]'; fi ;;
  *) exit 2 ;;
esac
BASH
cat >"$scratch/bin/kubectl" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"$FAKE_GCS/kubectl"
file='' previous=''
for arg in "$@"; do
  [ "$previous" != -f ] || file=$arg
  previous=$arg
done
replace_job() {
  printf '{"metadata":{"name":"daemon-go-fake","uid":"replacement-uid","resourceVersion":"8","labels":{"example.test/run":"other-run"}},"status":{"active":1}}' \
    >"$FAKE_GCS/unfinished-job"
}
case " $* " in
  *' --dry-run=server '*) printf kueue.x-k8s.io/multikueue ;;
  *' create '*)
    mapfile -t env < <(python3 -c 'import sys, yaml
job = yaml.safe_load(open(sys.argv[1]))
env = {e["name"]: e.get("value") for e in job["spec"]["template"]["spec"]["containers"][0]["env"]}
print(env["INPUT"]); print(env["OUTPUT"]); print(env["CONFIG_GENERATION"])
print(job["metadata"]["labels"]["example.test/run"])' "$file")
    config=$FAKE_GCS/${env[0]#gs://}/config.json
    [ "$(cat "$config.generation")" = "${env[2]}" ] && cp "$config" "$FAKE_GCS/pod-config.json"
    output=$FAKE_GCS/${env[1]#gs://}
    mkdir -p "$output" "$FAKE_GCS/pod/artifacts"
    printf '1\tTestA\tPASS\t.\n2\tTestStats\tPASS\t.\n' >"$output/verdict.tsv"
    printf '{"step_exit_codes": [0, 0]}\n' >"$output/run.json"
    : >"$output/step-1.log"
    : >"$output/step-1.stderr.log"
    : >"$output/step-2.log"
    : >"$output/step-2.stderr.log"
    tar -C "$FAKE_GCS/pod" -cf "$output/artifacts.tar" artifacts
    for object in verdict.tsv run.json step-{1,2}{,.stderr}.log artifacts.tar; do echo 1 >"$output/$object.generation"; done
    if [[ ${FAKE_CANCEL_DURING_CREATE:-} = true || ${FAKE_CANCEL_DURING_RETRY:-} = true ]]; then
      touch "$FAKE_GCS/cancelled-job-created"
      jq -cn --arg run "${env[3]}" '{metadata:{name:"daemon-go-fake",uid:"fixture-uid",resourceVersion:"7",labels:{"example.test/run":$run}},status:{active:1}}' \
        >"$FAKE_GCS/unfinished-job"
      if [[ ${FAKE_REPLACE_JOB:-} = before-read ]]; then replace_job; fi
      if [[ ${FAKE_CANCEL_DURING_CREATE:-} = true ]]; then kill -TERM -- "$(<"$FAKE_GCS/launcher-pid")"; fi
      if [[ ${FAKE_LOST_CREATE:-} = true ]]; then exit 1; fi
    fi
    if [[ $* = *'.metadata.uid'* ]]; then
      printf 'daemon-go-fake\tfixture-uid'
    else
      printf daemon-go-fake
    fi ;;
  *' get jobs '*)
    [[ ${FAKE_LOST_CREATE:-} = true && -f "$FAKE_GCS/unfinished-job" ]]
    jq -c '{items:[., {metadata:{name:"unrelated",uid:"unrelated-uid",labels:{"example.test/run":"other-run"}}}]}' "$FAKE_GCS/unfinished-job" ;;
  *' get job '*)
    if [[ ${FAKE_CANCEL_DURING_RETRY:-} = true && " $* " != *' --ignore-not-found '* && ! -e "$FAKE_GCS/poll-retry-ready" ]]; then
      touch "$FAKE_GCS/poll-retry-ready"
      echo 'temporary read error' >&2
      exit 1
    fi
    if [[ ${FAKE_CANCEL_DURING_CREATE:-} = true || ${FAKE_CANCEL_DURING_RETRY:-} = true ]]; then
      [ ! -f "$FAKE_GCS/unfinished-job" ] || cat "$FAKE_GCS/unfinished-job"
      exit 0
    fi
    if [[ ${FAKE_STALL_GET:-} = true && ! -e "$FAKE_GCS/first-get-started" ]]; then
      touch "$FAKE_GCS/first-get-started"
      /bin/sleep 6
      touch "$FAKE_GCS/first-get-finished"
    fi
    if [[ ${FAKE_STALL_FINAL_GET:-} = true ]]; then
      if [ -e "$FAKE_GCS/complete-seen" ]; then
        touch "$FAKE_GCS/reopened-complete-job"
        /bin/sleep 8
      else
        date +%s%3N >"$FAKE_GCS/complete-seen"
      fi
    fi
    printf '{"spec": {"suspend": false}, "status": {"startTime": "2026-01-01T00:00:00Z", "failed": 0, "conditions": [{"type": "Complete", "status": "True"}]}}' ;;
  *' delete --raw /apis/batch/v1/namespaces/builds/jobs/daemon-go-fake '*)
    [[ ( ${FAKE_CANCEL_DURING_CREATE:-} = true || ${FAKE_CANCEL_DURING_RETRY:-} = true ) && -f "$FAKE_GCS/unfinished-job" ]]
    if [[ ${FAKE_REPLACE_JOB:-} = on-delete && ! -f "$FAKE_GCS/delete-conflict" ]]; then
      replace_job
      touch "$FAKE_GCS/delete-conflict"
    fi
    if ! jq -e --slurpfile current "$FAKE_GCS/unfinished-job" \
      '.preconditions == ($current[0].metadata | {uid,resourceVersion})' "$file" >/dev/null; then
      echo 'Error from server (Conflict): Job preconditions failed' >&2
      exit 1
    fi
    rm -- "$FAKE_GCS/unfinished-job" ;;
  *' delete job '*) ;;
  *) exit 1 ;;
esac
BASH
cat >"$scratch/bin/go" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
[[ $# == 6 && $1 == -C && $3 == list && $4 == -find && $5 == -json=Dir,ImportPath && $6 == . ]]
jq -cn --arg dir "$(realpath "$2")" '{Dir:$dir, ImportPath:"example.test/mod"}'
BASH
cat >"$scratch/bin/bazel" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
for arg in "$@"; do
  if [[ $arg == --query_file=* ]]; then query=${arg#*=}; fi
done
[[ $(<"$query") == *'//mod:*'*'labels(service,'*'//bazel/postgres:server_pg_stat'* ]]
if [[ ${FAKE_STALL_STDERR:-} = true ]]; then
  printf '%s\n' "$1" >"$FAKE_GCS/bazel-first-arg"
  (
    exec </dev/null >/dev/null 2>&1
    printf '%s\n' "$BASHPID" >"$FAKE_GCS/bazel-server-pid"
    end=$((SECONDS + 30))
    until [[ -e "$FAKE_GCS/verdict-seen" || $SECONDS -ge $end ]]; do /bin/sleep 0.05; done
    /bin/sleep 4
    touch "$FAKE_GCS/bazel-released-output"
  ) &
fi
jq -cn --arg service "${FIXTURE_SERVICE_LABEL:-//mod:stats_service}" '{
  type:"RULE", rule:{name:"//mod:stats", ruleClass:"timed_service_test", attribute:[
    {name:"args",type:"STRING_LIST",stringListValue:["300","$(rootpath :stats_service)","-test.run","^(TestStats)$$"]},
    {name:"service",type:"LABEL",stringValue:$service}
  ]}
}'
cat <<'JSONL'
{"type":"RULE","rule":{"name":"//mod:stats_service","ruleClass":"service_test_binary","attribute":[{"name":"args","type":"STRING_LIST","stringListValue":["-test.run","^(TestStats)$$"]},{"name":"env","type":"STRING_DICT","stringDictValue":[{"key":"DISPATCH_TEST_DATABASE_URL_FROM","value":"DISPATCH_PG_STAT_DATABASE_URL"}]},{"name":"services","type":"LABEL_LIST","stringListValue":["//bazel/postgres:server_pg_stat"]}]}}
{"type":"RULE","rule":{"name":"//bazel/postgres:server_pg_stat","attribute":[{"name":"args","type":"STRING_LIST","stringListValue":["-c","shared_preload_libraries=pg_stat_statements"]}]}}
JSONL
BASH
fixture_python=$(python3 -c 'import sys; print(sys.executable)')
export FIXTURE_PYTHON="$fixture_python"
cat >"$scratch/bin/python3" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
if [[ ${1:-} = -S && ${2:-} = -c && ${5:-} = kubectl && " ${*:5} " = *' get job daemon-go-fake '* ]]; then
  if [[ ${FAKE_STALL_GET:-} = true && $4 = 45 ]]; then
    set -- "$1" "$2" "$3" 2 "${@:5}"
  fi
  if [[ ${FAKE_IGNORE_SIGCHLD:-} = true ]]; then
    exec "$FIXTURE_PYTHON" -c '
import os, signal, sys
signal.signal(signal.SIGCHLD, signal.SIG_IGN)
os.execv(sys.executable, [sys.executable, *sys.argv[1:]])
' "$@"
  fi
fi
exec "$FIXTURE_PYTHON" "$@"
BASH
chmod +x "$scratch/bin/python3"
chmod +x "$scratch/bin/gcloud" "$scratch/bin/kubectl" "$scratch/bin/go" "$scratch/bin/bazel"
export FAKE_GCS="$scratch/gcs"
export PATH="$scratch/bin:$PATH"
echo 0 >"$FAKE_GCS/counter"

inputs=$(printf inputs | sha256sum | cut -d ' ' -f1)
jj_bytes=$scratch/jj
printf 'jj build\n' >"$jj_bytes"
jj_digest=$(sha256sum <"$jj_bytes" | cut -d ' ' -f1)
repo=$scratch/repo
mkdir -p "$repo/scripts/e2e/lib" "$repo/.github/scripts" "$repo/bazel/tools/prepush-strace" \
  "$repo/bazel/go" "$repo/bazel/postgres" "$repo/packages/envoy/scripts" "$repo/mod"
cp "$e2e/daemon-go-job.sh" "$e2e/daemon-go-job.yaml" "$repo/scripts/e2e/"
cp "$lib/daemon-go-job-bazel.py" "$repo/scripts/e2e/lib/"
for tool in daemon-go-events.jq daemon-go-job-checkout.sh daemon-go-job-run.sh daemon-go-job-shared.sh daemon-go-job-auth.go daemon-go-nats-image.py report-port.sh \
  daemon-go-job-fixtures.py daemon_go_job_test_selection.py daemon-go-job-envoy.py; do
  : >"$repo/scripts/e2e/lib/$tool"
done
: >"$repo/bazel/go/go_name_lists.py"
: >"$repo/bazel/go/go_build_tags.py"
: >"$repo/bazel/bazel_patterns.py"
: >"$repo/packages/envoy/scripts/database-skips.sh"
printf '#!/usr/bin/env bash\necho "postgres -c fsync=off"\n' >"$repo/.github/scripts/postgres-service-settings.sh"
chmod +x "$repo/.github/scripts/postgres-service-settings.sh"
cat >"$repo/bazel/tools/prepush-strace/install.sh" <<STUB
#!/usr/bin/env bash
[ "\$1" = --identity ] && echo "inputs=$inputs"
STUB
printf 'ci_tools_digest() { echo %s; }\nci_tools_field() { echo 0.0.1; }\n' "$jj_digest" >"$repo/.github/scripts/ci-tools.sh"
printf 'tools: {}\n' >"$repo/.github/ci-tools.yaml"
printf 'postgres_server(\n    name = "server_pg_stat",\n    args = ["-c", "shared_preload_libraries=pg_stat_statements"],\n)\n' >"$repo/bazel/postgres/BUILD.bazel"
printf 'module example.test/mod\n' >"$repo/mod/go.mod"
unset "${!GIT_@}"
git_env=(env GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.invalid GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.invalid)
"${git_env[@]}" git -C "$repo" init -q
"${git_env[@]}" git -C "$repo" add -A
"${git_env[@]}" git -C "$repo" commit -q -m base
"${git_env[@]}" git -C "$repo" update-ref refs/remotes/origin/main HEAD

store=gs://example-west/out/builds/prepush-strace/$inputs/strace
store_file=$FAKE_GCS/${store#gs://}
mkdir -p "$(dirname "$store_file")"
printf 'strace build\n' >"$store_file"
echo 1 >"$store_file.generation"
sha=$(sha256sum <"$store_file" | cut -d ' ' -f1)
jq -n --arg inputs "$inputs" --arg sha "$sha" '{inputs_sha256: $inputs, binary_sha256: $sha}' >"$(dirname "$store_file")/install-identity.json"
echo 2 >"$(dirname "$store_file")/install-identity.json.generation"
jj_file=$FAKE_GCS/example-west/out/builds/p/jj/$jj_digest/jj
mkdir -p "$(dirname "$jj_file")"
cp "$jj_bytes" "$jj_file"
echo 3 >"$jj_file.generation"
printf %s "$jj_digest" >"$jj_file.sha256"
echo 3 >"$FAKE_GCS/counter"

submit() {
  local name=$1 worker=$2 title=${3-t}
  shift 3 || shift $#
  jq -n --arg kube "$scratch/kubeconfig" --argjson worker "$worker" --argjson extra "${settings_extra:-null}" \
    '{bucket: "example-west", labelDomain: "example.test", managerKubeconfig: $kube, nodeSelector: {pool: "build"}, owner: "o", project: "p"}
      + (if $worker == null then {} else {worker: $worker} end) + ($extra // {})' >"$scratch/$name.json"
  status=0
  # shellcheck disable=SC2016 # The child records its own PID before exec.
  "${git_env[@]}" LEGION_BUILD_JOB_SETTINGS="$scratch/$name.json" TMPDIR="$scratch/tmp" \
    bash -c '
      if [[ ${FAKE_CANCEL_DURING_CREATE:-} = true || ${FAKE_CANCEL_DURING_RETRY:-} = true ]]; then
        printf "%s\n" "$$" >"$FAKE_GCS/launcher-pid"
      fi
      exec bash "$@"
    ' _ "$repo/scripts/e2e/daemon-go-job.sh" "$@" --no-nats --ref HEAD --step 'mod:.:TestA,TestStats' \
    --session s --session-title "$title" --out "$scratch/$name" 2>&1 |
    while IFS= read -r line; do
      printf '%s\n' "$line"
      if [[ ${FAKE_STALL_STDERR:-} = true && $line = 'VERDICT pass' ]]; then
        date +%s%3N >"$FAKE_GCS/verdict-seen"
      fi
    done >"$scratch/$name.log" || status=$?
}
render() { submit "$1" "$2" "${3-t}" --dry-run; }

job_facts() {
  python3 -c 'import json, sys, yaml
job = yaml.safe_load(open(sys.argv[1]))
pod = job["spec"]["template"]
env = {e["name"]: e.get("value") for e in pod["spec"]["containers"][0]["env"]}
annotations = pod["metadata"].get("annotations") or {}
elsewhere = [k for k in list(job["metadata"].get("labels") or {}) + list(job["metadata"].get("annotations") or {})
             + list(pod["metadata"].get("labels") or {}) if k.endswith("/cluster")]
print(json.dumps({"input": env["INPUT"], "output": env["OUTPUT"],
                  "cluster": annotations.get("example.test/cluster"), "elsewhere": elsewhere}))' "$1"
}

render worker '{"cluster": "worker-a", "bucket": "example-central", "account": "stager@example.test"}'
expect 'a worker: the client renders the Job' "$status" 0
facts=$(job_facts "$scratch/worker/job.yaml")
expect 'a worker: INPUT is in its bucket' "$(jq -r '.input | startswith("gs://example-central/in/builds/p/daemon-go-")' <<<"$facts")" true
expect 'a worker: OUTPUT is in its bucket' "$(jq -r '.output | startswith("gs://example-central/out/builds/p/daemon-go-")' <<<"$facts")" true
expect 'a worker: the pod template names its cluster' "$(jq -r .cluster <<<"$facts")" worker-a
expect 'a worker: no other part of the Job names a cluster' "$(jq -c .elsewhere <<<"$facts")" '[]'
expect 'a worker: ordinary and timed pg_stat tests render in separate steps' \
  "$(jq -c '[.steps[] | [.packages, .tests, (.database // "postgres")]]' "$scratch/worker/config.json")" \
  '[[["."],["TestA"],"postgres"],[["."],["TestStats"],"pg_stat"]]'

FIXTURE_SERVICE_LABEL=//mod:missing_service render missing-service null
expect 'a timed test whose service rule is missing: the client refuses' "$status" 2
expect 'a timed test whose service rule is missing: the refusal names the missing label' \
  "$(grep -c '//mod:stats: missing its evaluated service rule: .*//mod:missing_service' "$scratch/missing-service.log")" 1
expect 'a timed test whose service rule is missing: no manifest renders' \
  "$(test ! -f "$scratch/missing-service/job.yaml" && echo absent || echo present)" absent

render settings null
expect 'no worker: the client renders the Job' "$status" 0
facts=$(job_facts "$scratch/settings/job.yaml")
expect 'no worker: INPUT is in the settings bucket' "$(jq -r '.input | startswith("gs://example-west/in/builds/p/daemon-go-")' <<<"$facts")" true
expect 'no worker: OUTPUT is in the settings bucket' "$(jq -r '.output | startswith("gs://example-west/out/builds/p/daemon-go-")' <<<"$facts")" true
expect 'no worker: the Job names no cluster' "$(jq -c '[.cluster] + .elsewhere' <<<"$facts")" '[null]'

render bucketless '{"cluster": "worker-a"}'
expect 'a worker without a bucket: the client refuses' "$status" 2
expect 'a worker without a bucket: the refusal says what is missing' \
  "$(grep -c 'settings worker needs cluster and bucket' "$scratch/bucketless.log")" 1

render empty-cluster '{"cluster": "\n", "bucket": "example-central"}'
expect 'a line break cannot silently disable the worker pin' "$status" 2

render bucket-pattern '{"cluster": "worker-a", "bucket": "example-*"}'
expect 'a worker bucket must not be a wildcard' "$status" 2

render empty-account '{"cluster": "worker-a", "bucket": "example-central", "account": "\n"}'
expect 'a line break cannot silently disable impersonation' "$status" 2

render same-bucket-account '{"cluster": "worker-a", "bucket": "example-west", "account": "stager@example.test"}'
expect 'an account for the settings bucket itself: the client refuses' "$status" 2
expect 'an account for the settings bucket itself: the refusal says why' \
  "$(grep -c 'leave it out when worker.bucket is bucket' "$scratch/same-bucket-account.log")" 1

settings_extra='{"bucket": "example-west\n"}' render newline-settings-bucket '{"cluster": "worker-a", "bucket": "example-west", "account": "stager@example.test"}'
expect 'an account for the settings bucket written with a line break: the client refuses' "$status" 2

settings_extra='{"bucket": "example-west/"}' render slash-settings-bucket '{"cluster": "worker-a", "bucket": "example-west", "account": "stager@example.test"}'
expect 'an account for the settings bucket written with a slash: the client refuses' "$status" 2

render same-bucket '{"cluster": "worker-a", "bucket": "example-west"}'
expect 'a worker on the settings bucket without an account: the client renders the Job' "$status" 0

: >"$FAKE_GCS/calls"
submit run-worker '{"cluster": "worker-a", "bucket": "example-central", "account": "stager@example.test"}'
expect 'a worker run: the client reports a pass' "$status" 0
expect 'a worker run: the verdict' "$(grep -c '^VERDICT pass$' "$scratch/run-worker.log")" 1
run_input=$(job_facts "$scratch/run-worker/job.yaml" | jq -r .input)
expect 'a worker run: the pod finds its configuration in its bucket at the generation the Job names' \
  "$(jq -r .prepush_strace.object "$FAKE_GCS/pod-config.json")" "$store"
expect 'a worker run: the recorder is the store generation, not a copy in the run' \
  "$(jq -r .prepush_strace.generation "$FAKE_GCS/pod-config.json")" 1
expect 'a worker run: the run stages its pack, tools and configuration and nothing else' \
  "$(find "$FAKE_GCS/${run_input#gs://}" -type f ! -name '*.generation' ! -name '*.sha256' -printf '%f\n' | sort | tr '\n' ' ')" \
  'config.json legion.pack tools.tar '
expect 'a worker run: nothing of the run is in the settings bucket' \
  "$(find "$FAKE_GCS/example-west" -name 'daemon-go-*' | wc -l)" 0
expect 'a worker run: the client calls the worker bucket' \
  "$(grep -c 'gs://example-central/' "$FAKE_GCS/calls" | awk '{print ($1 > 0) ? "yes" : "no"}')" yes
expect 'a worker run: every call on the worker bucket impersonates the account' \
  "$(grep 'gs://example-central/' "$FAKE_GCS/calls" | grep -vc -- ' --impersonate-service-account=stager@example.test --verbosity=error$' || true)" 0
expect 'a worker run: the client reads its results in the worker bucket' \
  "$(grep -c '^storage cp gs://example-central/out/builds/p/daemon-go-[^ ]*/verdict.tsv ' "$FAKE_GCS/calls" || true)" 1
expect 'a worker run: no call on the settings bucket impersonates' \
  "$(grep 'gs://example-west/' "$FAKE_GCS/calls" | grep -c -- '--impersonate-service-account' || true)" 0
expect 'a worker run: the client keeps the run record' "$(jq -r .job "$scratch/run-worker/run.json")" daemon-go-fake

: >"$FAKE_GCS/calls"
FAKE_IGNORE_SIGCHLD=true submit run-unimpersonated '{"cluster": "worker-a", "bucket": "example-central"}'
expect 'a worker run without an account passes when the caller ignores SIGCHLD' "$status" 0
if [ "$status" != 0 ]; then cat "$scratch/run-unimpersonated.log" >&2; fi
expect 'a worker run without an account: no call impersonates' \
  "$(grep -c -- '--impersonate-service-account' "$FAKE_GCS/calls" || true)" 0

cat >"$scratch/bin/sleep" <<'BASH'
#!/usr/bin/env bash
if [[ $* = 15 && ${FAKE_CANCEL_DURING_RETRY:-} = true && -e "$FAKE_GCS/poll-retry-ready" ]]; then
  if [ ! -e "$FAKE_GCS/term-in-retry-window" ]; then
    touch "$FAKE_GCS/term-in-retry-window"
    kill -TERM -- "$(<"$FAKE_GCS/launcher-pid")"
  fi
  exit 0
fi
if [[ $* = 15 && ( ${FAKE_STALL_COPY:-} = true || ${FAKE_STALL_GET:-} = true ) ]]; then exit 0; fi
exec /bin/sleep "$@"
BASH
chmod +x "$scratch/bin/sleep"
"$FIXTURE_PYTHON" -c '
import os, sys, time
from pathlib import Path
os.setsid()
Path(sys.argv[1]).write_text(str(os.getpid()))
time.sleep(120)
' "$FAKE_GCS/other-server" &
other_server=$!
ready_end=$((SECONDS + 5))
until [ -s "$FAKE_GCS/other-server" ] || [ "$SECONDS" -ge "$ready_end" ]; do /bin/sleep 0.02; done
if [ ! -s "$FAKE_GCS/other-server" ] || [ "$(<"$FAKE_GCS/other-server")" != "$other_server" ]; then
  echo 'FAIL control: the other server did not start in its own process group' >&2
  exit 1
fi
FAKE_STALL_COPY=true LEGION_DAEMON_GO_JOB_GCLOUD_TIMEOUT=4 submit stalled-copy null
expect 'a timed-out copy can be retried to a pass' "$status" 0
if [ "$status" != 0 ]; then cat "$scratch/stalled-copy.log" >&2; fi
expect 'the stalled copy was retried' "$(test -e "$FAKE_GCS/copy-retried" && echo retried || echo missing)" retried
expect 'the timeout stopped the first copy worker' "$(test ! -e "$FAKE_GCS/copy-outlived-timeout" && echo stopped || echo alive)" stopped
expect 'the retry did not overlap the first copy worker' "$(test ! -e "$FAKE_GCS/retry-overlapped-copy-worker" && echo stopped || echo alive)" stopped
other_state=stopped
if read -r other_stat 2>/dev/null <"/proc/$other_server/stat" && [[ $other_stat != *') Z '* ]]; then
  other_state=running
fi
expect 'copy cleanup leaves the other invocation running' "$other_state" running
kill -- "$other_server" 2>/dev/null || true
wait "$other_server" 2>/dev/null || true
other_server=''
printf 'Copy stall to wrapper exit: %s ms\n' "$(($(date +%s%3N) - $(<"$FAKE_GCS/copy-started")))"

: >"$FAKE_GCS/kubectl"
FAKE_STALL_GET=true FAKE_STALL_FINAL_GET=true submit completed-job null
expect 'the completed Job yields a pass' "$status" 0
if [ "$status" != 0 ]; then cat "$scratch/completed-job.log" >&2; fi
expect 'the retained Job read started before hitting its deadline' "$(test -e "$FAKE_GCS/first-get-started" && echo started || echo missing)" started
expect 'the process deadline stopped the retained Job read' "$(test ! -e "$FAKE_GCS/first-get-finished" && echo stopped || echo finished)" stopped
expect 'the timed-out Job read was retried' \
  "$(grep -c '^daemon-go-job: try 2 of 5: kubectl .* get job daemon-go-fake -o json$' "$scratch/completed-job.log" || true)" 1
expect 'all Kubernetes calls carry the 30-second request timeout' \
  "$(awk '$0 !~ /(^| )--request-timeout=30s( |$)/ {bad++} END {if (NR) print bad+0; else print "empty"}' "$FAKE_GCS/kubectl")" 0
expect 'the client uses the terminal Job status it already read' "$(test ! -e "$FAKE_GCS/reopened-complete-job" && echo reused || echo reread)" reused
expect 'the client reports which Kubernetes attempt is running' \
  "$(grep -c '^daemon-go-job: try 1 of 5: kubectl .* get job daemon-go-fake -o json$' "$scratch/completed-job.log" || true)" 1
printf 'Complete observation to wrapper exit: %s ms\n' "$(($(date +%s%3N) - $(<"$FAKE_GCS/complete-seen")))"

FAKE_STALL_STDERR=true submit inherited-stderr null
expect 'the wrapper passed with a Bazel server still running' "$status" 0
expect 'the caller reached EOF after the wrapper published its verdict' "$(grep -c '^VERDICT pass$' "$scratch/inherited-stderr.log")" 1
expect 'the Bazel server did not hold open the caller output' "$(test ! -e "$FAKE_GCS/bazel-released-output" && echo closed || echo held)" closed
expect 'the clean-checkout query uses Bazel server mode' "$(<"$FAKE_GCS/bazel-first-arg")" query
printf 'Printed verdict to caller EOF: %s ms\n' "$(($(date +%s%3N) - $(<"$FAKE_GCS/verdict-seen")))"
server_pid=$(<"$FAKE_GCS/bazel-server-pid")
server_state=stopped
if read -r server_stat 2>/dev/null <"/proc/$server_pid/stat" && [[ $server_stat != *') Z '* ]]; then
  server_state=running
fi
expect 'the Bazel server is still alive after caller EOF' "$server_state" running
kill -- "$server_pid" 2>/dev/null || true

FAKE_CANCEL_DURING_CREATE=true submit cancelled-create null
expect 'TERM during creation preserves the launcher exit status' "$status" 143
expect 'the cancelled invocation submitted a Job' "$(test -f "$FAKE_GCS/cancelled-job-created" && echo created || echo missing)" created
expect 'cancelling creation deletes the unfinished Job with matching preconditions' \
  "$(test ! -e "$FAKE_GCS/unfinished-job" && echo deleted || echo running)" deleted

: >"$FAKE_GCS/kubectl"
FAKE_CANCEL_DURING_CREATE=true FAKE_REPLACE_JOB=on-delete submit cancelled-conflict null
expect 'TERM during the conflict case preserves the launcher exit status' "$status" 143
expect 'the fixture replaced the Job and returned a delete conflict' \
  "$(test -f "$FAKE_GCS/delete-conflict" && grep -c '(Conflict)' "$scratch/cancelled-conflict.log" || true)" 1
expect 'the replacement Job survives a delete conflict' \
  "$(jq -r .metadata.uid "$FAKE_GCS/unfinished-job" 2>/dev/null || true)" replacement-uid
expect 'the client stops after the conflict instead of reading the replacement' \
  "$(grep -c ' get job ' "$FAKE_GCS/kubectl" || true)" 1

FAKE_CANCEL_DURING_CREATE=true FAKE_REPLACE_JOB=before-read submit cancelled-replaced null
expect 'cancellation preserves exit status when the name already points to a replacement' "$status" 143
expect 'the replacement Job survives the initial ownership check' \
  "$(jq -r .metadata.uid "$FAKE_GCS/unfinished-job" 2>/dev/null || true)" replacement-uid

FAKE_CANCEL_DURING_CREATE=true FAKE_LOST_CREATE=true submit cancelled-lost-create null
expect 'cancellation preserves exit status after a lost create response' "$status" 143
expect 'cancellation recovers the created Job by its run label and deletes it' \
  "$(test ! -e "$FAKE_GCS/unfinished-job" && echo deleted || echo running)" deleted

FAKE_CANCEL_DURING_RETRY=true submit cancelled-retry null
expect 'TERM in the polling retry pause preserves exit 143' "$status" 143
expect 'the fixture delivered TERM during the retry pause' \
  "$(test -e "$FAKE_GCS/term-in-retry-window" && echo signaled || echo missing)" signaled
expect 'exit-time salvage retries its transient copy failure after TERM' \
  "$(grep -c '^storage cp .*[/]step-1.log .*/cancelled-retry/step-1.log$' "$FAKE_GCS/calls" || true)" 2
expect 'the second exit-time attempt saves the step log' \
  "$(test -f "$scratch/cancelled-retry/step-1.log" && echo saved || echo missing)" saved

cat >"$scratch/bin/envoy" <<'BASH'
#!/usr/bin/env bash
jq '.worker = {cluster: "worker-b", bucket: "example-east"}' "$LEGION_BUILD_JOB_SETTINGS" >"$LEGION_BUILD_JOB_SETTINGS.next" &&
  mv -- "$LEGION_BUILD_JOB_SETTINGS.next" "$LEGION_BUILD_JOB_SETTINGS" || exit 1
printf '[]\n'
BASH
chmod +x "$scratch/bin/envoy"
render updated-settings '{"cluster": "worker-a", "bucket": "example-central"}' ''
expect 'the settings replacement happened before admission' "$(jq -r '.worker.cluster' "$scratch/updated-settings.json")" worker-b
facts=$(job_facts "$scratch/updated-settings/job.yaml")
expect 'a run keeps the cluster it read at startup' "$(jq -r .cluster <<<"$facts")" worker-a
expect 'a run keeps the bucket it read at startup' "$(jq -r '.input | startswith("gs://example-central/in/builds/p/")' <<<"$facts")" true

template=$(<"$repo/scripts/e2e/daemon-go-job.yaml")
printf '%s\n' "${template/$'        # Worker cluster\n'/}" >"$repo/scripts/e2e/daemon-go-job.yaml"
render markerless '{"cluster": "worker-a", "bucket": "example-central"}'
expect 'a pinned worker requires the template annotation slot' "$status" 3
expect 'a missing annotation slot does not publish an unpinned manifest' \
  "$(test ! -f "$scratch/markerless/job.yaml" && echo absent || echo present)" absent

cp "$FAKE_GCS/pod-config.json" "$scratch/config.json"

stage() {
  local bucket=$1 dir=$2
  mkdir -p "$dir"
  : >"$FAKE_GCS/calls"
  stage_status=0
  # shellcheck disable=SC2016 # The child shells expand their own arguments.
  BUILD_IO_BUCKET=$bucket bash -c '. "$1" && daemon_go_prepush_strace "$2" "$3" && bash -c "printf %s \"\$LEGION_PREPUSH_STRACE\"" >"$4"' \
    _ "$lib/daemon-go-job-run.sh" "$scratch/config.json" "$dir/prepush-strace" "$dir/exported" >"$dir/stdout" 2>"$dir/stderr" ||
    { stage_status=$?; cat "$dir/stderr" >&2; }
}

stage example-central "$scratch/central-first"
expect 'another region: the runner stages the recorder' "$stage_status" 0
expect 'another region: a child process sees the staged recorder' "$(cat "$scratch/central-first/exported")" "$scratch/central-first/prepush-strace"
expect 'another region: the recorder holds the store bytes' "$(cat "$scratch/central-first/prepush-strace")" 'strace build'
expect 'another region: the recorder is executable' "$(stat -c %a "$scratch/central-first/prepush-strace")" 555
expect 'another region: the pod copies it into its own bucket' \
  "$(cat "$FAKE_GCS/example-central/out/builds/prepush-strace/$inputs/strace.sha256-$sha" 2>/dev/null)" 'strace build'

stage example-central "$scratch/central-again"
expect 'another region, again: the runner stages the recorder' "$stage_status" 0
expect 'another region, again: the recorder holds the store bytes' "$(cat "$scratch/central-again/prepush-strace")" 'strace build'
expect "another region, again: the pod reads its own bucket's copy" \
  "$(grep -c "^storage cp gs://example-central/out/builds/prepush-strace/$inputs/strace.sha256-$sha " "$FAKE_GCS/calls" || true)" 1
expect 'another region, again: the pod reads nothing of the settings bucket' "$(grep -c 'gs://example-west/' "$FAKE_GCS/calls" || true)" 0

exit "$failed"
