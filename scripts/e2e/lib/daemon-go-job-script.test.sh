#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
e2e=$(cd -- "$lib/.." && pwd -P)
scratch=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/daemon-go-job-script.XXXXXXXX")
scratch=$(cd -- "$scratch" && pwd -P)
trap 'rm -rf -- "$scratch"' EXIT
mkdir "$scratch/bin" "$scratch/tmp" "$scratch/calls"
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

cat >"$scratch/bin/kubectl" <<'BASH'
#!/usr/bin/env bash
case " $* " in
  *' --dry-run=server '*) printf kueue.x-k8s.io/multikueue ;;
  *) exit 1 ;;
esac
BASH
cat >"$scratch/bin/bazel" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
for arg in "$@"; do
  if [[ $arg == --query_file=* ]]; then query=${arg#*=}; fi
done
printf '%s\n' "$(<"$query")" >"$FAKE_CALLS/bazel-query"
if [[ $(<"$query") == *'"//mod:*"'* ]]; then
  echo '{"type":"RULE","rule":{"name":"//mod:mod_test","ruleClass":"go_test","attribute":[]}}'
fi
echo '{"type":"RULE","rule":{"name":"//bazel/postgres:server_pg_stat","attribute":[{"name":"args","type":"STRING_LIST","stringListValue":["-c","shared_preload_libraries=pg_stat_statements"]}]}}'
BASH
cat >"$scratch/bin/go" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s GOTOOLCHAIN=%s\n' "$*" "${GOTOOLCHAIN-}" >>"$FAKE_CALLS/go"
if [[ $1 == -C && $3 == list ]]; then
  jq -cn --arg dir "$(realpath "$2")" '{Dir:$dir, ImportPath:"example.test/mod"}'
  exit 0
fi
if [[ $1 == -C && $3 == build ]]; then
  source=$2/cmd/dispatch/main.go
  [ -f "$source" ] || { echo "no ./cmd/dispatch in $2" >&2; exit 1; }
  while [ "$#" -gt 0 ]; do
    [ "$1" != -o ] || out=$2
    shift
  done
  cp "$source" "$out"
  exit 0
fi
exit 2
BASH
cat >"$scratch/bin/psql" <<'BASH'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$FAKE_CALLS/psql"
BASH
chmod +x "$scratch/bin/kubectl" "$scratch/bin/bazel" "$scratch/bin/go" "$scratch/bin/psql"
export FAKE_CALLS="$scratch/calls"
export PATH="$scratch/bin:$PATH"

unset "${!GIT_@}"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
git_env=(env GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.invalid GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.invalid)
repo=$scratch/repo
mkdir -p "$repo/scripts/e2e/lib" "$repo/scripts/e2e/docs" "$repo/.github/scripts" "$repo/mod"
cp "$e2e/daemon-go-job.sh" "$e2e/daemon-go-job.yaml" "$repo/scripts/e2e/"
cp "$lib/daemon-go-job-bazel.py" "$repo/scripts/e2e/lib/"
printf '#!/usr/bin/env bash\necho "postgres -c fsync=off"\n' >"$repo/.github/scripts/postgres-service-settings.sh"
chmod +x "$repo/.github/scripts/postgres-service-settings.sh"
printf 'module example.test/mod\n' >"$repo/mod/go.mod"
printf '#!/usr/bin/env bash\n' >"$repo/mod/run.sh"
for script in guard proof bare nodoc; do printf '#!/usr/bin/env bash\n' >"$repo/scripts/e2e/$script.sh"; done
cat >"$repo/scripts/e2e/docs/guard.md" <<'MD'
# guard.sh

```sh
Runs on any Linux host with `not-a-tool`: a line in a code block names no tool.
```

Runs on any Linux host with `go`, `bun` and `curl` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md)) — no Docker.
It needs `jq` too, on a line after the first that names the tools.
MD
cat >"$repo/scripts/e2e/docs/proof.md" <<'MD'
# proof.sh

