#!/usr/bin/env bash
# The current role resources under tmux, read from each launch's first model request.
# The five repository cases cover plain files, overlay, replace, absent files and this
# repository's own role files. Controller reads include its repository's skill references.
# The implementer runs Claude Code; other roles run Oh My Pi on a private tmux server.
# The driver's stand-ins record model requests and serve the scratch repository's Git objects.
# Each launch's immutable profile row and operator/state answers name rebuilt.
# The driver is packages/daemon/internal/daemon/role_profile_live_test.go (-tags e2e).
# lib/live-daemon-proof.sh requires its own --- PASS line.
#
# Run it from a checkout in a Legion issue pod, or a devbox, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/role-profile-tmux.sh [--control <control>]
# on an amd64 (x86_64) Linux host with go, git, jj 0.38 or later, bun, npm, jq, awk, tar, python3
# and tmux (built under TMPDIR by lib/build-tmux.sh where none is on PATH). No model route and no
# secret: every model is the stand-in.
# - LEGION_OMP_PATH (default the worker image's /opt/omp/bin/omp) is the Oh My Pi every pane runs.
#   Where that path is a shell script with an executable <path>.real beside it, as a deployment's
#   session wrapper is, the run uses <path>.real: the driver checks the native files Oh My Pi
#   embeds in its binary, and a wrapper embeds none.
# - LEGION_E2E_CLAUDE_CODE_PIN (default the worker image's /opt/legion/claude-code) holds the
#   package.json and package-lock.json pinning @anthropic-ai/claude-code, which the run installs
#   under TMPDIR with `npm ci`; LEGION_E2E_CLAUDE_MODEL (default claude-sonnet-4-5) is the model id
#   its settings name, which the stand-in answers as any other.
# - LEGION_E2E_REPOSITORY (default octocat/Hello-World) is the issues' repository, whose default
#   branch and head `git ls-remote` reads.
# - LEGION_E2E_NATS_BIN names a nats-server; with none, lib/live-daemon-proof.sh builds the
#   pinned one.
# - ROLE_PROFILE_TMUX_EVIDENCE_DIR (default a fresh directory under TMPDIR, kept and printed) keeps
#   transcripts, build logs, captured requests, each leg's daemon log, scratch repository copies
#   and report.json. The README describes each behavior and its negative control.
# Every scratch directory is under TMPDIR and removed on exit. The sweep kills processes
# carrying LEGION_E2E_RUN, including a tmux server left by a timed-out driver.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
test_name=TestEveryRoleSendsTheFirstRequestItsRoleProfileSelectsLive

controls='hidden-skill skill-without-reference legion-role-file-omitted legion-tester-launch-omitted wrong-composition unread-role-file role-file-first guidance-in-generic-prompt precedence-reversed replace-keeps-role-text replace-drops-the-shared-parts replace-drops-the-architect-operations-part overlay-differs unread-controller-skills unfiltered-community-skills'
control=''
expected_failure=''
while [ $# -gt 0 ]; do
  case $1 in
    --control)
      [ $# -ge 2 ] || { echo "--control names one of: $controls" >&2; exit 2; }
      control=$2
      shift 2
      ;;
    *)
      echo "unknown argument '$1'; the script takes --control <control> alone, one of: $controls" >&2
      exit 2
      ;;
  esac
done
case $control in
  '') ;;
  hidden-skill) expected_failure=rebuilt-the-reviewer-loads-the-structure-audit-through-its-own-tool ;;
  unfiltered-community-skills) expected_failure=rebuilt-each-role-lists-its-selected-skills ;;
  wrong-composition) expected_failure=rebuilt-each-prompt-is-the-selected-composition ;;
  unread-role-file | role-file-first) expected_failure=rebuilt-each-role-holds-its-repository-role-file ;;
  guidance-in-generic-prompt) expected_failure=repository-layer-generic-has-no-fixture-guidance ;;
  precedence-reversed) expected_failure=rebuilt-each-repository-role-file-follows-the-precedence-line ;;
  replace-keeps-role-text | replace-drops-the-shared-parts | replace-drops-the-architect-operations-part)
    expected_failure=rebuilt-replace-each-role-holds-its-file-in-place-of-legions-role-text
    ;;
  overlay-differs) expected_failure=rebuilt-overlay-each-launch-is-the-launch-with-no-front-matter ;;
  unread-controller-skills | skill-without-reference)
    expected_failure=rebuilt-the-controller-is-offered-its-default-repositorys-skills-and-reads-each-reference
    ;;
  legion-role-file-omitted)
    expected_failure=rebuilt-legion-role-files-each-prompt-is-the-selected-composition
    ;;
  legion-tester-launch-omitted)
    expected_failure=rebuilt-legion-role-files-covers-every-launch
    ;;
  *)
    echo "--control names one of: $controls; not '$control'" >&2
    exit 2
    ;;
