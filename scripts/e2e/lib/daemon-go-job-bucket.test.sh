#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
e2e=$(cd -- "$lib/.." && pwd -P)
scratch=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/daemon-go-job-bucket.XXXXXXXX")
scratch=$(cd -- "$scratch" && pwd -P)
trap 'rm -rf -- "$scratch"' EXIT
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
case " $* " in
  *' --dry-run=server '*) printf kueue.x-k8s.io/multikueue ;;
  *' create '*)
    mapfile -t env < <(python3 -c 'import sys, yaml
job = yaml.safe_load(open(sys.argv[1]))
prepare = next(c for c in job["spec"]["template"]["spec"]["initContainers"] if c["name"] == "prepare")
env = {e["name"]: e.get("value") for e in prepare["env"]}
print(env["INPUT"]); print(env["OUTPUT"]); print(env["CONFIG_GENERATION"]); print(env["CONFIG_SHA256"])' "$file")
    config=$FAKE_GCS/${env[0]#gs://}/config.json
    [[ $(cat "$config.generation") = "${env[2]}" && $(sha256sum <"$config" | cut -d ' ' -f1) = "${env[3]}" ]]
    cp "$config" "$FAKE_GCS/pod-config.json"
    output=$FAKE_GCS/${env[1]#gs://}
    mkdir -p "$output" "$FAKE_GCS/pod/artifacts"
    jq --arg tamper "${FIXTURE_TAMPER:-none}" '
      .package_paths = [.steps[0].packages | map({key:., value:{path:., reported:.}}) | from_entries] |
      .planned_steps = [
        {request:0, dir:"mod", packages:(if $tamper == "drop-package" then [".","./peer"] else ["."] end), tests:["TestA"]},
        {request:0, dir:"mod", packages:["."], tests:["TestStats"], database:"pg_stat"}
      ] |
      (if $tamper == "wrong-binding" then
        .package_paths[0]["."] = {path:"./wrong", reported:"./wrong"} |
        .planned_steps[].packages = ["./wrong"]
      else . end) |
      .steps = .planned_steps |
      (if $tamper == "drop-route" then .steps |= .[:1]
        elif $tamper == "drop-package" then .steps[0].packages = ["."]
        elif $tamper == "wrong-package" then .steps[0].packages = ["./wrong"]
        else . end) |
      .step_exit_codes = [.steps[] | 0]' "$config" >"$output/run.json"
    jq -r --arg tamper "${FIXTURE_TAMPER:-none}" '
      .steps | to_entries[] |
      [(.key + 1), .value.tests[0], "PASS",
        (if $tamper == "wrong-verdict" then "./wrong" else (.value.packages | join(",")) end)] | @tsv' \
      "$output/run.json" >"$output/verdict.tsv"
    : >"$output/step-1.log"
    : >"$output/step-1.stderr.log"
    : >"$output/step-2.log"
    : >"$output/step-2.stderr.log"
    tar -C "$FAKE_GCS/pod" -cf "$output/artifacts.tar" artifacts
    for object in verdict.tsv run.json step-{1,2}{,.stderr}.log artifacts.tar; do echo 1 >"$output/$object.generation"; done
    printf daemon-go-fake ;;
  *' get job '*) printf '{"spec": {"suspend": false}, "status": {"startTime": "2026-01-01T00:00:00Z", "failed": 0, "conditions": [{"type": "Complete", "status": "True"}]}}' ;;
  *' delete job '*) ;;
  *) exit 1 ;;
esac
BASH
cat >"$scratch/bin/bazel" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$PWD $*" >>"$FAKE_GCS/bazel-started"
echo 'unexpected submit-side Bazel invocation' >&2
exit 97
BASH
ln -s bazel "$scratch/bin/bazelisk"
chmod +x "$scratch/bin/gcloud" "$scratch/bin/kubectl" "$scratch/bin/bazel"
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
printf 'module example.test/mod\n' >"$repo/mod/go.mod"
printf 'package mod\n' >"$repo/mod/probe.go"
unset "${!GIT_@}"
git_env=(env GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.invalid GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.invalid)
"${git_env[@]}" git -C "$repo" init -q
"${git_env[@]}" git -C "$repo" add -A
"${git_env[@]}" git -C "$repo" commit -q -m base
"${git_env[@]}" git -C "$repo" update-ref refs/remotes/origin/main HEAD
printf '\nconst patched = true\n' >>"$repo/mod/probe.go"
"${git_env[@]}" git -C "$repo" diff -- mod/probe.go >"$scratch/probe.patch"
[ -s "$scratch/probe.patch" ]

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
  "${git_env[@]}" LEGION_BUILD_JOB_SETTINGS="$scratch/$name.json" TMPDIR="$scratch/tmp" \
    bash "$repo/scripts/e2e/daemon-go-job.sh" "$@" --no-nats --ref HEAD --step "${FIXTURE_STEP:-mod:.:TestA,TestStats}" \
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