The proof needs `git`, `tar` and `git` again.
MD
printf '# bare.sh\n\nIt runs with what the host has.\n' >"$repo/scripts/e2e/docs/bare.md"
"${git_env[@]}" git -C "$repo" init -q
"${git_env[@]}" git -C "$repo" add -A
"${git_env[@]}" git -C "$repo" commit -q -m base

jq -n --arg kube "$scratch/kubeconfig" \
  '{bucket: "example-west", labelDomain: "example.test", managerKubeconfig: $kube, nodeSelector: {pool: "build"}, owner: "o", project: "p"}' \
  >"$scratch/settings.json"
submit() {
  local name=$1
  shift
  status=0
  "${git_env[@]}" LEGION_BUILD_JOB_SETTINGS="$scratch/settings.json" TMPDIR="$scratch/tmp" \
    bash "$repo/scripts/e2e/daemon-go-job.sh" --dry-run --no-nats --ref HEAD --session s --session-title t \
    --out "$scratch/$name" "$@" >"$scratch/$name.log" 2>&1 || status=$?
}
refused() {
  local label=$1
  shift
  submit refused "$@"
  expect "$label: the client refuses" "$status" 2
  expect "$label: no Job configuration is written" "$([ -e "$scratch/refused/config.json" ] && echo written || echo none)" none
  rm -rf "$scratch/refused" "$scratch/refused.log"
}
base=cd99d1b266d76f2a70d85011d826b839708d2be0
other=0123456789abcdef0123456789abcdef01234567

submit script-only --step 'script:scripts/e2e/guard.sh' --env RESULTS_MANY_HEADS_BASELINE=abc --build-dispatch "DISPATCH_BIN=$base"
expect 'a script step: the client renders the Job' "$status" 0
expect 'a script step: the step names the script, the script as its one result, and the tools of its doc' \
  "$(jq -c .steps "$scratch/script-only/config.json")" \
  '[{"script":"scripts/e2e/guard.sh","tests":["scripts/e2e/guard.sh"],"tools":["go","bun","curl"]}]'
expect 'a script step: the configuration names each server the Job builds' \
  "$(jq -c .build_dispatch "$scratch/script-only/config.json")" "[{\"name\":\"DISPATCH_BIN\",\"commit\":\"$base\"}]"
expect 'a script step: Bazel is asked only for the pg_stat server' "$(cat "$scratch/calls/bazel-query")" //bazel/postgres:server_pg_stat
expect '--env takes a name without the LEGION_ prefix' "$(jq -r .env.RESULTS_MANY_HEADS_BASELINE "$scratch/script-only/config.json")" abc
expect "--env's name is in the test container's environment" \
  "$(grep -A1 -E '^ +- name: "RESULTS_MANY_HEADS_BASELINE"$' "$scratch/script-only/job.yaml" | tail -n 1 | tr -d ' ')" 'value:"abc"'

submit go-then-script --step 'mod:.:TestA' --step 'script:scripts/e2e/proof.sh'
expect 'a Go step, then a script step: the client renders the Job' "$status" 0
expect 'a Go step, then a script step: the Job keeps their order' \
  "$(jq -c '[.steps[] | .dir // .script]' "$scratch/go-then-script/config.json")" '["mod","scripts/e2e/proof.sh"]'
expect 'a script step: each tool its doc names counts once' \
  "$(jq -c '.steps[1].tools' "$scratch/go-then-script/config.json")" '["git","tar"]'
expect 'a Go step: the configuration names no server to build' "$(jq -c .build_dispatch "$scratch/go-then-script/config.json")" '[]'

submit script-then-go --step 'script:scripts/e2e/proof.sh' --step 'mod:.:TestA'
expect 'a script step, then a Go step: the client renders the Job' "$status" 0
expect 'a script step, then a Go step: the Job keeps their order' \
  "$(jq -c '[.steps[] | .dir // .script]' "$scratch/script-then-go/config.json")" '["scripts/e2e/proof.sh","mod"]'

