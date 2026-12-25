# shellcheck shell=bash

# expect LABEL GOT WANT prints PASS LABEL when GOT is WANT, and otherwise FAIL with both and sets failed=1.
expect() {
  local label=$1 got=$2 want=$3
  if [[ $got = "$want" ]]; then
    printf 'PASS %s\n' "$label"
  else
    printf 'FAIL %s: got %q, want %q\n' "$label" "$got" "$want" >&2
    failed=1
  fi
}

# daemon_go_fakes NAME sets lib and e2e to this directory and its parent, makes the test's scratch
# directory and puts fakes of gcloud, kubectl, go and Bazel first on PATH. gcloud keeps its bucket
# under FAKE_GCS; kubectl's create copies the files of FAKE_POD (daemon_go_pod) into the Job's
# output there; go and Bazel log to FAKE_CALLS.
daemon_go_fakes() {
  lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
  e2e=$(cd -- "$lib/.." && pwd -P)
  scratch=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/$1.XXXXXXXX")
  scratch=$(cd -- "$scratch" && pwd -P)
  trap 'rm -rf -- "$scratch"' EXIT
  mkdir "$scratch/bin" "$scratch/tmp" "$scratch/gcs" "$scratch/calls"
  # shellcheck disable=SC2034 # expect sets it, and the test exits with it.
  failed=0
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
      cp -R "$src" "$dst"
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
env = {e["name"]: e.get("value") for e in job["spec"]["template"]["spec"]["containers"][0]["env"]}
print(env["INPUT"]); print(env["OUTPUT"]); print(env["CONFIG_GENERATION"])' "$file")
    config=$FAKE_GCS/${env[0]#gs://}/config.json
    [ "$(cat "$config.generation")" = "${env[2]}" ] && cp "$config" "$FAKE_GCS/pod-config.json"
    output=$FAKE_GCS/${env[1]#gs://}
    mkdir -p "$output"
    tar -C "$FAKE_POD" -cf "$output/artifacts.tar" artifacts
    find "$FAKE_POD" -maxdepth 1 -type f -exec cp -t "$output" {} +
    for object in "$output"/*; do echo 1 >"$object.generation"; done
    printf daemon-go-fake ;;
  *' get job '*) printf '{"spec": {"suspend": false}, "status": {"startTime": "2026-01-01T00:00:00Z", "failed": 0, "conditions": [{"type": "Complete", "status": "True"}]}}' ;;
  *' delete job '*) ;;
  *) exit 1 ;;
esac
BASH
  cat >"$scratch/bin/go" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s GOTOOLCHAIN=%s\n' "$*" "${GOTOOLCHAIN-}" >>"$FAKE_CALLS/go"
case "$1 ${3:-}" in
  '-C list')
    [[ $# == 6 && $4 == -find && $5 == -json=Dir,ImportPath && $6 == . ]]
    jq -cn --arg dir "$(realpath "$2")" '{Dir:$dir, ImportPath:"example.test/mod"}' ;;
  '-C mod')
    [[ $# == 5 && $4 == edit && $5 == -json ]]
    jq -cn '{Module: {Path: "example.test/mod"}}' ;;
  '-C build')
    source=$2/cmd/dispatch/main.go
    [ -f "$source" ] || { echo "no ./cmd/dispatch in $2" >&2; exit 1; }
    while [ "$#" -gt 0 ]; do
      [ "$1" != -o ] || out=$2
      shift
    done
    cp "$source" "$out" ;;
  '-C test')
    env -0 >"$FAKE_CALLS/go-test.env"
    run=''
    for arg in "$@"; do
      [[ $arg != '^('*')$' ]] || run=${arg:2:-2}
    done
    IFS='|' read -r -a names <<<"$run"
    for name in "${names[@]}"; do
      jq -cn --arg test "$name" '{Action: "pass", Package: "example.test/mod", Test: $test}'
    done ;;
  *) exit 2 ;;
esac
BASH
  cat >"$scratch/bin/bazel" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
for arg in "$@"; do
  if [[ $arg == --query_file=* ]]; then query=${arg#*=}; fi
done
printf '%s\n' "$(<"$query")" >"$FAKE_CALLS/bazel-query"
printf '%s\n' "$PWD $*" >"$FAKE_CALLS/bazel"
if [[ $(<"$query") == *'//mod:*'* ]]; then
  jq -cn --arg service "${FIXTURE_SERVICE_LABEL:-//mod:stats_service}" '{
    type:"RULE", rule:{name:"//mod:stats", ruleClass:"timed_service_test", attribute:[
      {name:"args",type:"STRING_LIST",stringListValue:["300","$(rootpath :stats_service)","-test.run","^(TestStats)$$"]},
      {name:"service",type:"LABEL",stringValue:$service}
    ]}
  }'
  echo '{"type":"RULE","rule":{"name":"//mod:stats_service","ruleClass":"service_test_binary","attribute":[{"name":"args","type":"STRING_LIST","stringListValue":["-test.run","^(TestStats)$$"]},{"name":"env","type":"STRING_DICT","stringDictValue":[{"key":"DISPATCH_TEST_DATABASE_URL_FROM","value":"DISPATCH_PG_STAT_DATABASE_URL"}]},{"name":"services","type":"LABEL_LIST","stringListValue":["//bazel/postgres:server_pg_stat"]}]}}'
fi
echo '{"type":"RULE","rule":{"name":"//bazel/postgres:server_pg_stat","attribute":[{"name":"args","type":"STRING_LIST","stringListValue":["-c","shared_preload_libraries=pg_stat_statements"]}]}}'
BASH
  chmod +x "$scratch/bin/gcloud" "$scratch/bin/kubectl" "$scratch/bin/go" "$scratch/bin/bazel"
  export FAKE_GCS="$scratch/gcs" FAKE_POD="$scratch/pod" FAKE_CALLS="$scratch/calls"
  export PATH="$scratch/bin:$PATH"
  echo 0 >"$FAKE_GCS/counter"
  unset "${!GIT_@}"
  git_env=(env GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.invalid GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.invalid)
}

# daemon_go_repo writes the checkout the client runs from, $scratch/repo, uncommitted (see
# daemon_go_commit). It puts in the fake bucket the prepush strace recorder of install-strace
# inputs $inputs, at $store with SHA-256 $sha, and the jj that the checkout's CI pin names.
daemon_go_repo() {
  local tool jj_bytes jj_digest jj_file store_file
  inputs=$(printf inputs | sha256sum | cut -d ' ' -f1)
  jj_bytes=$scratch/jj
  printf 'jj build\n' >"$jj_bytes"
  jj_digest=$(sha256sum <"$jj_bytes" | cut -d ' ' -f1)
  repo=$scratch/repo
  mkdir -p "$repo/scripts/e2e/lib" "$repo/scripts/e2e/docs" "$repo/.github/scripts" "$repo/bazel/tools/prepush-strace" \
    "$repo/bazel/go" "$repo/bazel/postgres" "$repo/packages/envoy/scripts" "$repo/mod"
  cp "$e2e/daemon-go-job.sh" "$e2e/daemon-go-job.yaml" "$repo/scripts/e2e/"
  cp "$lib/daemon-go-job-bazel.py" "$repo/scripts/e2e/lib/"
  for tool in daemon-go-events.jq daemon-go-job-checkout.sh daemon-go-job-run.sh daemon-go-job-shared.sh daemon-go-job-auth.go \
    daemon-go-nats-image.py report-port.sh pinned-toolchain.sh daemon-go-job-fixtures.py daemon_go_job_test_selection.py daemon-go-job-envoy.py; do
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
}

# daemon_go_commit commits the checkout and makes that commit its origin/main.
daemon_go_commit() {
  "${git_env[@]}" git -C "$repo" init -q
  "${git_env[@]}" git -C "$repo" add -A
  "${git_env[@]}" git -C "$repo" commit -q -m base
  "${git_env[@]}" git -C "$repo" update-ref refs/remotes/origin/main HEAD
}

# daemon_go_settings FILE [WORKER] [EXTRA] writes a settings file whose bucket is example-west,
# with the worker object WORKER (JSON, or null for none) and the fields of EXTRA (JSON) over it.
daemon_go_settings() {
  jq -n --arg kube "$scratch/kubeconfig" --argjson worker "${2:-null}" --argjson extra "${3:-null}" \
    '{bucket: "example-west", labelDomain: "example.test", managerKubeconfig: $kube, nodeSelector: {pool: "build"}, owner: "o", project: "p"}
      + (if $worker == null then {} else {worker: $worker} end) + ($extra // {})' >"$1"
}

# daemon_go_pod RUN ROW... makes what the next Job's pod leaves: RUN as run.json, each ROW a line of
# verdict.tsv, an empty log and error log for each step of RUN's step_exit_codes, and the files a
# test puts under $FAKE_POD/artifacts afterwards.
daemon_go_pod() {
  local run=$1 n steps
  shift
  rm -rf "$FAKE_POD"
  mkdir -p "$FAKE_POD/artifacts"
  printf '%s\n' "$run" >"$FAKE_POD/run.json"
  printf '%s\n' "$@" >"$FAKE_POD/verdict.tsv"
  steps=$(jq '.step_exit_codes | length' <<<"$run")
  for ((n = 1; n <= steps; n++)); do
    : >"$FAKE_POD/step-$n.log"
    : >"$FAKE_POD/step-$n.stderr.log"
  done
}

# daemon_go_psql puts first on PATH a psql that logs each call to FAKE_CALLS/psql and answers the
# runner's checks of its PostgreSQL servers.
daemon_go_psql() {
  cat >"$scratch/bin/psql" <<'BASH'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$FAKE_CALLS/psql"
previous=''
for arg in "$@"; do
  if [ "$previous" = -c ]; then
    case $arg in
      'show fsync') echo off ;;
      'select rolsuper'*) echo 't|en_US.utf8|en_US.utf8|c' ;;
    esac
  fi
  previous=$arg
done
BASH
  chmod +x "$scratch/bin/psql"
}

# daemon_go_script_repo writes the checkout of daemon_go_repo, uncommitted, with scripts of its own:
# guard.sh and proof.sh, whose docs name their tools, scripts whose docs the client refuses (bare,
# fenced, twice, trailing and paths), and nodoc.sh, which has no doc.
# shellcheck disable=SC2016 # The backticks in single quotes are Markdown's code marks.
daemon_go_script_repo() {
  local script
  daemon_go_repo
  printf '#!/usr/bin/env bash\n' >"$repo/mod/run.sh"
  for script in guard proof bare fenced twice trailing paths nodoc; do
    printf '#!/usr/bin/env bash\n' >"$repo/scripts/e2e/$script.sh"
  done
  cat >"$repo/scripts/e2e/docs/guard.md" <<'MD'
# guard.sh

```sh
Tools: `not-a-tool`
```

It needs `jq`, which no Tools: line names.
Tools: `go`, `bun`, `curl`, `pg_dump`, `go`.
MD
  printf '# proof.sh\n\nTools: `git`, `tar`\n' >"$repo/scripts/e2e/docs/proof.md"
  printf '# bare.sh\n\nRuns on any Linux host with `go` and `bun`.\n' >"$repo/scripts/e2e/docs/bare.md"
  printf '# fenced.sh\n\n```\nTools: `go`\n```\n' >"$repo/scripts/e2e/docs/fenced.md"
  printf '# twice.sh\n\nTools: `go`\nTools: `bun`\n' >"$repo/scripts/e2e/docs/twice.md"
  printf '# trailing.sh\n\nTools: `go`\nTools: \n' >"$repo/scripts/e2e/docs/trailing.md"
  printf '# paths.sh\n\nTools: `go`, `lib/loopback-dsn.py`\n' >"$repo/scripts/e2e/docs/paths.md"
}

# client ARG... runs the checkout's client on its HEAD with the settings at $scratch/settings.json
# (daemon_go_settings). submit NAME ARG... runs it with --dry-run, --out $scratch/NAME and TMPDIR
# $scratch/tmp; its output is in $scratch/NAME.log and its exit status in status.
client() {
  "${git_env[@]}" LEGION_BUILD_JOB_SETTINGS="$scratch/settings.json" bash "$repo/scripts/e2e/daemon-go-job.sh" \
    --no-nats --ref HEAD --session s --session-title t "$@"
}
submit() {
  local name=$1
  shift
  status=0
  TMPDIR="$scratch/tmp" client --dry-run --out "$scratch/$name" "$@" >"$scratch/$name.log" 2>&1 || status=$?
}

# refused LABEL CAUSE ARG... expects the client to refuse ARG with exit 2 and write no Job
# configuration, and the refusal to name CAUSE, a value the test supplied, unless CAUSE is empty.
refused() {
  local label=$1 cause=$2
  shift 2
  submit refused "$@"
  expect "$label: the client refuses" "$status" 2
  if [ -n "$cause" ]; then
    expect "$label: the refusal names $cause" "$(grep -qF -- "$cause" "$scratch/refused.log" && echo named || echo 'not named')" named
  fi
  expect "$label: no Job configuration is written" "$([ -e "$scratch/refused/config.json" ] && echo written || echo none)" none
  rm -rf "$scratch/refused" "$scratch/refused.log"
}

# accepted LABEL ARG... expects the client to render ARG.
accepted() {
  local label=$1
  shift
  submit accepted "$@"
  expect "$label: the client renders the Job" "$status" 0
  rm -rf "$scratch/accepted" "$scratch/accepted.log"
}

# daemon_go_origin makes $origin, a repository whose packages/envoy/cmd/dispatch/main.go names the
# commit it is in: $first, then a tip after it.
daemon_go_origin() {
  origin=$scratch/origin
  mkdir -p "$origin/packages/envoy/cmd/dispatch"
  "${git_env[@]}" git -C "$origin" init -q
  printf 'package main // the first commit\n' >"$origin/packages/envoy/cmd/dispatch/main.go"
  "${git_env[@]}" git -C "$origin" add -A
  "${git_env[@]}" git -C "$origin" commit -q -m first
  # shellcheck disable=SC2034 # The caller reads first.
  first=$("${git_env[@]}" git -C "$origin" rev-parse HEAD)
  printf 'package main // the tip\n' >"$origin/packages/envoy/cmd/dispatch/main.go"
  "${git_env[@]}" git -C "$origin" commit -q -am tip
}

# daemon_go_runner_fixture makes $tools, the runner as the Job extracts it, whose fixture preparer
# routes TestCI of step 2 to CI alone; fakes of curl, cc and daemon-go-job-auth; the Go and Bun
# releases curl serves, with $go_sha the Go archive's SHA-256; and $runner_tree, a tested tree
# whose origin is $origin (daemon_go_origin), which pins those releases and holds
# scripts/e2e/probe.sh. The fixture preparer, Bun and probe.sh write their environments to
# FAKE_CALLS; probe.sh also adds its directory to FAKE_CALLS/probe-ran.
daemon_go_runner_fixture() {
  tools=$scratch/tools
  mkdir -p "$tools/scripts/e2e/lib" "$scratch/downloads/go/bin"
  cp "$lib/daemon-go-job-run.sh" "$lib/report-port.sh" "$lib/daemon-go-events.jq" "$lib/pinned-toolchain.sh" "$tools/"
  cat >"$tools/scripts/e2e/lib/daemon-go-job-fixtures.py" <<'PY'
import json, os, pathlib, sys

if sys.argv[1] == "--select":
    sys.stdin.read()
    print(json.dumps({
        "groups": [{"packages": ["."], "tests": ["TestRun"]}],
        "ci_only": {"TestCI": [{"package": ".", "targets": [{"requires": {"tags": ["requires-docker"], "services": []}}]}]},
    }))
else:
    pathlib.Path(os.environ["FAKE_CALLS"], "fixtures.env").write_text(json.dumps(dict(os.environ)))
    pathlib.Path(sys.argv[1], "notice").write_text("")
    if any(step.get("dir") == "mod" for step in json.loads(pathlib.Path(sys.argv[2]).read_text())["steps"]):
        pathlib.Path(sys.argv[1], "2.routes").write_text("{}")
PY
  cat >"$scratch/bin/curl" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
out='' url=''
while [ "$#" -gt 0 ]; do
  case $1 in
    -o) out=$2; shift 2 ;;
    -*) shift ;;
    *) url=$1; shift ;;
  esac
done
case $url in
  https://go.dev/dl/*) cp "$FAKE_DOWNLOADS/go.tgz" "$out" ;;
  https://github.com/oven-sh/bun/releases/download/*) cp "$FAKE_DOWNLOADS/bun.zip" "$out" ;;
  *) exit 22 ;;
esac
BASH
  printf '#!/usr/bin/env bash\n' >"$scratch/bin/cc"
  printf '#!/usr/bin/env bash\n' >"$scratch/bin/daemon-go-job-auth"
  chmod +x "$scratch/bin/curl" "$scratch/bin/cc" "$scratch/bin/daemon-go-job-auth"
  export FAKE_DOWNLOADS="$scratch/downloads"
  cp "$scratch/bin/go" "$scratch/downloads/go/bin/go"
  tar -C "$scratch/downloads" -czf "$scratch/downloads/go.tgz" go
  go_sha=$(sha256sum <"$scratch/downloads/go.tgz" | cut -d ' ' -f1)
  python3 - "$scratch/downloads/bun.zip" <<'PY'
import sys, zipfile
with zipfile.ZipFile(sys.argv[1], "w") as archive:
    entry = zipfile.ZipInfo("bun-linux-x64/bun")
    entry.external_attr = 0o755 << 16
    archive.writestr(entry, '#!/usr/bin/env bash\nprintf "%s\\n" "$*" >>"$FAKE_CALLS/bun"\nenv -0 >"$FAKE_CALLS/bun.env"\n')
PY
  runner_tree=$scratch/runner-tree
  mkdir -p "$runner_tree/packages/daemon/docker" "$runner_tree/.github/scripts" "$runner_tree/scripts/e2e" "$runner_tree/mod"
  printf 'ARG GO_VERSION=1.27.3\nARG GO_SHA256=%s\n' "$go_sha" >"$runner_tree/packages/daemon/docker/worker.Dockerfile"
  printf '1.4.4\n' >"$runner_tree/.bun-version"
  cat >"$runner_tree/.github/scripts/ci-tools.sh" <<'BASH'
ci_tools_field() { echo 1.4.4; }
ci_tools_digest() { printf '%064d\n' 0; }
ci_tools_source_name() { echo github-release; }
ci_tools_verify() { [ -f "$2" ]; }
BASH
  cat >"$runner_tree/scripts/e2e/probe.sh" <<'BASH'
#!/usr/bin/env bash
env -0 >"$FAKE_CALLS/script.env"
printf '%s\n' "$PWD" >>"$FAKE_CALLS/probe-ran"
echo "DATABASE_URL=$DATABASE_URL"
if [ -n "${DISPATCH_BIN-}" ]; then echo "the server: $(<"$DISPATCH_BIN")"; else echo 'no DISPATCH_BIN'; fi
BASH
  "${git_env[@]}" git -C "$runner_tree" init -q
  "${git_env[@]}" git -C "$runner_tree" remote add origin "file://$origin"
}

# runner NAME CONFIG [TREE] runs the runner of $tools on the configuration CONFIG from TREE
# ($runner_tree by default), with the output $scratch/NAME-out, the destination $scratch/NAME-dest
# and the scratch $scratch/NAME-scratch. Its exit status is in runner_status, its output in
# $scratch/NAME.log, and the environment it started with in $scratch/NAME-start.env.
# shellcheck disable=SC2034 # The caller reads runner_status.
runner() {
  local name=$1 config=$2 tree=${3:-$runner_tree}
  mkdir -p "$scratch/$name-out" "$scratch/$name-dest"
  runner_status=0
  (
    cd "$tree"
    env -0 >"$scratch/$name-start.env"
    bash "$tools/daemon-go-job-run.sh" "$config" "$scratch/$name-out" "$scratch/$name-dest" "$scratch/$name-scratch"
  ) >"$scratch/$name.log" 2>&1 || runner_status=$?
}
