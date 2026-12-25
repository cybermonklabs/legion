#!/usr/bin/env bash
# shellcheck disable=SC2016 # The backticks in single quotes are Markdown's code marks.
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$lib/daemon-go-job-fakes.sh"
daemon_go_fakes daemon-go-job-script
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

daemon_go_repo
printf '#!/usr/bin/env bash\n' >"$repo/mod/run.sh"
for script in guard proof bare fenced twice paths nodoc; do printf '#!/usr/bin/env bash\n' >"$repo/scripts/e2e/$script.sh"; done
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
printf '# paths.sh\n\nTools: `go`, `lib/loopback-dsn.py`\n' >"$repo/scripts/e2e/docs/paths.md"
mapfile -t guards < <(grep -o 'script:scripts/e2e/[A-Za-z0-9_][A-Za-z0-9_.-]*[.]sh' "$e2e/docs/daemon-go-job.md" | sort -u)
for guard in "${guards[@]}"; do
  name=$(basename "$guard" .sh)
  printf '#!/usr/bin/env bash\n' >"$repo/scripts/e2e/$name.sh"
  cp "$e2e/docs/$name.md" "$repo/scripts/e2e/docs/$name.md"
done
daemon_go_commit
daemon_go_settings "$scratch/settings.json"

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
accepted() {
  local label=$1
  shift
  submit accepted "$@"
  expect "$label: the client renders the Job" "$status" 0
  rm -rf "$scratch/accepted" "$scratch/accepted.log"
}
base=cd99d1b266d76f2a70d85011d826b839708d2be0
other=0123456789abcdef0123456789abcdef01234567

