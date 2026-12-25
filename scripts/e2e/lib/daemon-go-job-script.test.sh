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
  local label=$1 pattern=$2
  shift 2
  submit refused "$@"
  expect "$label: the client refuses" "$status" 2
  expect "$label: the refusal says why" "$(grep -cF -- "$pattern" "$scratch/refused.log" || true)" 1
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

refused 'a script outside scripts/e2e' 'a script step names a scripts/e2e/<name>.sh' --step 'script:mod/run.sh'
refused 'a script path that climbs out of scripts/e2e' 'a script step names a scripts/e2e/<name>.sh' --step 'script:scripts/e2e/../../mod/run.sh'
refused 'a script the tested tree lacks' 'no scripts/e2e/absent.sh in the tested tree' --step 'script:scripts/e2e/absent.sh'
refused 'a script without a doc' 'no scripts/e2e/docs/nodoc.md in the tested tree' --step 'script:scripts/e2e/nodoc.sh'
refused 'a script whose doc names no tool' 'scripts/e2e/docs/bare.md names no tool' --step 'script:scripts/e2e/bare.sh'
refused 'a short commit to build' 'invalid --build-dispatch: DISPATCH_BIN=cd99d1b' \
  --step 'script:scripts/e2e/guard.sh' --build-dispatch DISPATCH_BIN=cd99d1b
refused 'a variable name that is not upper case' "invalid --build-dispatch: dispatch_bin=$base" \
  --step 'script:scripts/e2e/guard.sh' --build-dispatch "dispatch_bin=$base"
refused 'one name built twice' '--build-dispatch names DISPATCH_BIN twice' \
  --step 'script:scripts/e2e/guard.sh' --build-dispatch "DISPATCH_BIN=$base" --build-dispatch "DISPATCH_BIN=$other"
refused 'a build no script step reads' '--build-dispatch reaches only script steps' \
  --step 'mod:.:TestA' --build-dispatch "DISPATCH_BIN=$base"
refused 'a build over the runner-owned DATABASE_URL' 'runner-owned name: DATABASE_URL' \
  --step 'script:scripts/e2e/guard.sh' --build-dispatch "DATABASE_URL=$base"
refused '--env of the runner-owned DATABASE_URL' 'runner-owned name: DATABASE_URL' \
  --step 'script:scripts/e2e/guard.sh' --env DATABASE_URL=postgres://elsewhere
refused "--env of a name the Job template sets" 'runner-owned name: HOME' \
  --step 'script:scripts/e2e/guard.sh' --env HOME=/elsewhere
refused '--env of a nats-server path the runner exports' 'runner-owned name: TESTNATS_SERVER_2_15_4' \
  --step 'script:scripts/e2e/guard.sh' --env TESTNATS_SERVER_2_15_4=/elsewhere
refused '--env of a name a build sets' '--env DISPATCH_BIN: --build-dispatch sets DISPATCH_BIN' \
  --step 'script:scripts/e2e/guard.sh' --build-dispatch "DISPATCH_BIN=$base" --env DISPATCH_BIN=/elsewhere
refused '--env of a name that is not upper case' 'invalid --env: lower=x' \
  --step 'script:scripts/e2e/guard.sh' --env lower=x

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
    export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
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
  "$(grep -c "commit $other could not be fetched" "$scratch/missing.err" || true)" 1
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
  "$(grep -c 'scripts/e2e/unready.sh needs no-such-tool-a no-such-tool-b, which the Job does not have' "$scratch/out/step-4.log")" 1
expect 'a script whose tools are missing: it does not run' "$([ -e "$scratch/s/script-tmp/step-4/ran" ] && echo ran || echo 'not run')" 'not run'
expect 'a script whose tools are missing: no database is made for it' "$(grep -c script_step_4 "$scratch/calls/psql" || true)" 0

exit "$failed"