refused 'a script outside scripts/e2e' --step 'script:mod/run.sh'
refused 'a script path that climbs out of scripts/e2e' --step 'script:scripts/e2e/../../mod/run.sh'
refused 'a script the tested tree lacks' --step 'script:scripts/e2e/absent.sh'
refused 'a script without a doc' --step 'script:scripts/e2e/nodoc.sh'
refused 'a script whose doc names no tool' --step 'script:scripts/e2e/bare.sh'
refused 'a short commit to build' --step 'script:scripts/e2e/guard.sh' --build-dispatch DISPATCH_BIN=cd99d1b
refused 'a variable name that is not upper case' --step 'script:scripts/e2e/guard.sh' --build-dispatch "dispatch_bin=$base"
refused 'one name built twice' \
  --step 'script:scripts/e2e/guard.sh' --build-dispatch "DISPATCH_BIN=$base" --build-dispatch "DISPATCH_BIN=$other"
refused 'a build no script step reads' --step 'mod:.:TestA' --build-dispatch "DISPATCH_BIN=$base"
refused 'a build over the runner-owned DATABASE_URL' --step 'script:scripts/e2e/guard.sh' --build-dispatch "DATABASE_URL=$base"
refused '--env of the runner-owned DATABASE_URL' --step 'script:scripts/e2e/guard.sh' --env DATABASE_URL=postgres://elsewhere
refused '--env of a name the Job template sets' --step 'script:scripts/e2e/guard.sh' --env HOME=/elsewhere
refused '--env of a nats-server path the runner exports' --step 'script:scripts/e2e/guard.sh' --env TESTNATS_SERVER_2_15_4=/elsewhere
refused '--env of a name a build sets' \
  --step 'script:scripts/e2e/guard.sh' --build-dispatch "DISPATCH_BIN=$base" --env DISPATCH_BIN=/elsewhere
refused '--env of a name that is not upper case' --step 'script:scripts/e2e/guard.sh' --env lower=x

origin=$scratch/origin
mkdir -p "$origin/packages/envoy/cmd/dispatch"
"${git_env[@]}" git -C "$origin" init -q
printf 'package main // the first commit\n' >"$origin/packages/envoy/cmd/dispatch/main.go"
"${git_env[@]}" git -C "$origin" add -A
"${git_env[@]}" git -C "$origin" commit -q -m first
first=$("${git_env[@]}" git -C "$origin" rev-parse HEAD)
printf 'package main // the tip\n' >"$origin/packages/envoy/cmd/dispatch/main.go"
"${git_env[@]}" git -C "$origin" commit -q -am tip
build() {
  build_status=0
  (
    # shellcheck source=/dev/null
    . "$lib/daemon-go-job-run.sh"
    daemon_go_build_dispatch DISPATCH_BIN "$1" "file://$origin" "$2"
  ) >"$2.out" 2>"$2.err" || build_status=$?
}
: >"$scratch/calls/go"
build "$first" "$scratch/build"
expect 'a build of a commit behind the tip: it succeeds' "$build_status" 0
expect 'a build of a commit behind the tip: the binary is the build of that commit' \
  "$(cat "$scratch/build/bin/DISPATCH_BIN")" 'package main // the first commit'
expect 'a build: it prints the binary'"'"'s SHA-256' "$(cat "$scratch/build.out")" \
  "$(sha256sum <"$scratch/build/bin/DISPATCH_BIN" | cut -d ' ' -f1)"
expect "a build: Go builds ./cmd/dispatch with testhooks in that commit's packages/envoy, on the Go its go.mod selects" \
  "$(cat "$scratch/calls/go")" \
  "-C $scratch/build/DISPATCH_BIN/src/packages/envoy build -tags testhooks -o $scratch/build/bin/DISPATCH_BIN ./cmd/dispatch GOTOOLCHAIN=auto"
