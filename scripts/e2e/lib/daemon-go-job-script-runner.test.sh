#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$lib/daemon-go-job-fakes.sh"
daemon_go_fakes daemon-go-job-script-runner
daemon_go_psql
daemon_go_origin
daemon_go_runner_fixture
daemon_go_script_repo
daemon_go_commit
daemon_go_settings "$scratch/settings.json"

jq -n --arg first "$first" '{
  steps: [
    {script: "scripts/e2e/probe.sh", tests: ["scripts/e2e/probe.sh"], tools: ["bash"]},
    {dir: "mod", packages: ["."], tests: ["TestRun", "TestCI"]}
  ],
  build_dispatch: [{name: "DISPATCH_BIN", commit: $first}],
  postgres_settings: ["fsync=off"], postgres_pg_stat_settings: ["fsync=off"],
  nats: false, race: false, timeout: "60m", prepush_strace: null, jj: null, nats_server: null,
  env: {CALLER_SETTING: "from the caller"}
}' >"$scratch/mixed.json"
runner mixed "$scratch/mixed.json"
dest=$scratch/mixed-dest
expect 'the runner, a script step with a build, then a Go step: it finishes' "$runner_status" 0
[ "$runner_status" = 0 ] || cat "$scratch/mixed.log" >&2
expect 'the runner: the script step runs as a script and passes' \
  "$(grep $'^1\t' "$dest/verdict.tsv" 2>/dev/null)" $'1\tscripts/e2e/probe.sh\tPASS\tscript'
expect 'the runner: the script reads the server built from the named commit' \
  "$(grep -c '^the server: package main // the first commit$' "$dest/step-1.log" 2>/dev/null || true)" 1
expect 'the runner: the script runs on a database of its own' "$(grep -c "script_step_1" "$FAKE_CALLS/psql" || true)" 1
expect 'the runner: run.json names the built commit and its SHA-256' \
  "$(jq -c '[.build_dispatch[] | [.name, .commit, (.sha256 | test("^[0-9a-f]{64}$"))]]' "$dest/run.json" 2>/dev/null)" \
  "[[\"DISPATCH_BIN\",\"$first\",true]]"
expect "the runner: run.json's SHA-256 is the built binary's" \
  "$(jq -r '.build_dispatch[0].sha256' "$dest/run.json" 2>/dev/null)" \
  "$(sha256sum <"$scratch/mixed-scratch/build-dispatch/bin/DISPATCH_BIN" 2>/dev/null | cut -d ' ' -f1)"
expect 'the runner: Bun installs the tree before the step' "$(cat "$FAKE_CALLS/bun" 2>/dev/null)" 'install --frozen-lockfile'
expect "the runner: run.json records the Go archive's SHA-256 it checked" "$(jq -r '.script_toolchain.go_sha256' "$dest/run.json" 2>/dev/null)" "$go_sha"
expect 'the runner: the Go step after the script step reports each of its tests' \
  "$(grep $'^2\t' "$dest/verdict.tsv" 2>/dev/null | cut -f 2,3 | sort | tr '\n' ' ')" $'TestCI\tNOT_RUN TestRun\tPASS '
expect "the runner: run.json keys the Go step's CI-only test by that step" \
  "$(jq -c '[.ci_only[] | [.step, .test]]' "$dest/run.json" 2>/dev/null)" '[[2,"TestCI"]]'
expect 'the runner: run.json records each step, in order' \
  "$(jq -c '[.steps[] | .script // .dir]' "$dest/run.json" 2>/dev/null)" '["scripts/e2e/probe.sh","mod"]'
expect 'the runner: run.json records a database skip check for each step' "$(jq '.database_skip_checks | length' "$dest/run.json" 2>/dev/null)" 2
has_setting() { tr '\0' '\n' <"$1" 2>/dev/null | grep -cx 'CALLER_SETTING=from the caller' || true; }
expect "--env: the script step's environment holds the caller's value" "$(has_setting "$FAKE_CALLS/script.env")" 1
expect "--env: the Go step's environment holds the caller's value" "$(has_setting "$FAKE_CALLS/go-test.env")" 1
expect "--env: the fixture preparation for the steps reads the caller's value" \
  "$(jq -r '.CALLER_SETTING // "absent"' "$FAKE_CALLS/fixtures.env" 2>/dev/null)" 'from the caller'
expect "--env: the Job's bootstrap, here its bun install, does not" "$(has_setting "$FAKE_CALLS/bun.env")" 0

runner_names() {
  local entry name
  local -A before=()
  while IFS= read -r -d '' entry; do before[${entry%%=*}]=${entry#*=}; done <"$scratch/mixed-start.env"
  while IFS= read -r -d '' entry; do
    name=${entry%%=*}
    case $name in PWD | OLDPWD | SHLVL | _) continue ;; esac
    [[ ${before[$name]+set} && ${before[$name]} == "${entry#*=}" ]] || printf '%s\n' "$name"
  done <"$1"
}
mapfile -t callers < <(jq -r '(.env | keys[]), .build_dispatch[].name' "$scratch/mixed.json")
mapfile -t script_names < <(runner_names "$FAKE_CALLS/script.env" | grep -vxF -f <(printf '%s\n' "${callers[@]}") || true)
mapfile -t go_names < <(runner_names "$FAKE_CALLS/go-test.env" | grep -vxF -f <(printf '%s\n' "${callers[@]}") || true)
expect 'the runner sets names in a script step' "$([ "${#script_names[@]}" -gt 0 ] && echo some || echo none)" some
expect 'the runner sets names in a Go step' "$([ "${#go_names[@]}" -gt 0 ] && echo some || echo none)" some
mapfile -t runner_set < <(printf '%s\n' "${script_names[@]}" "${go_names[@]}" | sort -u)
for name in "${runner_set[@]}"; do
  refused "--env $name, which the runner sets in a step" "$name" --step 'mod:.:TestA' --env "$name=x"
done

jq '.steps = [.steps[0]] | del(.build_dispatch, .env)' "$scratch/mixed.json" >"$scratch/script.json"
stopped() {
  local label=$1 name=$2
  expect "$label: the runner stops" "$runner_status" 3
  expect "$label: the script does not run" "$(grep -cxF "$scratch/$name-tree" "$FAKE_CALLS/probe-ran" || true)" 0
  expect "$label: no step reports" "$(test -e "$scratch/$name-dest/step-1.log" || test -e "$scratch/$name-dest/verdict.tsv" && echo reported || echo none)" none
}
cp -R "$runner_tree" "$scratch/wrong-go-tree"
sed -i "s/^ARG GO_SHA256=.*/ARG GO_SHA256=$(printf '%064d' 1)/" "$scratch/wrong-go-tree/packages/daemon/docker/worker.Dockerfile"
runner wrong-go "$scratch/script.json" "$scratch/wrong-go-tree"
stopped 'a Go download that does not match ARG GO_SHA256' wrong-go
cp -R "$runner_tree" "$scratch/wrong-bun-tree"
sed -i 's/^ci_tools_verify() .*/ci_tools_verify() { return 1; }/' "$scratch/wrong-bun-tree/.github/scripts/ci-tools.sh"
runner wrong-bun "$scratch/script.json" "$scratch/wrong-bun-tree"
stopped 'a Bun download the bun-linux-x64 row does not verify' wrong-bun
runner right "$scratch/script.json"
expect 'the same script step on the tree that pins what it downloads: it runs' "$runner_status" 0

exit "$failed"
