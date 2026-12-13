#!/usr/bin/env bash
# Builds --dispatch-commit with packages/envoy/scripts/build-dispatch-build.sh and runs the
# document and priority-description save/reload rows of html-first-line.e2e.ts against that
# build, in Chromium, with one worker and no retries. Production is read only: this script
# addresses only the isolated loopback stack and PostgreSQL 18 the browser harness starts.
#
# Run in the CI browser image, as a non-root user, with the pinned Bun, Go, Node, jq, git,
# tar, sha256sum and setsid on PATH. The checkout must hold the driver, the history of the
# requested commit and the release tag the build helper needs. No credential is needed.
#
# DISPATCH_HTML_FIRST_LINE_EVIDENCE_DIR optionally names an empty directory. The run keeps
# it (or a fresh one under TMPDIR): step logs, the built commit and binary hash, Playwright's
# reports and attachments, and summary.txt. Exit 0 means every selected row passed; 1 means
# each failing row failed a named assertion after its setup; 2 means no behavioral result.
# A pre-guard negative control must exit 1 at stored read or after reload, not setup or bytes.
# scripts/e2e/docs/dispatch-html-first-line.md gives the invocation, evidence and refusals.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd -P) || exit 2
root=$(cd "$here/../.." && pwd -P) || exit 2
started=$SECONDS
label='dispatch html first line e2e'
usage='usage: bash scripts/e2e/dispatch-html-first-line.sh --dispatch-commit <40-hex commit>'

# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$here/lib/run-verdict.sh"

commit=''
while [ $# -gt 0 ]; do
  case "$1" in
    -h | --help)
      printf '%s\n' "$usage" \
        'Builds the commit and runs the real document and priority-description save/reload rows.' \
        'Needs the CI browser image, non-root, Go, the pinned Bun, and the commit history and tags.' \
        'DISPATCH_HTML_FIRST_LINE_EVIDENCE_DIR optionally names an empty evidence directory.' \
        'Exit 0: all rows passed. Exit 1: named assertion failure. Exit 2: no behavioral result.'
      exit 0
      ;;
    --dispatch-commit)
      [ $# -ge 2 ] || { echo "$usage" >&2; exit 2; }
      commit=$2
      shift 2
      ;;
    --dispatch-commit=*) commit=${1#*=}; shift ;;
    *) echo "$label: unknown argument '$1'. $usage" >&2; exit 2 ;;
  esac
done
[[ "$commit" =~ ^[0-9a-f]{40}$ ]] || {
  echo "$label: --dispatch-commit must be 40 lowercase hexadecimal characters. $usage" >&2
  exit 2
}

evidence=''
summary=/dev/null
work=''
step_pid=''
step_name=''
step_log=''
step_rc=0
outcome=''
fail_reason=''

hf_say() { printf '%s\n' "$*" | tee -a "$summary"; }
hf_no_result() { fail_reason=$1; exit 2; }

# A process group can retain an ended, unreaped member in a container. kill -0 counts that
# zombie, so read state as well as group after the last ') ' of /proc/PID/stat's command name.
hf_group_runs() {
  local stat_file stat
  local -a fields
  for stat_file in /proc/[0-9]*/stat; do
    stat=''
    { IFS= read -r -d '' stat <"$stat_file"; } 2>/dev/null || :
    [ -n "$stat" ] || continue
    read -r -a fields <<<"${stat##*) }"
    [ "${fields[2]:-}" != "$1" ] || [ "${fields[0]}" = Z ] || return 0
  done
  return 1
}

hf_end_group() {
  local deadline=$((SECONDS + 120))
  while hf_group_runs "$step_pid" && [ "$SECONDS" -lt "$deadline" ]; do sleep 1; done
  if hf_group_runs "$step_pid"; then
    echo "$label: the group of step $step_name still runs after 120s; sending KILL" >&2
    kill -KILL -- "-$step_pid" 2>/dev/null || :
  fi
}

# One TERM lets Playwright drain its detached stacks; a second one cuts that stop short.
hf_stopped() {
  trap '' INT TERM HUP
  fail_reason="$2 stopped the run"
  if [ -n "$step_pid" ]; then
    kill -TERM -- "-$step_pid" 2>/dev/null || kill -TERM "$step_pid" 2>/dev/null || :
    hf_end_group
    wait "$step_pid" 2>/dev/null || :
    step_pid=''
  fi
  exit "$1"
}