build "$other" "$scratch/missing"
expect 'a build of a commit the origin lacks: it fails' "$([ "$build_status" -ne 0 ] && echo failed || echo succeeded)" failed
expect 'a build of a commit the origin lacks: the error names the commit' \
  "$(grep -q -- "$other" "$scratch/missing.err" && echo named || echo 'not named')" named
expect 'a build of a commit the origin lacks: no binary' "$([ -e "$scratch/missing/bin/DISPATCH_BIN" ] && echo present || echo absent)" absent

tree=$scratch/tree
mkdir -p "$tree/scripts/e2e"
cat >"$tree/scripts/e2e/pass.sh" <<'BASH'
#!/usr/bin/env bash
echo "DATABASE_URL=$DATABASE_URL"
echo "TMPDIR=$TMPDIR"
echo "DISPATCH_BIN=${DISPATCH_BIN-unset}"
echo "DISPATCH_TEST_DATABASE_URL=${DISPATCH_TEST_DATABASE_URL-unset}"
echo "GOTOOLCHAIN=$GOTOOLCHAIN"
echo kept >"$TMPDIR/kept.txt"
echo 'a line on stderr' >&2
BASH
printf '#!/usr/bin/env bash\necho "FAIL the-results-route-is-served: 404"\nexit 1\n' >"$tree/scripts/e2e/fail.sh"
cat >"$tree/scripts/e2e/unready.sh" <<'BASH'
#!/usr/bin/env bash
touch "$TMPDIR/ran"
BASH
dsn='postgres://postgres:ci@localhost:5432/postgres?sslmode=disable'
step_run() {
  local n=$1 script=$2 tool_list=$3
  mkdir -p "$scratch/out/artifacts"
  (
    cd "$tree"
    # shellcheck source=/dev/null
    . "$lib/daemon-go-job-run.sh"
    export DISPATCH_TEST_DATABASE_URL=$dsn
    status=''
    daemon_go_script_step "$n" "$(jq -cn --arg script "scripts/e2e/$script" --argjson tools "$tool_list" \
      '{script:$script, tests:[$script], tools:$tools}')" "$dsn" "$scratch/s" "$scratch/out" "$PATH" DISPATCH_BIN=/built/envoy-dispatch
    printf '%s\n' "$status" >"$scratch/out/step-$n.status"
  ) >"$scratch/out/step-$n.runner" 2>&1 || echo "runner exit $?" >>"$scratch/out/step-$n.status"
}
: >"$scratch/calls/psql"
step_run 2 pass.sh '["bash","jq"]'
expect 'a passing script: its status' "$(cat "$scratch/out/step-2.status")" 0
expect 'a passing script: its verdict row' "$(cat "$scratch/out/step-2.verdict")" $'2\tscripts/e2e/pass.sh\tPASS\tscript'
expect 'a script step: the runner makes a database of its own' "$(cat "$scratch/calls/psql")" \
  "$dsn -Xq -v ON_ERROR_STOP=1 -c CREATE DATABASE script_step_2"
expect 'a script step: DATABASE_URL names that database on the primary server' \
  "$(grep -c '^DATABASE_URL=postgres://postgres:ci@localhost:5432/script_step_2?sslmode=disable$' "$scratch/out/step-2.log")" 1
expect 'a script step: TMPDIR is a directory of its own on the Job disk' \
  "$(grep -c "^TMPDIR=$scratch/s/script-tmp/step-2\$" "$scratch/out/step-2.log")" 1
