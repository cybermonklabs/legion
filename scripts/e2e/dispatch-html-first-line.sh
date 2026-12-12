#!/usr/bin/env bash
# Repeats c-html-enter's key sequence against a local build of the Dispatch commit it is given:
# Enter before the inline HTML node </kbd> in a list item, in a document and in a priority's
# description, then the stored text and a reload. An after-merge check runs it from a checkout of
# the commit production serves, with that commit as its input. A run with a commit from before the
# fix is the negative control. The build, its database and its browser are the run's own, so no
# request and no write goes to production.
#
#   bash scripts/e2e/dispatch-html-first-line.sh --dispatch-commit <commit>
#
# <commit> is 40 lowercase hex characters, in the history of this checkout's HEAD.
# packages/envoy/scripts/build-dispatch-build.sh builds it into the run's work directory under
# TMPDIR, and refuses a commit that is not an ancestor of HEAD. The two rows run from this checkout,
# alone, in Chromium, with --workers=1 --retries=0, against that build's envoy-dispatch and web app
# (DISPATCH_E2E_SERVER_BIN, DISPATCH_E2E_SERVER_WEB_DIST) and the PostgreSQL 18 the browser harness
# starts itself (DISPATCH_E2E_PG_BIN). DISPATCH_HTML_FIRST_LINE_EVIDENCE_DIR, optional and empty,
# keeps each step's log, Playwright's reports and the rows' attachments; by default the run makes
# one under TMPDIR. The run keeps it and prints its path whatever the result.
#
# Run it in a container of the CI browser image, as a user other than root, with go, node, jq and
# the Bun that .bun-version pins on PATH. Every step runs with a HOME in the work directory, and
# without the caller's other variables but PATH, the locale, the Go and proxy settings and the
# caches it names by path, so no step reads a credential or an endpoint of the caller's.
#
# The steps, each in a session of its own, each with its output in logs/<step>.log:
#   build      build-dispatch-build.sh --commit <commit> --out <work>/build
#   install    bun install --frozen-lockfile --ignore-scripts in this checkout
#   contracts  bun run build:contracts in packages/dispatch: Playwright's config imports the
#              contracts' dist
#   list       Playwright's --list of the two rows, which must select exactly those two
#   run        the two rows, with Playwright's JSON report and their attachments kept
#
# The run reads each row's result from the JSON report: its status, the last `html-first-line`
# annotation the row pushed (its phase), its attachments, and the first line of its error, which
# names the assertion that failed. It prints the commit it built, its own commit, each row's
# result, and the stored text and the reloaded tree each row attached. It exits 0 when both rows
# passed; 1 when each row that did not pass failed a named assertion of the phase it reached after
# its Enter; 2 when an argument, a prerequisite, a step, the selection, the report or a row's
# failure is not such an assertion; 130, 143 or 129 when an INT, a TERM or a HUP stopped it.
# scripts/e2e/docs/dispatch-html-first-line.md says more.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd -P) || exit 2
root=$(cd "$here/../.." && pwd -P) || exit 2
started=$SECONDS
label='dispatch html first line e2e'
usage='usage: bash scripts/e2e/dispatch-html-first-line.sh --dispatch-commit <commit>'

# The two rows of packages/dispatch/e2e/html-first-line.e2e.ts, by their exact titles, and the
# --grep that selects them. The grep has no ^: Playwright matches it against the project, the
# file, the titles and the tags, joined by spaces.
titles=(
  'a document keeps Bravo under the </kbd> item through Enter, the stored text and a reload'
  'a priority description keeps Bravo under the </kbd> item through Enter, the stored text and a reload'
)
grep='a (document|priority description) keeps Bravo under the </kbd> item through Enter, the stored text and a reload$'
spec=e2e/html-first-line.e2e.ts

# refuse prints why the arguments are refused and exits 2, before the traps below exist.
refuse() {
  echo "$label: FAIL: $*" >&2
  exit 2
}

# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

commit=''
while [ $# -gt 0 ]; do
  case "$1" in
    -h | --help)
      cat <<EOF
$usage

