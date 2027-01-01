#!/usr/bin/env bash


set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
test_name=TestEveryRoleSendsTheFirstRequestItsRoleProfileSelectsLive
typed_test_name=TestRepositoryRolesSendTheirTypedPartsInTheFirstRequestLive

controls='hidden-skill skill-without-reference legion-role-file-omitted legion-tester-launch-omitted wrong-composition unread-role-file role-file-first precedence-reversed guidance-in-generic-prompt replace-keeps-role-text replace-drops-the-shared-parts replace-drops-the-architect-operations-part overlay-differs unread-controller-skills unfiltered-community-skills typed-part-omitted'
control=''
expected_failure=''
while [ $# -gt 0 ]; do
  case $1 in
    --control)
      [ $# -ge 2 ] || { echo "--control names one of: $controls" >&2; exit 2; }
      control=$2
      shift 2
      ;;
    --typed-repository-roles)
      test_name=$typed_test_name
      shift
      ;;
    *)
      echo "unknown argument '$1'; use --typed-repository-roles or --control <control>, one of: $controls" >&2
      exit 2
      ;;
  esac
done
case $control in
  '' | precedence-reversed) ;;
  hidden-skill) expected_failure=rebuilt-the-reviewer-loads-the-structure-audit-through-its-own-tool ;;
  unfiltered-community-skills) expected_failure=rebuilt-each-role-lists-its-selected-skills ;;
  wrong-composition) expected_failure=rebuilt-each-prompt-is-the-selected-composition ;;
  unread-role-file | role-file-first) expected_failure=rebuilt-each-role-holds-its-repository-role-file ;;
  guidance-in-generic-prompt) expected_failure=repository-layer-generic-has-no-fixture-guidance ;;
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
  typed-part-omitted)
    test_name=$typed_test_name
    ;;
  *)
    echo "--control names one of: $controls; not '$control'" >&2
    exit 2
    ;;
esac
if [ "$test_name" = "$typed_test_name" ] && [ -n "$control" ] && [ "$control" != typed-part-omitted ]; then
  echo "--typed-repository-roles only supports the typed-part-omitted control" >&2
  exit 2
fi

# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
# shellcheck source-path=SCRIPTDIR source=lib/repository-head.sh
. "$root/scripts/e2e/lib/repository-head.sh"
# shellcheck source-path=SCRIPTDIR source=lib/role-profile-controls.sh
. "$root/scripts/e2e/lib/role-profile-controls.sh"
# shellcheck source-path=SCRIPTDIR source=lib/host-tools.sh
. "$root/scripts/e2e/lib/host-tools.sh"

evidence=${ROLE_PROFILE_TMUX_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-role-profile-tmux-evidence.XXXXXXXX")}
mkdir -p "$evidence/logs"
prep=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-role-profile-tmux.$$.XXXXXXXX")
run_started=$SECONDS
transcript_to "$evidence/run.log"
export LEGION_E2E_RUN=$prep

sweep_marked() {
  local proc last=''
  for proc in /proc/[0-9]*; do
    [ "$proc" != "$last" ] || continue
    last=$proc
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
  for binary in legion legiond; do
    cp "$prebuilt/$binary" "$prep/bin/$binary" && chmod 0755 "$prep/bin/$binary" ||
      fail "could not take the prebuilt $binary from $prebuilt"
  done
  export LEGION_E2E_LEGION_BINARY=$prep/bin/legion LEGION_E2E_CHECKOUT_ROOT=$root
  note "took this checkout's listener, fixturebuckets, legion and legiond from $prebuilt"
else
  go -C "$root/packages/envoy" build -o "$prep/bin/envoy-listener" ./cmd/listener || fail "./cmd/listener did not build"
  go -C "$root/packages/envoy" build $("$root/packages/envoy/scripts/nats-server-stamp.sh") -o "$prep/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets ||
    fail "./internal/testnats/cmd/fixturebuckets did not build"
fi
export LEGION_E2E_LISTENER_BIN=$prep/bin/envoy-listener
export LEGION_E2E_PREBUILT_ENVOY=$prep/bin
bun "$root/packages/claude-envoy/scripts/build.ts" --out "$prep/claude-envoy" >"$evidence/logs/build-claude-envoy.log" 2>&1 ||
  fail "packages/claude-envoy did not build; see $evidence/logs/build-claude-envoy.log"
export LEGION_E2E_CLAUDE_PLUGIN_DIR=$prep/claude-envoy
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
[ "$control" != typed-part-omitted ] || touch "$prep/typed-control-start"
set +e
(
  set -e
  live_daemon_proof "role profile tmux driver" role-profile-tmux "$test_name" "$evidence" 150m "$driver"
)
status=$?
set -e
if [ -z "$control" ] || [ "$control" = precedence-reversed ]; then
  [ "$status" -eq 0 ] || fail "the driver's run failed (status $status); every FAIL line is in $evidence/proof.log"
  note "every check of the driver held; report.json, each request and each leg's daemon log are in $evidence"
  if [ "$control" = precedence-reversed ]; then
    note "the reversed instruction kept its place in the prompt. Judge its precedence in the captured requests in $evidence/report.json"
  fi
elif [ "$control" = typed-part-omitted ]; then
  [ "$status" -ne 0 ] || fail "the negative control $control passed; four launches must lack their typed part"
  [ "$evidence/report.json" -nt "$prep/typed-control-start" ] ||
    fail "the negative control $control wrote no new launch report"
  jq -e '
    (map(.row) | unique | length == 6) and (length == 6) and
    (any(.[]; .row == "design")) and (any(.[]; .row == "curation")) and
    (all(.[]; (.firstRequest // "") != "")) and
    (all(.[]; if .row == "curation" or .row == "design" then
        (.failures // [] | length) == 0
      else
        (.failures | (length == 1) and (.[0] | contains("holds 0 copies of fixture marker \"FIXTURE_BUILTIN_ROLE_")))
      end))
  ' "$evidence/report.json" >/dev/null ||
    fail "the negative control $control did not observe all six first requests with only the four missing parts; see $evidence/report.json"
  note "the negative control $control found four requests without their typed part; design and the deployment-added type passed"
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