expect 'daemon-go-job.md names a script the Job runs' "$([ "${#guards[@]}" -gt 0 ] && echo named || echo 'none named')" named
for guard in "${guards[@]}"; do
  name=$(basename "$guard" .sh)
  submit "documented-$name" --step "$guard"
  expect "$guard, which daemon-go-job.md runs: the client reads the tools of its doc" "$status" 0
  [ "$status" = 0 ] || cat "$scratch/documented-$name.log" >&2
  expect "$guard, which daemon-go-job.md runs: its doc names a tool" \
    "$(jq '.steps[0].tools | length > 0' "$scratch/documented-$name/config.json" 2>/dev/null)" true
done

submit script-only --step 'script:scripts/e2e/guard.sh' --env RESULTS_MANY_HEADS_BASELINE=abc --build-dispatch "DISPATCH_BIN=$base"
expect 'a script step: the client renders the Job' "$status" 0
expect "a script step: the step names the script, the script as its one result, and each tool of its doc's Tools: line once" \
  "$(jq -c .steps "$scratch/script-only/config.json")" \
  '[{"script":"scripts/e2e/guard.sh","tests":["scripts/e2e/guard.sh"],"tools":["go","bun","curl","pg_dump"]}]'
expect 'a script step: the configuration names each server the Job builds' \
  "$(jq -c .build_dispatch "$scratch/script-only/config.json")" "[{\"name\":\"DISPATCH_BIN\",\"commit\":\"$base\"}]"
expect 'a script step: Bazel is asked about no Go package' "$(grep -c '//mod:' "$FAKE_CALLS/bazel-query" || true)" 0
expect '--env takes a name without the LEGION_ prefix' "$(jq -r .env.RESULTS_MANY_HEADS_BASELINE "$scratch/script-only/config.json")" abc
expect "--env's name is in the test container's environment" \
  "$(grep -A1 -E '^ +- name: "RESULTS_MANY_HEADS_BASELINE"$' "$scratch/script-only/job.yaml" | tail -n 1 | tr -d ' ')" 'value:"abc"'

submit go-then-script --step 'mod:.:TestA' --step 'script:scripts/e2e/proof.sh'
expect 'a Go step, then a script step: the client renders the Job' "$status" 0
expect 'a Go step, then a script step: the Job keeps their order' \
  "$(jq -c '[.steps[] | .dir // .script]' "$scratch/go-then-script/config.json")" '["mod","scripts/e2e/proof.sh"]'
expect 'a Go step beside a script step: Bazel is asked about its package' \
  "$(grep -qF '//mod:*' "$FAKE_CALLS/bazel-query" && echo asked || echo 'not asked')" asked
expect "a script step: the tools of its doc's Tools: line" "$(jq -c '.steps[1].tools' "$scratch/go-then-script/config.json")" '["git","tar"]'
expect 'a Go step: the configuration names no server to build' "$(jq -c .build_dispatch "$scratch/go-then-script/config.json")" '[]'

submit script-then-go --step 'script:scripts/e2e/proof.sh' --step 'mod:.:TestA'
expect 'a script step, then a Go step: the client renders the Job' "$status" 0
expect 'a script step, then a Go step: the Job keeps their order' \
  "$(jq -c '[.steps[] | .dir // .script]' "$scratch/script-then-go/config.json")" '["scripts/e2e/proof.sh","mod"]'

refused 'a script outside scripts/e2e' 'script:mod/run.sh' --step 'script:mod/run.sh'
refused 'a script path that climbs out of scripts/e2e' 'script:scripts/e2e/../../mod/run.sh' --step 'script:scripts/e2e/../../mod/run.sh'
refused 'a script the tested tree lacks' scripts/e2e/absent.sh --step 'script:scripts/e2e/absent.sh'
refused 'a script without a doc' scripts/e2e/nodoc.sh --step 'script:scripts/e2e/nodoc.sh'
refused 'a script whose doc has no Tools: line' scripts/e2e/bare.sh --step 'script:scripts/e2e/bare.sh'
refused 'a script whose Tools: line is in a code block' scripts/e2e/fenced.sh --step 'script:scripts/e2e/fenced.sh'
refused 'a script whose doc has two Tools: lines' scripts/e2e/twice.sh --step 'script:scripts/e2e/twice.sh'
refused 'a Tools: line that names a path' lib/loopback-dsn.py --step 'script:scripts/e2e/paths.sh'
refused 'a short commit to build' DISPATCH_BIN=cd99d1b --step 'script:scripts/e2e/guard.sh' --build-dispatch DISPATCH_BIN=cd99d1b
refused 'a variable name that is not upper case' "dispatch_bin=$base" \
  --step 'script:scripts/e2e/guard.sh' --build-dispatch "dispatch_bin=$base"
refused 'one name built twice' DISPATCH_BIN \
  --step 'script:scripts/e2e/guard.sh' --build-dispatch "DISPATCH_BIN=$base" --build-dispatch "DISPATCH_BIN=$other"
accepted 'two names built' \
  --step 'script:scripts/e2e/guard.sh' --build-dispatch "DISPATCH_BIN=$base" --build-dispatch "OTHER_BIN=$other"
refused 'a build no script step reads' '' --step 'mod:.:TestA' --build-dispatch "DISPATCH_BIN=$base"
accepted 'the same build beside a script step' \
  --step 'mod:.:TestA' --step 'script:scripts/e2e/guard.sh' --build-dispatch "DISPATCH_BIN=$base"
refused 'a build over the runner-owned DATABASE_URL' DATABASE_URL --step 'script:scripts/e2e/guard.sh' --build-dispatch "DATABASE_URL=$base"
refused '--env of the runner-owned DATABASE_URL' DATABASE_URL --step 'script:scripts/e2e/guard.sh' --env DATABASE_URL=postgres://elsewhere
refused '--env of a name the Job template sets' HOME --step 'script:scripts/e2e/guard.sh' --env HOME=/elsewhere
refused '--env of the bucket the cluster gives the pod' BUILD_IO_BUCKET --step 'script:scripts/e2e/guard.sh' --env BUILD_IO_BUCKET=elsewhere
refused '--env of a nats-server path the runner exports' TESTNATS_SERVER_2_15_4 \
  --step 'script:scripts/e2e/guard.sh' --env TESTNATS_SERVER_2_15_4=/elsewhere
refused '--env of a name a build sets' DISPATCH_BIN \
  --step 'script:scripts/e2e/guard.sh' --build-dispatch "DISPATCH_BIN=$base" --env DISPATCH_BIN=/elsewhere
accepted '--env of another name beside a build' \
  --step 'script:scripts/e2e/guard.sh' --build-dispatch "DISPATCH_BIN=$base" --env OTHER=/elsewhere
refused '--env of a name that is not upper case' lower=x --step 'script:scripts/e2e/guard.sh' --env lower=x

(
  cd "$scratch"
  for mode in explicit-tmp fallback; do
    status=0
    (
      if [[ $mode == explicit-tmp ]]; then export TMPDIR="$scratch/tmp"; else unset TMPDIR; fi
      client --dry-run --out "$mode/out" --step 'script:scripts/e2e/guard.sh'
    ) >"$mode.client.log" 2>&1 || status=$?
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

untemporary() {
  local where=$1 name=$2
  shift 2
  status=0
  (cd "$where" && unset TMPDIR && client --dry-run --step 'script:scripts/e2e/guard.sh' "$@") \
    >"$scratch/$name.log" 2>&1 || status=$?
}
mkdir -p "$scratch/dot/out"
untemporary "$scratch/dot/out" dot --out .
expect '--out . without TMPDIR: the client renders the Job' "$status" 0
expect '--out . without TMPDIR: the manifest is in it' "$(test -s "$scratch/dot/out/job.yaml" && echo present || echo absent)" present
expect '--out . without TMPDIR: the client leaves no work directory beside it' \
  "$(find "$scratch/dot" -mindepth 1 -maxdepth 1 -name 'daemon-go-job.*' | wc -l)" 0
untemporary "$scratch" in-checkout --out "$repo/evidence"
expect '--out in a clean checkout without TMPDIR: the client renders the Job' "$status" 0
expect '--out in a clean checkout without TMPDIR: Bazel reads that checkout, not a copy' "$(cut -d ' ' -f1 "$FAKE_CALLS/bazel")" "$repo"
expect '--out in a clean checkout without TMPDIR: the client leaves no work directory in it' \
  "$(find "$repo" -mindepth 1 -maxdepth 1 -name 'daemon-go-job.*' | wc -l)" 0
rm -rf "$repo/evidence"
: >"$scratch/a-file"
untemporary "$scratch" under-a-file --out "$scratch/a-file/out"
expect '--out under a file without TMPDIR: the client refuses' "$status" 2
expect '--out under a file without TMPDIR: the refusal names where it could make no work directory' \
  "$(grep -qF -- "$scratch/a-file" "$scratch/under-a-file.log" && echo named || echo 'not named')" named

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
: >"$FAKE_CALLS/go"
build "$first" "$scratch/build"
expect 'a build of a commit behind the tip: it succeeds' "$build_status" 0
expect 'a build of a commit behind the tip: the binary is the build of that commit' \
  "$(cat "$scratch/build/bin/DISPATCH_BIN")" 'package main // the first commit'
expect 'a build: it prints the binary'"'"'s SHA-256' "$(cat "$scratch/build.out")" \
  "$(sha256sum <"$scratch/build/bin/DISPATCH_BIN" | cut -d ' ' -f1)"
go_call=$(cat "$FAKE_CALLS/go")
for part in 'build' '-tags testhooks' './cmd/dispatch' 'GOTOOLCHAIN=auto'; do
  expect "a build: Go's command names $part" "$([[ " $go_call " == *" $part "* ]] && echo named || echo 'not named')" named
done
expect "a build: Go runs in the commit's packages/envoy" "$([[ $go_call =~ ^-C\ [^\ ]+/packages/envoy\  ]] && echo there || echo elsewhere)" there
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
printf '#!/usr/bin/env bash\necho "FAIL the-first-case: a reason"\nexit 1\n' >"$tree/scripts/e2e/fail.sh"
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
: >"$FAKE_CALLS/psql"
step_run 2 pass.sh '["bash","jq"]'
expect 'a passing script: its status' "$(cat "$scratch/out/step-2.status")" 0
expect 'a passing script: its verdict row' "$(cat "$scratch/out/step-2.verdict")" $'2\tscripts/e2e/pass.sh\tPASS\tscript'
expect 'a script step: the runner makes a database for that step on the primary server' \
  "$(grep -F -- "$dsn" "$FAKE_CALLS/psql" | grep -c 'script_step_2' || true)" 1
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
expect 'a failing script: its log holds its failure' "$(grep -c '^FAIL the-first-case: a reason$' "$scratch/out/step-3.log")" 1

step_run 4 unready.sh '["bash","no-such-tool-a","no-such-tool-b"]'
expect 'a script whose tools are missing: its status' "$(cat "$scratch/out/step-4.status")" 127
expect 'a script whose tools are missing: its verdict row' "$(cat "$scratch/out/step-4.verdict")" $'4\tscripts/e2e/unready.sh\tFAIL\tscript'
expect 'a script whose tools are missing: its log names each one' \
  "$(grep -c -e no-such-tool-a "$scratch/out/step-4.log" || true) $(grep -c -e no-such-tool-b "$scratch/out/step-4.log" || true)" '1 1'
expect 'a script whose tools are missing: it does not run' "$([ -e "$scratch/s/script-tmp/step-4/ran" ] && echo ran || echo 'not run')" 'not run'
expect 'a script whose tools are missing: no database is made for it' "$(grep -c script_step_4 "$FAKE_CALLS/psql" || true)" 0

tools=$scratch/tools
mkdir -p "$tools/scripts/e2e/lib" "$scratch/downloads/go/bin" "$scratch/runner-dest" "$scratch/runner-out"
cp "$lib/daemon-go-job-run.sh" "$lib/report-port.sh" "$lib/daemon-go-events.jq" "$lib/pinned-toolchain.sh" "$tools/"
cat >"$tools/scripts/e2e/lib/daemon-go-job-fixtures.py" <<'PY'
import json, pathlib, sys

if sys.argv[1] == "--select":
    sys.stdin.read()
    print(json.dumps({
        "groups": [{"packages": ["."], "tests": ["TestRun"]}],
        "ci_only": {"TestCI": [{"package": ".", "targets": [{"requires": {"tags": ["requires-docker"], "services": []}}]}]},
    }))
else:
    pathlib.Path(sys.argv[1], "notice").write_text("")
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
    archive.writestr(entry, '#!/usr/bin/env bash\nprintf "%s\\n" "$*" >>"$FAKE_CALLS/bun"\n')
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
echo "DATABASE_URL=$DATABASE_URL"
if [ -n "${DISPATCH_BIN-}" ]; then echo "the server: $(<"$DISPATCH_BIN")"; else echo 'no DISPATCH_BIN'; fi
BASH
"${git_env[@]}" git -C "$runner_tree" init -q
"${git_env[@]}" git -C "$runner_tree" remote add origin "file://$origin"
jq -n --arg first "$first" '{
  steps: [
    {script: "scripts/e2e/probe.sh", tests: ["scripts/e2e/probe.sh"], tools: ["bash"]},
    {dir: "mod", packages: ["."], tests: ["TestRun", "TestCI"]}
  ],
  build_dispatch: [{name: "DISPATCH_BIN", commit: $first}],
  postgres_settings: ["fsync=off"], postgres_pg_stat_settings: ["fsync=off"],
  nats: false, race: false, timeout: "60m", prepush_strace: null, jj: null, nats_server: null, env: {}
}' >"$scratch/runner-config.json"
: >"$FAKE_CALLS/psql"
runner_status=0
(
  cd "$runner_tree"
  env -0 >"$scratch/runner-start.env"
  bash "$tools/daemon-go-job-run.sh" "$scratch/runner-config.json" "$scratch/runner-out" "$scratch/runner-dest" "$scratch/runner-scratch"
) >"$scratch/runner.log" 2>&1 || runner_status=$?
expect 'the runner, a script step with a build, then a Go step: it finishes' "$runner_status" 0
[ "$runner_status" = 0 ] || cat "$scratch/runner.log" >&2
expect 'the runner: the script step runs as a script and passes' \
  "$(grep $'^1\t' "$scratch/runner-dest/verdict.tsv" 2>/dev/null)" $'1\tscripts/e2e/probe.sh\tPASS\tscript'
expect 'the runner: the script reads the server built from the named commit' \
  "$(grep -c '^the server: package main // the first commit$' "$scratch/runner-dest/step-1.log" 2>/dev/null || true)" 1
expect 'the runner: the script runs on a database of its own' \
  "$(grep -c "script_step_1" "$FAKE_CALLS/psql" || true)" 1
expect 'the runner: run.json names the built commit and its SHA-256' \
  "$(jq -c '[.build_dispatch[] | [.name, .commit, (.sha256 | test("^[0-9a-f]{64}$"))]]' "$scratch/runner-dest/run.json" 2>/dev/null)" \
  "[[\"DISPATCH_BIN\",\"$first\",true]]"
expect "the runner: run.json's SHA-256 is the built binary's" \
  "$(jq -r '.build_dispatch[0].sha256' "$scratch/runner-dest/run.json" 2>/dev/null)" \
  "$(sha256sum <"$scratch/runner-scratch/build-dispatch/bin/DISPATCH_BIN" 2>/dev/null | cut -d ' ' -f1)"
expect 'the runner: Bun installs the tree before the step' "$(cat "$FAKE_CALLS/bun" 2>/dev/null)" 'install --frozen-lockfile'
expect 'the runner: the Go step after the script step reports each of its tests' \
  "$(grep $'^2\t' "$scratch/runner-dest/verdict.tsv" 2>/dev/null | cut -f 2,3 | sort | tr '\n' ' ')" $'TestCI\tNOT_RUN TestRun\tPASS '
expect "the runner: run.json keys the Go step's CI-only test by that step" \
  "$(jq -c '[.ci_only[] | [.step, .test]]' "$scratch/runner-dest/run.json" 2>/dev/null)" '[[2,"TestCI"]]'

runner_names() {
  local entry name
  local -A before=()
  while IFS= read -r -d '' entry; do before[${entry%%=*}]=${entry#*=}; done <"$scratch/runner-start.env"
  while IFS= read -r -d '' entry; do
    name=${entry%%=*}
    case $name in PWD | OLDPWD | SHLVL | _) continue ;; esac
    [[ ${before[$name]+set} && ${before[$name]} == "${entry#*=}" ]] || printf '%s\n' "$name"
  done <"$1"
}
mapfile -t script_names < <(runner_names "$FAKE_CALLS/script.env" | grep -vx DISPATCH_BIN || true)
mapfile -t go_names < <(runner_names "$FAKE_CALLS/go-test.env")
expect 'the runner sets names in a script step' "$([ "${#script_names[@]}" -gt 0 ] && echo some || echo none)" some
expect 'the runner sets names in a Go step' "$([ "${#go_names[@]}" -gt 0 ] && echo some || echo none)" some
mapfile -t runner_set < <(printf '%s\n' "${script_names[@]}" "${go_names[@]}" | sort -u)
for name in "${runner_set[@]}"; do
  refused "--env $name, which the runner sets in a step" "$name" --step 'mod:.:TestA' --env "$name=x"
done

server_sha=$(printf 'a built server\n' | sha256sum | cut -d ' ' -f1)
script_run() {
  local name=$1
  daemon_go_pod "$2" $'1\tscripts/e2e/guard.sh\tPASS\tscript' $'2\tscripts/e2e/proof.sh\tFAIL\tscript'
  mkdir -p "$FAKE_POD/artifacts/step-1"
  printf 'evidence\n' >"$FAKE_POD/artifacts/step-1/evidence.tgz"
  status=0
  TMPDIR="$scratch/tmp" client --out "$scratch/$name" --step 'script:scripts/e2e/guard.sh' --step 'script:scripts/e2e/proof.sh' \
    --build-dispatch "DISPATCH_BIN=$base" >"$scratch/$name.log" 2>&1 || status=$?
}
script_run ran "$(jq -cn --arg commit "$base" --arg sha "$server_sha" \
  '{step_exit_codes: [0, 1], build_dispatch: [{name: "DISPATCH_BIN", commit: $commit, sha256: $sha}]}')"
expect 'two script steps, the second failing: the client exits 1' "$status" 1
[ "$status" = 1 ] || cat "$scratch/ran.log" >&2
expect 'two script steps: the client passes the first' "$(grep -cx 'PASS script:scripts/e2e/guard.sh' "$scratch/ran.log" || true)" 1
expect 'two script steps: the client fails the second, with its status and log' \
  "$(grep -cxF "FAIL script:scripts/e2e/proof.sh exit 1, its output in $scratch/ran/step-2.log" "$scratch/ran.log" || true)" 1
expect 'two script steps: the client names the server the Job built' \
  "$(grep -cxF "BUILD-DISPATCH DISPATCH_BIN commit $base sha256 $server_sha" "$scratch/ran.log" || true)" 1
expect 'a script step that left no evidence archive: the client names the archive' \
  "$(grep -cF "$scratch/ran/artifacts/step-2/evidence.tgz" "$scratch/ran.log" || true)" 1
expect 'a script step that left its evidence archive: the client names none missing' \
  "$(grep -cF "$scratch/ran/artifacts/step-1/evidence.tgz" "$scratch/ran.log" || true)" 0
script_run unbuilt '{"step_exit_codes": [0, 1]}'
expect 'a run.json that records no build the Job was asked for: the client has no verdict' "$status" 3
script_run unhashed "$(jq -cn --arg commit "$base" '{step_exit_codes: [0, 1], build_dispatch: [{name: "DISPATCH_BIN", commit: $commit, sha256: ""}]}')"
expect "a run.json that records a build without its SHA-256: the client has no verdict" "$status" 3

exit "$failed"