esac

# lib/live-daemon-proof.sh holds the run the driver gets (live_daemon_proof), which this script
# calls in a subshell of its own, and the helpers its checks share.
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
# shellcheck source-path=SCRIPTDIR source=lib/repository-head.sh
. "$root/scripts/e2e/lib/repository-head.sh"
# lib/role-profile-controls.sh holds the change of each control whose driver is built from a
# scratch copy of the checkout (control_mutation) and that driver's build (build_control_driver),
# which scripts/e2e/docs/role-profile-tmux.md's bundle recipe runs too.
# shellcheck source-path=SCRIPTDIR source=lib/role-profile-controls.sh
. "$root/scripts/e2e/lib/role-profile-controls.sh"
# shellcheck source-path=SCRIPTDIR source=lib/host-tools.sh
. "$root/scripts/e2e/lib/host-tools.sh"

evidence=${ROLE_PROFILE_TMUX_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-role-profile-tmux-evidence.XXXXXXXX")}
mkdir -p "$evidence/logs"
prep=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-role-profile-tmux.$$.XXXXXXXX")
run_started=$SECONDS
# The transcript's tee starts before the run's mark is exported, so the sweep below leaves it be.
transcript_to "$evidence/run.log"
export LEGION_E2E_RUN=$prep

# sweep_marked kills every process whose environment carries the run's mark: the driver passes it
# to the daemon's environment, so a tmux server and its panes that a driver ended by its deadline
# left behind carry it too.
sweep_marked() {
  local proc
  for proc in /proc/[0-9]*; do
    [ "${proc#/proc/}" != "$$" ] || continue
    grep -qzxF -- "LEGION_E2E_RUN=$prep" "$proc/environ" 2>/dev/null || continue
    kill -KILL "${proc#/proc/}" 2>/dev/null || true
  done
}

finish() {
  local status=$?
  sweep_marked
  rm -rf "$prep"
  run_verdict "$status" \
    "role profile tmux e2e: PASS in $((SECONDS - run_started))s (evidence: $evidence)" \
    "role profile tmux e2e: FAIL at $check after $((SECONDS - run_started))s (evidence: $evidence)"
}
trap finish EXIT

begin prerequisites
[ "$(uname -m)" = x86_64 ] || fail "the proof runs on amd64 (x86_64) only, since the Claude Code it installs is linux-x64; this host is $(uname -m)"
prebuilt=${LIVE_RIG_PREBUILT:-}
prebuilt_driver=driver
if control_mutation "$control"; then
  prebuilt_driver=driver-$control
fi
if [ -n "$prebuilt" ]; then
  for name in envoy-listener fixturebuckets legion "$prebuilt_driver"; do
    [ -s "$prebuilt/$name" ] || refuse "LIVE_RIG_PREBUILT names $prebuilt, which holds no $name"
  done
fi
if ! command -v tmux >/dev/null; then
  note "no tmux on PATH; building one (scripts/e2e/lib/build-tmux.sh), which takes about nine minutes the first time"
  tmux_bin=$(bash "$root/scripts/e2e/lib/build-tmux.sh") ||
    fail "tmux could not be built: scripts/e2e/lib/build-tmux.sh named its own failure above"
  PATH="$tmux_bin:$PATH"
  export PATH
fi
for tool in awk bun git go jq npm python3 tar tmux; do
  command -v "$tool" >/dev/null || fail "$tool is required and is not on PATH"
done
# The driver's daemons and their panes run under a HOME of the driver's own, and each daemon runs
# the first tmux on the PATH it inherits from here, as a Claude Code pane's hooks run bun; so the
# real tmux and bun go first on that PATH, each by its own path (lib/host-tools.sh).
host_bin=$(host_tools "$prep/host-bin" tmux bun) || fail "tmux or bun has no path of its own; host_tool said why above"
PATH=$host_bin:$PATH
export PATH
check_jj
require_test_pg_dsn
LEGION_OMP_PATH=${LEGION_OMP_PATH:-/opt/omp/bin/omp}
[ -x "$LEGION_OMP_PATH" ] || fail "LEGION_OMP_PATH names $LEGION_OMP_PATH, which is not an executable file"
if [ "$(head -c 2 "$LEGION_OMP_PATH")" = '#!' ] && [ -x "$LEGION_OMP_PATH.real" ]; then
  note "LEGION_OMP_PATH names the wrapper $LEGION_OMP_PATH; the run uses the binary beside it, $LEGION_OMP_PATH.real"
  LEGION_OMP_PATH=$LEGION_OMP_PATH.real
fi
export LEGION_OMP_PATH
claude_pin=${LEGION_E2E_CLAUDE_CODE_PIN:-/opt/legion/claude-code}
{ [ -r "$claude_pin/package.json" ] && [ -r "$claude_pin/package-lock.json" ]; } ||
  fail "LEGION_E2E_CLAUDE_CODE_PIN names $claude_pin, which holds no package.json and package-lock.json pinning @anthropic-ai/claude-code"
claude_version=$(jq -er '.dependencies["@anthropic-ai/claude-code"]' "$claude_pin/package.json") ||
  fail "$claude_pin/package.json pins no @anthropic-ai/claude-code"
note "tmux $(tmux -V | awk '{print $2}'), Oh My Pi $LEGION_OMP_PATH, Claude Code $claude_version from $claude_pin, store LEGION_TEST_PG_DSN (set; not printed)"
note "negative control: ${control:-none}; work $prep; evidence $evidence; uid $(id -u)"
pass

begin repository
repository=${LEGION_E2E_REPOSITORY:-octocat/Hello-World}
[[ $repository =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || refuse "LEGION_E2E_REPOSITORY is '$repository'; it names <owner>/<repo>"
repository_head "$repository"
export LEGION_E2E_REPOSITORY=$repository LEGION_E2E_DEFAULT_BRANCH=$default_branch LEGION_E2E_REVIEW_HEAD=$review_head
note "the issues' repository $repository, default branch $default_branch at $review_head"
pass

begin build
(cd "$root" && bun install --frozen-lockfile) >"$evidence/logs/bun-install.log" 2>&1 ||
  fail "bun install failed; see $evidence/logs/bun-install.log"
if [ "$control" = unfiltered-community-skills ]; then
  mkdir "$prep/plugin-control-tree"
  copy_control_plugin_tree "$root" "$prep/plugin-control-tree" "$control"
  export LEGION_E2E_ROLE_PROFILE_PLUGIN_TREE=$prep/plugin-control-tree
fi
export LEGION_E2E_REPO_ROOT=$root
mkdir -p "$prep/bin" "$prep/claude-code" "$prep/npm-cache"
if [ -n "$prebuilt" ]; then
  cp "$prebuilt/envoy-listener" "$prep/bin/envoy-listener" && chmod 0755 "$prep/bin/envoy-listener" ||
    fail "could not take the prebuilt checkout listener from $prebuilt"
  cp "$prebuilt/fixturebuckets" "$prep/bin/fixturebuckets" && chmod 0755 "$prep/bin/fixturebuckets" ||
    fail "could not take the prebuilt fixturebuckets from $prebuilt"
  cp "$prebuilt/legion" "$prep/bin/legion" && chmod 0755 "$prep/bin/legion" ||
    fail "could not take the prebuilt legion from $prebuilt"
  export LEGION_E2E_LEGION_BINARY=$prep/bin/legion LEGION_E2E_CHECKOUT_ROOT=$root
  note "took this checkout's listener, fixturebuckets and legion from $prebuilt"
else
  go -C "$root/packages/envoy" build -o "$prep/bin/envoy-listener" ./cmd/listener || fail "./cmd/listener did not build"
  go -C "$root/packages/envoy" build -o "$prep/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets ||
    fail "./internal/testnats/cmd/fixturebuckets did not build"
fi
export LEGION_E2E_LISTENER_BIN=$prep/bin/envoy-listener
export LEGION_E2E_PREBUILT_ENVOY=$prep/bin
# The claude-envoy plugins a Claude Code pane loads, built from this checkout outside it: a pull
# request's tree carries no fresh dist/ or legion/.
bun "$root/packages/claude-envoy/scripts/build.ts" --out "$prep/claude-envoy" >"$evidence/logs/build-claude-envoy.log" 2>&1 ||
  fail "packages/claude-envoy did not build; see $evidence/logs/build-claude-envoy.log"
export LEGION_E2E_CLAUDE_PLUGIN_DIR=$prep/claude-envoy
# Claude Code itself: the pinned release, installed from the pin with `npm ci` into the run's own
# directory, as a pod's launch installs it, held to the pinned version.
cp "$claude_pin/package.json" "$claude_pin/package-lock.json" "$prep/claude-code/" || fail "could not copy the Claude Code pin out of $claude_pin"
(cd "$prep/claude-code" && npm ci --ignore-scripts --omit=dev --no-audit --no-fund --cache "$prep/npm-cache") \
  >"$evidence/logs/npm-claude-code.log" 2>&1 ||
  fail "installing the Claude Code $claude_version that $claude_pin pins failed; see $evidence/logs/npm-claude-code.log"
claude_bin=$prep/claude-code/node_modules/@anthropic-ai/claude-code-linux-x64/claude
[ -x "$claude_bin" ] || fail "the install left no executable at $claude_bin"
installed=$("$claude_bin" --version) || fail "the installed Claude Code does not run"
[ "${installed%% *}" = "$claude_version" ] || fail "the installed Claude Code prints --version '$installed'; $claude_pin pins $claude_version"
export LEGION_E2E_CLAUDE_PATH=$claude_bin
export LEGION_E2E_BUN_PATH=${LEGION_E2E_BUN_PATH:-$host_bin/bun}
export LEGION_E2E_CLAUDE_MODEL=${LEGION_E2E_CLAUDE_MODEL:-claude-sonnet-4-5}
note "this checkout's listener and claude-envoy; Claude Code $installed, model $LEGION_E2E_CLAUDE_MODEL; bun $LEGION_E2E_BUN_PATH"
pass

begin driver
driver=$prep/role-profile.test
if [ -n "$prebuilt" ]; then
  cp "$prebuilt/$prebuilt_driver" "$driver" && chmod 0755 "$driver" ||
    fail "could not take the prebuilt $prebuilt_driver from $prebuilt"
  note "took $prebuilt_driver from $prebuilt"
elif control_mutation "$control"; then
  mkdir "$prep/mutated"
  copy_control_tree "$root" "$prep/mutated"
  build_control_driver "$root" "$prep/mutated" "$control" "$driver"
else
  build_daemon_driver "$driver" || fail "the driver did not build"
fi
note "using $(basename "$driver") with -tags e2e"
pass

begin proof
export LEGION_E2E_ROLE_RUNTIME=tmux
[ -z "$control" ] || export LEGION_E2E_ROLE_PROFILE_CONTROL=$control
# The driver's run is lib/live-daemon-proof.sh's, in a subshell of its own with its own exit trap,
# whose status and proof.log this check reads afterwards: under a negative control the run must
# fail, and at that control's own check.
set +e
(
  set -e
  live_daemon_proof "role profile tmux driver" role-profile-tmux "$test_name" "$evidence" 150m "$driver"
)
status=$?
set -e
if [ -z "$control" ]; then
  [ "$status" -eq 0 ] || fail "the driver's run failed (status $status); every FAIL line is in $evidence/proof.log"
  note "every check of the driver held; report.json, each request and each leg's daemon log are in $evidence"
else
  failed=$(grep -o '^FAIL [^:]*' "$evidence/proof.log" 2>/dev/null | cut -c6- | tr '\n' ' ' || true)
  [ "$status" -ne 0 ] || fail "the negative control $control passed; it must fail $expected_failure"
  grep -q "^FAIL $expected_failure: " "$evidence/proof.log" ||
    fail "the negative control $control did not fail $expected_failure; the checks that failed: ${failed:-none}"
  if [ "$control" = replace-drops-the-architect-operations-part ] || [ "$control" = legion-tester-launch-omitted ]; then
    [ "$failed" = "$expected_failure " ] ||
      fail "the negative control $control also failed another check: $failed"
    grep -Fq 'ok a-session-with-pi-legion-removed-offers-no-canonical-agent ' "$evidence/proof.log" ||
      fail "the negative control $control did not reach the last check"
  fi
  if [ "$control" = guidance-in-generic-prompt ]; then
    grep -q '^ok repository-layer-overlay-keeps-fixture ' "$evidence/proof.log" &&
      jq -e '.overlayFixturePresent and .noFilesOccurrences == 1 and .overlayOutsideFixtureOccurrences == 1' \
        "$evidence/repository-layer.json" >/dev/null ||
      fail "the control did not preserve the overlay fixture alongside the leaked marker"
  fi
  note "the negative control $control fails $expected_failure, as it must; every check that failed: $failed"
fi
pass
run_end