hf_cleanup() {
  local status=$1
  trap - EXIT
  trap '' INT TERM HUP
  set +e
  if ! run_passed "$status"; then
    case "$status" in
      1) [ "$outcome" = assertion ] || status=2 ;;
      2 | 129 | 130 | 143) ;;
      *) status=2 ;;
    esac
    fail_reason=${fail_reason:-the run stopped before its end}
  fi
  if [ -n "$work" ]; then rm -rf -- "$work"; fi
  run_verdict "$status" \
    "$label: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "$label: FAIL after $((SECONDS - started))s: $fail_reason (evidence: $evidence)"
}
trap 'hf_cleanup "$?"' EXIT
trap 'hf_stopped 130 INT' INT
trap 'hf_stopped 143 TERM' TERM
trap 'hf_stopped 129 HUP' HUP

# Each step leads a session, so a trapped terminal signal reaches the driver alone, not both
# the driver and its child; wait is interruptible and the trap can bound the child's stop.
hf_step() {
  step_name=$1
  step_log=$evidence/logs/$1.log
  echo "== $1 in $2: ${*:3}"
  (cd -- "$2" && exec setsid "${@:3}") >"$step_log" 2>&1 </dev/null &
  step_pid=$!
  step_rc=0
  wait "$step_pid" || step_rc=$?
  hf_end_group
  step_pid=''
  tail -n 20 "$step_log" | cut -c1-400
  echo "== $1: exit $step_rc; log: $step_log"
}

hf_needed() {
  hf_step "$@"
  [ "$step_rc" -eq 0 ] || hf_no_result "the step $1 exited $step_rc; see $step_log"
}

caller_home=${HOME:-/nonexistent}
tmp=${TMPDIR:-/tmp}
pg_bin=/usr/lib/postgresql/18/bin
[ "$(id -u)" -ne 0 ] || hf_no_result 'run as a non-root user: initdb refuses root'
for tool in git go bun node jq tar setsid sha256sum; do
  command -v "$tool" >/dev/null || hf_no_result "$tool is not on PATH"
done
for tool in initdb pg_ctl; do
  [ -x "$pg_bin/$tool" ] || hf_no_result "$pg_bin/$tool is missing; use the CI browser image"
done
(cd / && HOME=/nonexistent go version) >/dev/null 2>&1 || hf_no_result 'Go must run without the caller HOME; use a binary, not a shim'
(cd / && HOME=/nonexistent bun --version) >/dev/null 2>&1 || hf_no_result 'Bun must run without the caller HOME; use a binary, not a shim'
pin=$(tr -d '[:space:]' <"$root/.bun-version")
[ "$(bun --version)" = "$pin" ] || hf_no_result "put the pinned Bun $pin on PATH"
go_cache=${GOCACHE:-$(cd / && go env GOCACHE)}
go_module_cache=${GOMODCACHE:-$(cd / && go env GOMODCACHE)}
bun_cache=${BUN_INSTALL_CACHE_DIR:-$caller_home/.bun/install/cache}
browsers=${PLAYWRIGHT_BROWSERS_PATH:-$caller_home/.cache/ms-playwright}

given=${DISPATCH_HTML_FIRST_LINE_EVIDENCE_DIR:-}
if [ -n "$given" ]; then
  mkdir -p -- "$given" || hf_no_result "cannot make evidence directory $given"
  [ -z "$(ls -A -- "$given")" ] || hf_no_result "evidence directory $given is not empty"
else
  given=$(mktemp -d "$tmp/dispatch-html-first-line-evidence.XXXXXXXX")
fi
evidence=$(cd -- "$given" && pwd -P)
mkdir -p "$evidence/logs" "$evidence/playwright"
summary=$evidence/summary.txt
work=$(mktemp -d "$tmp/dispatch-html-first-line.XXXXXXXX")
build=$work/build
web=$root/packages/dispatch

# No caller endpoint, database, identity or configuration reaches a step. Caches are retained
# by path, never by retaining the caller's HOME. The harness makes the database itself.
mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    PATH | TMPDIR | LANG | LANGUAGE | LC_* | TZ | TERM | USER | LOGNAME | SHELL | HOSTNAME | PWD | OLDPWD | SHLVL) ;;
    GOROOT | GOTOOLCHAIN | GOPROXY | GOSUMDB | GONOSUMDB | GOPRIVATE | GONOPROXY | GOINSECURE) ;;
    http_proxy | https_proxy | no_proxy | HTTP_PROXY | HTTPS_PROXY | NO_PROXY | SSL_CERT_FILE | SSL_CERT_DIR) ;;
    *) unset "$name" 2>/dev/null || true ;;
  esac
