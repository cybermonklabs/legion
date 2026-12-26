#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$lib/daemon-go-job-fakes.sh"
daemon_go_fakes daemon-go-job-bucket
daemon_go_repo
daemon_go_commit
daemon_go_pod '{"step_exit_codes": [0, 0]}' $'1\tTestA\tPASS\t.' $'2\tTestStats\tPASS\t.'
printf 'worker artifact\n' >"$FAKE_POD/artifacts/result.txt"

submit() {
  local name=$1 worker=$2 title=${3-t}
  local -a tmpdir_env=(env "TMPDIR=$scratch/tmp")
  case ${FIXTURE_TMPDIR:-valid} in
    unset) tmpdir_env=(env -u TMPDIR) ;;
    empty) tmpdir_env=(env TMPDIR=) ;;
  esac
  shift 3 || shift $#
  daemon_go_settings "$scratch/$name.json" "$worker" "${settings_extra:-null}"
  status=0
  "${git_env[@]}" LEGION_BUILD_JOB_SETTINGS="$scratch/$name.json" "${tmpdir_env[@]}" \
    bash "$repo/scripts/e2e/daemon-go-job.sh" "$@" --no-nats --ref HEAD --step 'mod:.:TestA,TestStats' \
    --session s --session-title "$title" --out "$scratch/$name" >"$scratch/$name.log" 2>&1 || status=$?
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

query_trace() {
  local calls trace output_base
  calls=$(wc -l <"$FAKE_GCS/bazel")
  [ "$calls" = 1 ] || { printf '%s Bazel calls' "$calls"; return; }
  IFS= read -r trace <"$FAKE_GCS/bazel"
  [[ $trace == "--batch --output_base=$scratch/tmp/daemon-go-job."*/bazel" query --query_file="* ]] ||
    { printf 'Bazel arguments: %s' "$trace"; return; }
  output_base=${trace#--batch --output_base=}
  output_base=${output_base%%" query --query_file="*}
  [ ! -e "$output_base" ] || { printf 'kept %s' "$output_base"; return; }
  [ ! -e "${output_base%/bazel}" ] || { printf 'kept %s' "${output_base%/bazel}"; return; }
  printf 'batch, output base removed'
}

for tmpdir_state in unset empty; do
  tmpdir_case=tmpdir-$tmpdir_state
  case_home=$scratch/$tmpdir_case-home
  case_gcs=$scratch/$tmpdir_case-gcs
  case_calls=$scratch/$tmpdir_case-calls
  mkdir "$case_home" "$case_calls"
  cp -a "$FAKE_GCS" "$case_gcs"
  : >"$case_gcs/calls"
  : >"$case_gcs/kubectl"
  HOME="$case_home" FAKE_GCS="$case_gcs" FAKE_CALLS="$case_calls" FIXTURE_TMPDIR=$tmpdir_state submit "$tmpdir_case" null
  expect "TMPDIR $tmpdir_state: the client refuses" "$status" 2
  expect "TMPDIR $tmpdir_state: the client prints one line" "$(awk 'END { print NR }' "$scratch/$tmpdir_case.log")" 1
  expect "TMPDIR $tmpdir_state: the refusal names TMPDIR" "$(grep -cw TMPDIR "$scratch/$tmpdir_case.log" || true)" 1
  expect "TMPDIR $tmpdir_state: HOME stays empty" "$(find "$case_home" -mindepth 1 -maxdepth 1 -print -quit)" ''
  expect "TMPDIR $tmpdir_state: no gcloud calls" "$(wc -l <"$case_gcs/calls")" 0
  expect "TMPDIR $tmpdir_state: no kubectl calls" "$(wc -l <"$case_gcs/kubectl")" 0
  expect "TMPDIR $tmpdir_state: no Go or Bazel calls" "$(find "$case_calls" -mindepth 1 -maxdepth 1 -print -quit)" ''
  expect "TMPDIR $tmpdir_state: the output directory stays absent" \
    "$(test ! -e "$scratch/$tmpdir_case" && test ! -L "$scratch/$tmpdir_case" && echo absent || echo present)" absent
done

: >"$FAKE_GCS/bazel"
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
expect 'a clean checkout at --ref: the Bazel query runs in batch mode, in an output base that the client removes' \
  "$(query_trace)" 'batch, output base removed'

: >"$FAKE_GCS/bazel"
FIXTURE_SERVICE_LABEL=//mod:missing_service render missing-service null
expect 'a timed test whose service rule is missing: the client refuses' "$status" 2
expect 'a timed test whose service rule is missing: the refusal names the missing label' \
  "$(grep -c '//mod:stats: missing its evaluated service rule: .*//mod:missing_service' "$scratch/missing-service.log")" 1
expect 'a timed test whose service rule is missing: no manifest renders' \
  "$(test ! -f "$scratch/missing-service/job.yaml" && echo absent || echo present)" absent
expect 'a timed test whose service rule is missing: the client removes the Bazel query'"'"'s output base' \
  "$(query_trace)" 'batch, output base removed'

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
: >"$FAKE_GCS/artifact-download"
: >"$FAKE_GCS/archive-at-run-upload"
submit run-worker '{"cluster": "worker-a", "bucket": "example-central", "account": "stager@example.test"}'
expect 'a worker run: the client reports a pass' "$status" 0
expect 'a worker run: the extracted artifact keeps its bytes' \
  "$(cmp -s "$FAKE_POD/artifacts/result.txt" "$scratch/run-worker/artifacts/result.txt" && echo matching || echo different)" matching
archive_at_run_upload=$(<"$FAKE_GCS/archive-at-run-upload")
expect 'a worker run: the downloaded archive is absent at run.json upload' "${archive_at_run_upload:-unobserved}" absent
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
submit run-unimpersonated '{"cluster": "worker-a", "bucket": "example-central"}'
expect 'a worker run without an account: the client reports a pass' "$status" 0
expect 'a worker run without an account: no call impersonates' \
  "$(grep -c -- '--impersonate-service-account' "$FAKE_GCS/calls" || true)" 0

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