The driver builds Dispatch at <commit> with packages/envoy/scripts/build-dispatch-build.sh.
It runs two rows of packages/dispatch/$spec from this checkout against that build, in Chromium.
Give <commit> as 40 lowercase hexadecimal characters.
<commit> must be in the history of the HEAD of this checkout.
DISPATCH_HTML_FIRST_LINE_EVIDENCE_DIR is optional. It names an empty directory for the evidence.
Exit 0: the two rows passed.
Exit 1: a row failed an assertion after its Enter.
Exit 2: the run gave no result. The output tells why.
scripts/e2e/docs/dispatch-html-first-line.md gives the prerequisites and the output.
EOF
      exit 0
      ;;
    --dispatch-commit)
      [ $# -ge 2 ] || refuse "--dispatch-commit needs a value. $usage"
      commit=$2
      shift 2
      ;;
    --dispatch-commit=*)
      commit=${1#*=}
      shift
      ;;
    *) refuse "the argument '$1' is not known. $usage" ;;
  esac
done
[ -n "$commit" ] || refuse "--dispatch-commit is necessary. $usage"
[[ "$commit" =~ ^[0-9a-f]{40}$ ]] ||
  refuse "--dispatch-commit is '$commit'. Give the commit as 40 lowercase hexadecimal characters. $usage"

# no_result, session_step, needed_step and fail_reason are names that no other script uses. The
# start scan of lib/start-settings.test.ts reads the variables and the function arguments of every
# script it reads as one namespace (scripts/e2e/docs/lib/source-scan.md, "The start scan"), so a
# name another script shares would bring that script's words into this run's steps and its last
# line.
evidence=''
summary=/dev/null
work=''
step_pid=''
step_name=''
step_log=''
step_rc=0
stop_seconds=120
fail_reason=''
outcome=''
final_status=2

# say prints its words on a line and keeps the line in summary.txt.
say() { printf '%s\n' "$*" | tee -a "$summary"; }

# shown FILE prints FILE's lines, each led by `   | `, and keeps them in summary.txt.
shown() { sed 's/^/   | /' -- "$1" | tee -a "$summary"; }

# last_line FILE prints FILE's last line that is not empty.
last_line() { awk 'NF { line = $0 } END { print line }' "$1"; }

# no_result REASON ends the run with exit 2, which cleanup prints with REASON: the run gives no
# result.
no_result() {
  fail_reason=$1
  exit 2
}

# group_runs PGID succeeds while a process of the process group PGID runs. It reads each
# /proc/PID/stat whole and past its last `) `, since the command name before it may hold both;
# the state and the group are the first and third fields after it. A zombie is not counted: a
# container's first process may leave an ended member unreaped, and kill -0 still answers for it.
group_runs() {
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

# end_group waits until no process of the running step's group runs, up to stop_seconds, then
# KILLs what still runs. The browser harness starts its stacks detached, in sessions of their own:
# they are not in the group, and the Playwright runner stops them when it ends.
end_group() {
  local deadline=$((SECONDS + stop_seconds))
  while group_runs "$step_pid" && [ "$SECONDS" -lt "$deadline" ]; do sleep 1; done
  if group_runs "$step_pid"; then
    echo "$label: a process of the step $step_name still ran ${stop_seconds}s after the step ended. The driver sends a KILL to the step's process group." >&2
    kill -KILL -- "-$step_pid" 2>/dev/null || :
  fi
}

# stopped STATUS SIGNAL is the trap of INT, TERM and HUP. It sends the running step one TERM, to
# the step's process group, waits up to stop_seconds for that group to end and KILLs what still
# runs (end_group), then reaps the step, and exits with STATUS, for which cleanup prints FAIL. The
# step leads its group, so a step that ignores the TERM is KILLed at the bound. One TERM is what
# the browser harness stops its stacks on: a
# second TERM during that stop makes it stop at once and leave them running. Right after the step
# starts, before setsid has made its group, the TERM goes to the step's subshell itself. The trap
# ignores the three signals from its start, so that a second Ctrl-C does not cut the stop short.
# A KILL ends the driver at once.
stopped() {
  trap '' INT TERM HUP
  fail_reason="$2 stopped the run"
  if [ -n "$step_pid" ]; then
    echo "$label: $2: the driver sends one TERM to the step $step_name. It waits up to ${stop_seconds}s for the step to stop." >&2
    kill -TERM -- "-$step_pid" 2>/dev/null || kill -TERM "$step_pid" 2>/dev/null || :
    end_group
    wait "$step_pid" 2>/dev/null || :
    step_pid=''
  fi
  exit "$1"
}

# cleanup is the EXIT trap. It removes the work directory, which holds the build and the run's
# HOME, keeps the evidence directory, and prints the last line through lib/run-verdict.sh. Only a
# failed assertion that report chose ends the run with exit 1: an exit 1 from a command that
# failed under set -e, and every status this run gives no meaning, becomes exit 2.
cleanup() {
  local status=$1
  trap - EXIT
  trap '' INT TERM HUP
  set +e
  if ! run_passed "$status"; then
    case "$status" in
      1)
        if [ "$outcome" != assertion ]; then
          fail_reason=${fail_reason:-a command of the driver failed}
          status=2
        fi
        ;;
      2 | 129 | 130 | 143) ;;
      0)
        fail_reason='the run stopped before its end'
        status=2
        ;;
      *)
        fail_reason=${fail_reason:-a command of the driver exited $status}
        status=2
        ;;
    esac
  fi
  if [ -n "$work" ]; then
    rm -rf -- "$work"
    [ ! -e "$work" ] || echo "$label: the work directory $work is still there. Remove it." >&2
  fi
  run_verdict "$status" \
    "$label: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "$label: FAIL after $((SECONDS - started))s: $fail_reason${evidence:+ (evidence: $evidence)}"
}
trap 'cleanup "$?"' EXIT
trap 'stopped 130 INT' INT
trap 'stopped 143 TERM' TERM
trap 'stopped 129 HUP' HUP