done
export HOME=$work/home GOCACHE=$go_cache GOMODCACHE=$go_module_cache
export BUN_INSTALL_CACHE_DIR=$bun_cache PLAYWRIGHT_BROWSERS_PATH=$browsers GIT_TERMINAL_PROMPT=0
mkdir -p "$HOME"
driver_commit=$(git -C "$root" rev-parse --verify 'HEAD^{commit}') || hf_no_result 'run from a git checkout owned by the user that runs the driver'
hf_say "driver commit: $driver_commit"
hf_say "tracked files changed since that commit: $(git -C "$root" status --porcelain --untracked-files=no | wc -l)"
hf_say "Dispatch commit to build: $commit"
hf_say "evidence: $evidence"
hf_needed build "$root" packages/envoy/scripts/build-dispatch-build.sh --commit "$commit" --out "$build"
[ "$(cat "$build/COMMIT")" = "$commit" ] || hf_no_result 'the build COMMIT is not the requested commit'
hf_say "built commit: $commit"
hf_say "envoy-dispatch SHA-256: $(sha256sum "$build/envoy-dispatch" | cut -d' ' -f1)"
hf_needed install "$root" bun install --frozen-lockfile --ignore-scripts
hf_needed contracts "$web" bun run build:contracts
cli=$(cd "$web" && node -p 'require.resolve("@playwright/test/cli")')
titles_json=$(cd "$web" && bun -e 'import { PRODUCTION_TITLES } from "./e2e/html-first-line-fixtures.ts"; process.stdout.write(JSON.stringify(PRODUCTION_TITLES));')
printf '%s\n' "$titles_json" > "$evidence/wanted-titles.json"
list_report=$evidence/playwright/list.json
run_report=$evidence/playwright/run.json
harness_env=(
  "DISPATCH_E2E_SERVER_BIN=$build/envoy-dispatch"
  "DISPATCH_E2E_SERVER_WEB_DIST=$build/web"
  "DISPATCH_E2E_PG_BIN=$pg_bin"
)
playwright=(node "$cli" test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0
  --grep 'through (Enter, )?the stored text and a reload$')
spec=e2e/html-first-line.e2e.ts
hf_needed list "$web" env "${harness_env[@]}" "PLAYWRIGHT_JSON_OUTPUT_FILE=$list_report" "${playwright[@]}" \
  --list --reporter=list,json "$spec"
[ -s "$list_report" ] || hf_no_result 'Playwright list wrote no JSON report'
listed=$(jq -c '[.suites[]? | recurse(.suites[]?) | .specs[]? | .title as $title | .tests[]? |
  {title: $title, project: .projectName}] | sort_by(.title)' "$list_report")
wanted=$(jq -c 'map({title: ., project: "chromium"}) | sort_by(.title)' "$evidence/wanted-titles.json")
[ "$listed" = "$wanted" ] || hf_no_result 'Playwright list did not select exactly the production titles, once each in Chromium'
hf_say "selected rows: $(jq length "$evidence/wanted-titles.json")"
hf_step run "$web" env "${harness_env[@]}" "PLAYWRIGHT_JSON_OUTPUT_FILE=$run_report" "${playwright[@]}" \
  --reporter=list,json --output "$evidence/playwright/output" "$spec"
run_rc=$step_rc
[ -s "$run_report" ] || hf_no_result "Playwright wrote no JSON report; exit $run_rc"