expect 'a script step: each build is in its environment' "$(grep -c '^DISPATCH_BIN=/built/envoy-dispatch$' "$scratch/out/step-2.log")" 1
expect "a script step: the Go tests' database is not" "$(grep -c '^DISPATCH_TEST_DATABASE_URL=unset$' "$scratch/out/step-2.log")" 1
expect 'a script step: Go stays the release the tree pins' "$(grep -c '^GOTOOLCHAIN=local$' "$scratch/out/step-2.log")" 1
expect 'a script step: its log holds its stderr' "$(grep -c '^a line on stderr$' "$scratch/out/step-2.log")" 1
expect 'a script step: its evidence archive holds what it left in TMPDIR' \
  "$(tar -xOzf "$scratch/out/artifacts/step-2/evidence.tgz" ./kept.txt)" kept

step_run 3 fail.sh '["bash"]'
expect 'a failing script: its status' "$(cat "$scratch/out/step-3.status")" 1
expect 'a failing script: its verdict row' "$(cat "$scratch/out/step-3.verdict")" $'3\tscripts/e2e/fail.sh\tFAIL\tscript'
expect 'a failing script: its log holds its failure' "$(grep -c '^FAIL the-results-route-is-served: 404$' "$scratch/out/step-3.log")" 1

step_run 4 unready.sh '["bash","no-such-tool-a","no-such-tool-b"]'
expect 'a script whose tools are missing: its status' "$(cat "$scratch/out/step-4.status")" 127
expect 'a script whose tools are missing: its verdict row' "$(cat "$scratch/out/step-4.verdict")" $'4\tscripts/e2e/unready.sh\tFAIL\tscript'
expect 'a script whose tools are missing: its log names each one' \
  "$(grep -c -e no-such-tool-a "$scratch/out/step-4.log" || true) $(grep -c -e no-such-tool-b "$scratch/out/step-4.log" || true)" '1 1'
expect 'a script whose tools are missing: it does not run' "$([ -e "$scratch/s/script-tmp/step-4/ran" ] && echo ran || echo 'not run')" 'not run'
expect 'a script whose tools are missing: no database is made for it' "$(grep -c script_step_4 "$scratch/calls/psql" || true)" 0

(
  cd "$scratch"
  for mode in explicit-tmp fallback; do
    status=0
    placement=(-u TMPDIR)
    if [[ $mode == explicit-tmp ]]; then
      placement=("TMPDIR=$scratch/tmp")
    fi
    "${git_env[@]}" env "${placement[@]}" LEGION_BUILD_JOB_SETTINGS="$scratch/settings.json" \
      bash "$repo/scripts/e2e/daemon-go-job.sh" --dry-run --no-nats --ref HEAD --session s --session-title t \
      --out "$mode/out" --step 'script:scripts/e2e/guard.sh' >"$mode.client.log" 2>&1 || status=$?
    expect "a relative output away from the checkout ($mode): the client renders the Job" "$status" 0
    if [[ $status -ne 0 ]]; then
      cat "$mode.client.log" >&2
    else
      expect "a relative output away from the checkout ($mode): manifest goes in the caller's directory" \
        "$(test -s "$mode/out/job.yaml" && printf present)" present
    fi
    expect "a relative output away from the checkout ($mode): the client leaves no work directory beside the output" \
      "$(find "$mode" -mindepth 1 -maxdepth 1 -name 'daemon-go-job.*' | wc -l)" 0
  done
  exit "$failed"
) || failed=1

tools=$scratch/tools
mkdir -p "$tools/scripts/e2e/lib" "$scratch/downloads/go/bin" "$scratch/runner-dest" "$scratch/runner-out"
cp "$lib/daemon-go-job-run.sh" "$lib/report-port.sh" "$tools/"
cat >"$tools/scripts/e2e/lib/daemon-go-job-fixtures.py" <<'PY'
import pathlib, sys
pathlib.Path(sys.argv[1], "notice").write_text("")
PY
cat >"$scratch/bin/gcloud" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
[ "$1 $2" = "storage cp" ] || exit 2
shift 2
paths=()
for arg in "$@"; do
  case $arg in --*) ;; *) paths+=("$arg") ;; esac