# session_step NAME DIR COMMAND... runs COMMAND in DIR, in a session of its own (setsid), with its
# output in logs/NAME.log, and sets step_rc to its exit. A Ctrl-C at the run's terminal then
# reaches the driver alone, and the step gets a signal only as stopped's one TERM. The step runs in
# the background and session_step waits for it, so that a trapped signal runs at once. A script
# runs without job control, so the subshell is no process group leader, and setsid makes it the
# leader of a new session without a fork: $! is the step's process group. session_step then prints
# the log's last lines.
session_step() {
  local from=$SECONDS
  step_name=$1
  step_log=$evidence/logs/$1.log
  echo "== $1"
  echo "   in $2: ${*:3}"
  (cd -- "$2" && exec setsid "${@:3}") >"$step_log" 2>&1 </dev/null &
  step_pid=$!
  step_rc=0
  wait "$step_pid" || step_rc=$?
  end_group
  step_pid=''
  tail -n 20 "$step_log" | cut -c1-400 | sed 's/^/   | /'
  echo "   $1: exit $step_rc in $((SECONDS - from))s. Its log is $step_log."
}

# needed_step runs a step that every later step needs: when it fails, the run ends with exit 2.
needed_step() {
  session_step "$@"
  [ "$step_rc" -eq 0 ] || no_result "the step $1 exited $step_rc: $(last_line "$step_log")"
}

# The prerequisites, and the caller's caches, read before the environment below is dropped. The
# caches hold builds, modules, packages and browsers, never a credential.
caller_home=${HOME:-/nonexistent}
tmp=${TMPDIR:-/tmp}
pg_bin=/usr/lib/postgresql/18/bin
[ "$(id -u)" -ne 0 ] ||
  no_result "run the driver as a user that is not root. The browser harness runs initdb, and initdb refuses root."
for tool in git go bun node jq tar setsid sha256sum; do
  command -v "$tool" >/dev/null || no_result "$tool is not on PATH. Put $tool on PATH."
done
for tool in initdb pg_ctl; do
  [ -x "$pg_bin/$tool" ] ||
    no_result "$pg_bin/$tool is missing. The browser harness starts PostgreSQL 18 from $pg_bin. The CI browser image installs it there."
done
# Every step runs with a HOME of the run's own, where a shim that reads its versions from the
# caller's HOME (mise's, say) finds none.
(cd / && HOME=/nonexistent go version) >/dev/null 2>&1 ||
  no_result "go does not run without the caller's HOME. Put the go binary on PATH, not a shim."
(cd / && HOME=/nonexistent bun --version) >/dev/null 2>&1 ||
  no_result "bun does not run without the caller's HOME. Put the bun binary on PATH, not a shim."
git -C "$root" rev-parse --git-dir >/dev/null 2>&1 ||
  no_result "$root is not a git checkout. Run the driver from a clone of this repository."