# An assertion is identified by both its phase and its own first error line. A timeout, a
# missing handle or a request error at the same phase is no negative control.
jq -e --argjson titles "$titles_json" '
def first_line: gsub("\u001b\\[[0-9;]*[A-Za-z]"; "") | split("\n") |
  map(select(test("\\S"))) | (.[0] // "") | sub("^Error: "; "");
def saved($save): ["the stored text after \($save)", "the engine'\''s reading of the stored text after \($save)",
  "Go'\''s readings of the stored text after \($save)", "the durable stored state after \($save)",
  "the description the database holds after \($save)", "the description sent by \($save)"];
def reloaded($reload): ["the editor after \($reload)", "Bravo under its item after \($reload)",
  "the tree after \($reload)"];
def kept($prefix): ["submitted", "stored-positions", "stored-tree", "stored-go", "stored-bytes",
  "stored-state", "reloaded-tree", "reloaded-bytes"] | map($prefix + .);
{
  "after Enter": ["the live tree after Enter", "Bravo under its item after Enter"],
  "stored read": saved("the save"),
  "after reload": reloaded("a reload"),
  "second save": (["the server takes the stored description whole", "the reloaded description is editable",
    "the edit changed the description"] + saved("the second save") + reloaded("a second reload")),
  "stored bytes": ["the stored bytes"]
} as $assertions |
[.suites[]? | recurse(.suites[]?) | .specs[]? | .title as $title | .tests[]? | . + {title: $title}] as $tests |
if (.errors | length) != 0 or ($tests | length) != ($titles | length) then
  error("the report holds outside errors or the wrong row count")
else $titles | map(. as $title |
  ($title | contains("through Enter,")) as $enter |
  ($title | startswith("a priority description ")) as $description |
  [$tests[] | select(.title == $title and .projectName == "chromium")] as $mine |
  if ($mine | length) != 1 or ($mine[0].results | length) != 1 then
    {title: $title, verdict: "harness", detail: "not one attempt in Chromium", attachments: []}
  else $mine[0].results[0] as $r |
    [$r.annotations[]? | select(.type == "html-first-line") | .description] as $phases |
    ($phases | last) as $phase |
    (($r.error.message // $r.errors[0].message // "") | first_line) as $first |
    [$r.attachments[]? | .name] as $names |
    ((if $enter then ["after Enter"] else [] end) + ["stored read", "after reload"] +
      (if $description then ["second save"] else [] end) + ["stored bytes"]) as $wanted_phases |
    (["builds", "input-tree", "input-bytes"] + kept("") +
      (if $enter then ["live-tree", "live-bytes"] else ["authored-tree"] end) +
      (if $description then ["description-tree-exact", "editable", "edited-tree", "edited-bytes"] + kept("edited-")
        else [] end)) as $required |
    {title: $title, phase: $phase, detail: $first, attachments: $r.attachments,
      key: ([$r.annotations[]? | select(.type == "html-first-line-key") | .description] | first),
      verdict: (if (["builds", "input-tree", "input-bytes"] - $names) != [] then "harness"
        elif $r.status == "passed" and $phases == $wanted_phases and ($required - $names) == [] then "pass"
        elif $r.status == "failed" and
          ((if $phase == null then [] else ($assertions[$phase] // []) end) | index($first)) != null then "assertion"
        else "harness" end)}
  end)
end' "$run_report" > "$evidence/results.json" || hf_no_result 'the Playwright report could not be judged'

hf_say '== rows'
rows=$(jq length "$evidence/results.json")
for ((row = 0; row < rows; row++)); do
  jq -r --argjson row "$row" '.[$row] |
    "\(.verdict): \(.title)\n  key: \(.key // "none")\n  phase: \(.phase // "setup"); \(.detail // "")"' \
    "$evidence/results.json" | tee -a "$summary"
  for attachment in stored-bytes reloaded-tree; do
    path=$(jq -r --argjson row "$row" --arg name "$attachment" \
      '[.[$row].attachments[]? | select(.name == $name) | .path // empty] | first // ""' "$evidence/results.json")
    if [ -n "$path" ] && [ -f "$path" ]; then
      hf_say "  $attachment ($path):"
      sed 's/^/   | /' -- "$path" | tee -a "$summary"
    fi
  done
done
harness=$(jq '[.[] | select(.verdict == "harness")] | length' "$evidence/results.json")
failed=$(jq '[.[] | select(.verdict == "assertion")] | length' "$evidence/results.json")
hf_say "Dispatch commit built: $commit"
hf_say "driver commit: $driver_commit"
[ "$harness" -eq 0 ] || hf_no_result 'a row failed outside a named assertion or did not retain all pass evidence'
[ "$run_rc" -le 128 ] || hf_no_result "Playwright ended on signal $((run_rc - 128))"
if [ "$failed" -ne 0 ]; then
  outcome=assertion
  fail_reason="$failed rows failed named assertions"
  others=$(jq -r '[.[] | select(.verdict == "assertion" and .phase != "stored read" and .phase != "after reload")
    | .phase] | unique | join(", ")' "$evidence/results.json")
  if [ -z "$others" ]; then
    hf_say 'negative-control phase: every failing row failed a stored read or a reload structural assertion'
  else
    hf_say "not the negative-control class: failures also at $others"
  fi
  exit 1
fi
[ "$run_rc" -eq 0 ] || hf_no_result "Playwright exited $run_rc but its report says all rows passed"
hf_say 'all production rows passed'
run_end
