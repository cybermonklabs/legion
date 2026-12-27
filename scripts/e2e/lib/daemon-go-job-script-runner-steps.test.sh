#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$lib/daemon-go-job-fakes.sh"
daemon_go_fakes daemon-go-job-script-runner-steps
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-runner-fakes.sh
. "$lib/daemon-go-job-runner-fakes.sh"
daemon_go_psql
daemon_go_origin
daemon_go_runner_fixture
daemon_go_script_repo
daemon_go_commit
daemon_go_settings "$scratch/settings.json"

jq -n --arg first "$first" '{
  steps: [
    {script: "scripts/e2e/probe.sh", tests: ["scripts/e2e/probe.sh"], tools: ["bash"], cases: ["the-probe-case"]},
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

PROBE_REPORTS_NOTHING=1 runner silent "$scratch/mixed.json"
expect 'the runner, a script step whose script exits 0 having reported no case: the Job fails' "$runner_status" 3
expect 'the runner, a script step that reported no case: its log in the bucket names the case it did not report' \
  "$(grep -c the-probe-case "$scratch/silent-dest/step-1.log" 2>/dev/null || true)" 1
expect 'the runner, a script step that reported no case: its error log in the bucket names it too' \
  "$(grep -c the-probe-case "$scratch/silent-dest/step-1.stderr.log" 2>/dev/null || true)" 1
expect 'the runner, a script step that reported no case: no step reports a result' \
  "$([ -e "$scratch/silent-dest/verdict.tsv" ] && echo reported || echo none)" none
expect 'the runner, a script step that reported no case: no later step runs and no run.json is written' \
  "$(find "$scratch/silent-out/step-2.log" "$scratch/silent-dest/run.json" 2>/dev/null | wc -l)" 0

stamp_helper=$runner_tree/packages/envoy/scripts/nats-server-stamp.sh
mkdir -p "${stamp_helper%/*}"
printf '#!/usr/bin/env bash\necho -stamp-of-the-tested-tree\n' >"$stamp_helper"
chmod +x "$stamp_helper"
expect "the runner, a tested tree with no nats-server stamp: its Go tests take no flag of one" \
  "$(grep -c -- '^-C mod test .*-stamp-of-the-tested-tree' "$FAKE_CALLS/go" || true)" 0
runner stamped "$scratch/mixed.json"
expect "the runner, a tested tree with a nats-server stamp: it finishes" "$runner_status" 0
expect "the runner, a tested tree with a nats-server stamp: its Go tests take that stamp's flags" \
  "$(grep -c -- '^-C mod test .*-stamp-of-the-tested-tree' "$FAKE_CALLS/go" || true)" 1

exit "$failed"