pin=$(tr -d '[:space:]' <"$root/.bun-version") || no_result "the driver cannot read $root/.bun-version."
bun_version=$(bun --version)
[ "$bun_version" = "$pin" ] || no_result "bun is $bun_version, and .bun-version pins $pin. Put bun $pin on PATH."
go_cache=${GOCACHE:-$(cd / && go env GOCACHE)}
go_module_cache=${GOMODCACHE:-$(cd / && go env GOMODCACHE)}
bun_cache=${BUN_INSTALL_CACHE_DIR:-$caller_home/.bun/install/cache}
browsers=${PLAYWRIGHT_BROWSERS_PATH:-$caller_home/.cache/ms-playwright}

given=${DISPATCH_HTML_FIRST_LINE_EVIDENCE_DIR:-}
if [ -n "$given" ]; then
  mkdir -p -- "$given" 2>/dev/null ||
    no_result "the driver cannot make DISPATCH_HTML_FIRST_LINE_EVIDENCE_DIR=$given."
  [ -z "$(ls -A -- "$given")" ] ||
    no_result "DISPATCH_HTML_FIRST_LINE_EVIDENCE_DIR=$given holds files. Give an empty directory."
else
  given=$(mktemp -d "$tmp/dispatch-html-first-line-evidence.XXXXXXXX") ||
    no_result "the driver cannot make a directory under $tmp for the evidence."
fi
evidence=$(cd -- "$given" && pwd -P)
mkdir -p "$evidence/logs" "$evidence/playwright"
summary=$evidence/summary.txt
list_report=$evidence/playwright/list.json
run_report=$evidence/playwright/run.json

# The work directory holds the build and the run's HOME. cleanup removes it.
work=$(mktemp -d "$tmp/dispatch-html-first-line.XXXXXXXX") ||
  no_result "the driver cannot make a directory under $tmp for the build."
build=$work/build
web=$root/packages/dispatch

# The run's own environment, which every step inherits: every variable the shell inherited goes
# but these, so no step reads DATABASE_URL, a DISPATCH_*, ENVOY_* or PG* setting, or a credential
# of the caller's. The browser harness then starts a PostgreSQL of its own.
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

driver_commit=$(git -C "$root" rev-parse --verify -q 'HEAD^{commit}') ||
  no_result "git cannot read the HEAD of $root with the run's own HOME. Give a checkout that belongs to the user that runs the driver."
changed=$(git -C "$root" status --porcelain --untracked-files=no | wc -l)
echo "== driver"
say "driver commit: $driver_commit (HEAD of $root)"
say "tracked files changed since the driver commit: $changed"
say "Dispatch commit to build: $commit"
say "evidence: $evidence"

# The build of the Dispatch commit. The helper's own refusals (a commit that is not an ancestor of
# HEAD, one older than its oldest release, a clone without that release's tag) end the run before
# it builds anything. The helper runs by its own path, under its #!/usr/bin/env bash line: the
# start scan refuses session_step's command word ("${@:3}") once any step's words name a shell.
needed_step build "$root" packages/envoy/scripts/build-dispatch-build.sh --commit "$commit" --out "$build"
[ "$(cat "$build/COMMIT" 2>/dev/null)" = "$commit" ] || no_result "$build/COMMIT does not name $commit"
say "built: $commit into $build"
say "envoy-dispatch sha256: $(sha256sum "$build/envoy-dispatch" | cut -d' ' -f1)"

# The rows run from this checkout: its packages, and the contracts' dist, which Playwright's config
# imports before any hook runs.
needed_step install "$root" bun install --frozen-lockfile --ignore-scripts
needed_step contracts "$web" bun run build:contracts
# Playwright's CLI runs under node and not bunx: bunx forwards each TERM it gets to its child, and
# the browser harness takes a second TERM during its stop as stop now.
cli=$(cd "$web" && node -p 'require.resolve("@playwright/test/cli")' 2>/dev/null) ||
  no_result "node finds no @playwright/test/cli from packages/dispatch after the install step"
harness_env=(
  "DISPATCH_E2E_SERVER_BIN=$build/envoy-dispatch"
  "DISPATCH_E2E_SERVER_WEB_DIST=$build/web"
  "DISPATCH_E2E_PG_BIN=$pg_bin"
)
playwright=(node "$cli" test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --grep "$grep")

# The list and the run select the same rows: the list must select exactly the two titles.
needed_step list "$web" env "${harness_env[@]}" "PLAYWRIGHT_JSON_OUTPUT_FILE=$list_report" "${playwright[@]}" \
  --list --reporter=list,json "$spec"