done
cp -r "${paths[0]}" "${paths[1]}"
BASH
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
chmod +x "$scratch/bin/gcloud" "$scratch/bin/curl" "$scratch/bin/cc" "$scratch/bin/daemon-go-job-auth" "$scratch/bin/psql"
export FAKE_DOWNLOADS="$scratch/downloads"
cp "$scratch/bin/go" "$scratch/downloads/go/bin/go"
tar -C "$scratch/downloads" -czf "$scratch/downloads/go.tgz" go
go_sha=$(sha256sum <"$scratch/downloads/go.tgz" | cut -d ' ' -f1)
python3 - "$scratch/downloads/bun.zip" <<'PY'
import sys, zipfile
with zipfile.ZipFile(sys.argv[1], "w") as archive:
    entry = zipfile.ZipInfo("bun-linux-x64/bun")
    entry.external_attr = 0o755 << 16
    archive.writestr(entry, '#!/usr/bin/env bash\nprintf "%s\\n" "$*" >>"$FAKE_CALLS/bun"\n')
PY
runner_tree=$scratch/runner-tree
mkdir -p "$runner_tree/packages/daemon/docker" "$runner_tree/.github/scripts" "$runner_tree/scripts/e2e"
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
echo "DATABASE_URL=$DATABASE_URL"
if [ -n "${DISPATCH_BIN-}" ]; then echo "the server: $(<"$DISPATCH_BIN")"; else echo 'no DISPATCH_BIN'; fi
BASH
"${git_env[@]}" git -C "$runner_tree" init -q
"${git_env[@]}" git -C "$runner_tree" remote add origin "file://$origin"
jq -n --arg first "$first" '{
  steps: [{script: "scripts/e2e/probe.sh", tests: ["scripts/e2e/probe.sh"], tools: ["bash"]}],
  build_dispatch: [{name: "DISPATCH_BIN", commit: $first}],
  postgres_settings: ["fsync=off"], postgres_pg_stat_settings: ["fsync=off"],
  nats: false, race: false, timeout: "60m", prepush_strace: null, jj: null, nats_server: null, env: {}
}' >"$scratch/runner-config.json"
: >"$scratch/calls/psql"
runner_status=0
(
  cd "$runner_tree"
  bash "$tools/daemon-go-job-run.sh" "$scratch/runner-config.json" "$scratch/runner-out" "$scratch/runner-dest" "$scratch/runner-scratch"
) >"$scratch/runner.log" 2>&1 || runner_status=$?
expect 'the runner, a script step with a build: it finishes' "$runner_status" 0
expect 'the runner: the script step runs as a script and passes' \
  "$(cat "$scratch/runner-dest/verdict.tsv" 2>/dev/null)" $'1\tscripts/e2e/probe.sh\tPASS\tscript'
expect 'the runner: the script reads the server built from the named commit' \
  "$(grep -c '^the server: package main // the first commit$' "$scratch/runner-dest/step-1.log" 2>/dev/null || true)" 1
expect 'the runner: the script runs on a database of its own' \
  "$(grep -c "CREATE DATABASE script_step_1" "$scratch/calls/psql" || true)" 1
expect 'the runner: run.json names the built commit and its SHA-256' \
  "$(jq -c '[.build_dispatch[] | [.name, .commit, (.sha256 | test("^[0-9a-f]{64}$"))]]' "$scratch/runner-dest/run.json" 2>/dev/null)" \
  "[[\"DISPATCH_BIN\",\"$first\",true]]"
expect "the runner: run.json's SHA-256 is the built binary's" \
  "$(jq -r '.build_dispatch[0].sha256' "$scratch/runner-dest/run.json" 2>/dev/null)" \
  "$(sha256sum <"$scratch/runner-scratch/build-dispatch/bin/DISPATCH_BIN" 2>/dev/null | cut -d ' ' -f1)"
expect 'the runner: Bun installs the tree before the step' "$(cat "$scratch/calls/bun" 2>/dev/null)" 'install --frozen-lockfile'

exit "$failed"