submit no-local-bazel null t --dry-run --patch "$scratch/probe.patch"
expect 'patched dry-run renders without invoking Bazel on the submit host' "$status" 0
if [ -f "$FAKE_GCS/bazel-started" ] || [ "$status" != 0 ]; then
  cat "$scratch/no-local-bazel.log" >&2
  exit 1
fi
expect 'patched dry-run records the exact patch bytes' \
  "$(jq -r .patch_sha256 "$scratch/no-local-bazel/config.json")" \
  "$(sha256sum <"$scratch/probe.patch" | cut -d ' ' -f1)"

python3 - "$scratch/no-local-bazel/job.yaml" "$scratch" <<'PY'
import os
import subprocess
import sys
from pathlib import Path

import yaml

manifest, directory = map(Path, sys.argv[1:])
pod = yaml.safe_load(manifest.read_text())["spec"]["template"]["spec"]
database = directory / "pgdata"
database.mkdir()
(database / "PG_VERSION").write_text("18\n")
for name, args_file, settings in [
    ("postgres", "postgres.args", ["-c", "fsync=off"]),
    ("postgres-pg-stat", "pg-stat.args", ["-c", "port=5433", "-c", "shared_preload_libraries=pg_stat_statements"]),
]:
    (directory / args_file).write_bytes(("\0".join(settings) + "\0").encode())
    container = next(c for c in pod["initContainers"] if c["name"] == name)
    shell, flag, script = container["command"]
    script = script.replace('exec "$bin/postgres"', r"exec printf '%s\n'")
    arguments = [arg.replace("/scratch/", f"{directory}/", 1) for arg in container["args"]]
    output = subprocess.check_output([shell, flag, script, *arguments],
                                     env=dict(os.environ, PGDATA=str(database)), text=True)
    assert output.splitlines() == ["-D", str(database), "-c", "listen_addresses=*", "-c", "unix_socket_directories=", *settings]
    print(f"PASS {name} receives its generated settings as separate arguments")
PY

render worker '{"cluster": "worker-a", "bucket": "example-central", "account": "stager@example.test"}'
expect 'a worker: the client renders the Job' "$status" 0
facts=$(job_facts "$scratch/worker/job.yaml")
expect 'a worker: INPUT is in its bucket' "$(jq -r '.input | startswith("gs://example-central/in/builds/p/daemon-go-")' <<<"$facts")" true
expect 'a worker: OUTPUT is in its bucket' "$(jq -r '.output | startswith("gs://example-central/out/builds/p/daemon-go-")' <<<"$facts")" true
expect 'a worker: the pod template names its cluster' "$(jq -r .cluster <<<"$facts")" worker-a
expect 'a worker: no other part of the Job names a cluster' "$(jq -c .elsewhere <<<"$facts")" '[]'
expect 'a worker: dry-run keeps both requested names for the Job to route' \
  "$(jq -c .steps "$scratch/worker/config.json")" \
  '[{"dir":"mod","packages":["."],"tests":["TestA","TestStats"]}]'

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
submit run-unimpersonated '{"cluster": "worker-a", "bucket": "example-central"}'
expect 'a worker run without an account: the client reports a pass' "$status" 0
expect 'a worker run without an account: no call impersonates' \
  "$(grep -c -- '--impersonate-service-account' "$FAKE_GCS/calls" || true)" 0

FIXTURE_TAMPER=drop-route submit missing-route null
expect 'a worker result missing a requested route cannot pass' "$status" 3
expect 'a worker result missing a requested route names the inventory error' \
  "$(grep -c 'Job changed a requested step or returned an invalid test inventory' "$scratch/missing-route.log")" 1
FIXTURE_TAMPER=wrong-package submit wrong-package null
expect 'passing test names from a substituted package cannot pass' "$status" 3
FIXTURE_TAMPER=drop-package FIXTURE_STEP='mod:.,./peer:TestA,TestStats' submit dropped-package null
expect 'passing test names from only one of their two routed packages cannot pass' "$status" 3
FIXTURE_TAMPER=wrong-binding submit wrong-binding null
expect 'a worker cannot resolve a requested local package to an unrelated path' "$status" 3
FIXTURE_TAMPER=wrong-verdict submit wrong-verdict null
expect 'a verdict from a package absent from the evaluated route cannot pass' "$status" 3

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