[ -s "$list_report" ] || no_result "Playwright's list wrote no JSON report to $list_report"
wanted=$(printf 'chromium\t%s\n' "${titles[@]}" | LC_ALL=C sort)
listed=$(jq -r '.suites[]? | recurse(.suites[]?) | .specs[]? | .title as $title | .tests[]? |
  "\(.projectName)\t\($title)"' "$list_report" | LC_ALL=C sort) ||
  no_result "jq cannot read $list_report"
echo "== selected rows"
[ -z "$listed" ] || printf '%s\n' "$listed" | sed 's/^/   /' | tee -a "$summary"
[ "$listed" = "$wanted" ] ||
  no_result "Playwright's list does not select exactly the two rows the driver names, each once in the chromium project"

session_step run "$web" env "${harness_env[@]}" "PLAYWRIGHT_JSON_OUTPUT_FILE=$run_report" "${playwright[@]}" \
  --reporter=list,json --output "$evidence/playwright/output" "$spec"
run_rc=$step_rc

titles_json=$(jq -nc '$ARGS.positional' --args "${titles[@]}")
# judge_report reads Playwright's JSON report and prints a line for each of the two rows, its
# fields separated by tabs: the verdict (pass, assertion or harness), the title, what the row did,
# and the paths of its stored-bytes and reloaded-tree attachments, `-` for none. Each row pushes an
# `html-first-line` annotation as it enters a phase, the first one after its seed and caret
# checks: the last names the phase a failure belongs to, and none means its setup failed. A
# failure is an assertion only when the first line of its error is the message of an assertion
# the row makes in that phase. Keep jq's program literal for the start scan, with each apostrophe
# written '\'' as in the other single-quoted jq programs.
judge_report() {
  jq -r --argjson titles "$titles_json" 'def plain: gsub("\u001b\\[[0-9;]*[A-Za-z]"; "");
def first_line: plain | split("\n") | map(select(test("\\S"))) | (.[0] // "") | sub("^Error: "; "");
def kept($name): [.attachments[]? | select(.name == $name) | .path // empty] | (.[0] // "-");
["after Enter", "stored read", "Bravo after reload", "stored bytes"] as $phases
| {
    "after Enter": ["the live tree after Enter is the golden'\''s", "the list items after Enter",
      "Bravo under the </kbd> item after Enter"],
    "stored read": ["the stored spec after Enter", "the stored description after Enter",
      "the engine'\''s reading of the stored text"],
    "Bravo after reload": ["the list items after a reload", "Bravo under the </kbd> item after a reload",
      "the tree after a reload"],
    "stored bytes": ["the stored spec'\''s bytes", "the stored description'\''s bytes"]
  } as $assertions
| {
    "after Enter": "the editor'\''s own tree after Enter is not the golden'\''s",
    "stored read": "the stored text does not read back as the tree after Enter",
    "Bravo after reload": "the reloaded editor does not hold Bravo under the </kbd> item, or holds another tree",
    "stored bytes": "the stored bytes are not the golden'\''s, after the tree held through the reload"
  } as $means
| ["input-tree", "input-bytes", "live-tree", "live-bytes", "stored-bytes", "stored-tree",
    "reloaded-tree", "reloaded-bytes"] as $kept
| [.suites[]? | recurse(.suites[]?) | .specs[]? | .title as $title | .tests[]? | . + {title: $title}]
  as $tests
| $titles[] as $want
| [$tests[] | select(.title == $want and .projectName == "chromium")] as $mine
| if ($mine | length) != 1 then
    ["harness", $want, "the report holds \($mine | length) results of this row in the chromium project, not 1", "-", "-"]
  elif ($mine[0].results | length) != 1 then
    ["harness", $want, "the row ran \($mine[0].results | length) times, not once", "-", "-"]
  else
    $mine[0].results[0] as $r
    | [$r.annotations[]? | select(.type == "html-first-line") | .description] as $marks
    | [$r.attachments[]? | .name] as $names
    | ($marks | last) as $phase
    | (($r.error.message // $r.errors[0].message // "") | first_line) as $first
    | (($names | index("input-tree")) != null and ($names | index("input-bytes")) != null
        and (($names | index("live-tree")) == null
          or ($names | index("input-bytes")) < ($names | index("live-tree")))) as $seeded
    | if $r.status == "passed" then
        if $marks == $phases and $seeded and ($kept - $names) == [] then
          ["pass", $want, "passed every phase: \($phases | join(", "))"]
        else
          ["harness", $want, "passed, but it marked the phases [\($marks | join(", "))] and lacks the attachments [\(($kept - $names) | join(", "))]: it did not make every check"]
        end
      elif $r.status != "failed" then
        ["harness", $want, "\($r.status // "no status") \(if $phase == null then "before its Enter" else "at \($phase)" end): \($first)"]
      elif $phase == null then
        ["harness", $want, "failed before its Enter, in its setup: \($first)"]
      elif ($seeded | not) then
        ["harness", $want, "failed at \($phase), but it kept no input-tree and input-bytes before its live tree: its seed and caret checks did not come first"]
      elif (($assertions[$phase] // []) | index($first)) != null then
        ["assertion", $want, "failed at \($phase): \($first). This means \($means[$phase])"]
      else
        ["harness", $want, "failed at \($phase) on no assertion of that phase: \($first)"]
      end
    | . + [($r | kept("stored-bytes")), ($r | kept("reloaded-tree"))]
  end
| map(gsub("[\t\n]"; " ")) | join("\t")' "$run_report"
}

# report prints each row's result, its stored text and its reloaded tree, from Playwright's JSON
# report and not from its exit alone, and sets final_status: 0 when both rows passed; 1 when every
# row that did not pass failed an assertion after its Enter; 2 when a row, or the run outside the
# rows, failed any other way, or the report does not hold the two rows.
report() {
  local verdict title detail stored reloaded errors count rows=0 harness=0 failed=0
  [ -s "$run_report" ] || no_result "Playwright wrote no JSON report to $run_report, and exited $run_rc"
  jq -e . "$run_report" >/dev/null 2>&1 || no_result "$run_report is no JSON report, and Playwright exited $run_rc"
  echo "== rows"
  errors=$(jq '[.errors[]?] | length' "$run_report")
  if [ "$errors" -ne 0 ]; then
    say "Playwright's errors outside the rows, such as a global setup's: $errors"
    jq -r '.errors[]? | (.message // .value // "") | gsub("\u001b\\[[0-9;]*[A-Za-z]"; "") |
      split("\n") | map(select(test("\\S"))) | .[0] // ""' "$run_report" | sed 's/^/   | /' | tee -a "$summary"
    harness=1
  fi
  count=$(jq '[.suites[]? | recurse(.suites[]?) | .specs[]? | .tests[]?] | length' "$run_report")
  if [ "$count" -ne "${#titles[@]}" ]; then
    say "the report holds $count rows, not ${#titles[@]}"
    harness=1
  fi
  while IFS=$'\t' read -r verdict title detail stored reloaded; do
    rows=$((rows + 1))
    say "row $rows: $title"
    say "   $verdict: $detail"
    if [ "$stored" != - ] && [ -f "$stored" ]; then
      say "   stored bytes ($stored):"
      shown "$stored"
    fi
    if [ "$reloaded" != - ] && [ -f "$reloaded" ]; then
      say "   reloaded tree ($reloaded):"
      shown "$reloaded"
    else
      say "   reloaded tree: none, since the row stopped before its reload"
    fi
    case "$verdict" in
      pass) ;;
      assertion) failed=1 ;;
      *) harness=1 ;;
    esac
  done < <(judge_report)
  if [ "$rows" -ne "${#titles[@]}" ]; then
    say "the driver read $rows rows of the report, not ${#titles[@]}"
    harness=1
  fi
  if [ "$run_rc" -gt 128 ]; then
    say "Playwright ended on signal $((run_rc - 128))"
    harness=1
  elif [ "$harness" -eq 0 ] && [ "$failed" -eq 0 ] && [ "$run_rc" -ne 0 ]; then
    say "Playwright exited $run_rc, but its report counts both rows passed"
    harness=1
  fi
  echo "== result"
  say "Dispatch commit built: $commit"
  say "driver commit: $driver_commit"
  if [ "$harness" -ne 0 ]; then
    fail_reason='a row, or the run outside the rows, failed in a way that is no assertion after Enter, so the run gives no result'
    final_status=2
  elif [ "$failed" -ne 0 ]; then
    outcome=assertion
    fail_reason='a row failed an assertion after its Enter'
    final_status=1
  else
    say "both rows passed"
    final_status=0
  fi
}

report
[ "$final_status" -eq 0 ] || exit "$final_status"
run_end
