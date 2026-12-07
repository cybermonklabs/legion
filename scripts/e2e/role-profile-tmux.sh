#!/usr/bin/env bash
# The role-profile live proof under tmux: every role the daemon starts gets the prompt, the skill
# row, the task agents and the tools its project's role_profile selects, read from each launch's
# first model request. The whole daemon,
# booted as `legion start` boots it, runs a project with role_profile omitted, then one with
# role_profile: rebuilt, then that project again with role_profile: legacy, each under runtime:
# tmux on a private tmux server, the implementer on Claude Code through worker_backends and every
# other role on Oh My Pi with this checkout's pi-envoy and pi-legion. Between the first two it runs
# the project with no setting once more on main's pi-envoy, pi-legion and claude-envoy, built from
# the tree of this checkout's fork point from main, and holds each launch of the first leg to it
# line by line (a-repo-roles). Then it runs four more projects with role_profile: rebuilt
# (c-repo-roles): one whose repository's role files say `mode: replace` in their front matter, one
# whose files say `mode: overlay`, one whose repository holds no role file, which reads the
# controller and the sub-architect its boot starts, and one whose repository holds this checkout's
# own .legion/roles/*.md, which reads the controller, both architects, the planner, the implementer
# and the reviewer. Every model request reaches the driver's own Anthropic stand-in, which records
# each request whole; the issues' repository is a public one cloned by git, with GitHub's API stood
# in by the driver, which serves the leg's copy of a scratch repository of git objects of its own:
# the repository's own .legion/roles/<role>.md for every role but the merger, and a skill with a
# reference file under each of .omp/skills/ and .claude/skills/, which the rebuilt controller is
# offered and reads. The driver is
# packages/daemon/internal/daemon/role_profile_live_test.go (-tags e2e), run through
# lib/live-daemon-proof.sh, which starts the run's nats-server and requires the driver's own
# `--- PASS` line; scripts/e2e/README.md lists its checks.
# After each first request, the driver also compares the operator listing's launchProfile with
# the immutable launch row; the root architect's state answer must agree, and the controller's
# answer is read through that listing. This includes omitted, rebuilt and switch-back launches.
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
# - LEGION_E2E_MAIN_COMMIT (default the fork point of the working copy and main@origin under jj,
#   else `git merge-base HEAD origin/main`) is main's commit, whose tree `git archive` takes from
#   this checkout's own store.
# - LEGION_E2E_NATS_BIN names a nats-server; with none, lib/live-daemon-proof.sh installs the
#   pinned one.
# - LIVE_RIG_PREBUILT optionally names a directory built from this checkout in a build Job:
#   envoy-listener, legion and driver, or driver-<control> for a --control whose driver is built
#   from a changed copy of the checkout (control_mutation, below). Missing files refuse the run;
#   such a control never takes the normal driver.
# - ROLE_PROFILE_TMUX_EVIDENCE_DIR (default a fresh directory under TMPDIR, kept and printed) keeps
#   the transcripts, every build's log, the driver's output, every captured request, each leg's
#   daemon log and diffs against main, each copy of the scratch repository, and report.json.
# --control runs a negative control, which must end the driver's run with its check's FAIL line:
# - hidden-skill hides the structure audit's SKILL.md from the reviewer's catalog, so the
#   reviewer's load of it fails (omitted-the-reviewer-loads-the-structure-audit-through-its-own-tool);
# - skill-without-reference serves each repository skill's SKILL.md without its reference file, so
#   the controller's read of it fails
#   (rebuilt-the-controller-is-offered-its-default-repositorys-skills-and-reads-each-reference);
# - legion-role-file-omitted serves the leg of Legion's own role files none of them, so its
#   repository guidance is missing
#   (rebuilt-legion-role-files-each-role-takes-its-repository-guidance-from-its-legion-file);
# - each other builds the driver from a scratch copy of the checkout with one change:
#   unread-setting's loader drops role_profile, so the rebuilt project gets today's roles
#   (rebuilt-each-prompt-is-the-selected-composition); unread-role-file's launches read no
#   repository role file, so each marker is missing, and role-file-first's composition puts the
#   repository's text before Legion's (both
#   rebuilt-each-role-holds-its-repository-role-file-as-its-setting-says); precedence-reversed's
#   line before the file says Legion's text applies over it
#   (rebuilt-each-repository-role-file-follows-the-precedence-line); replace-keeps-role-text's
#   replace launch keeps Legion's role text, and replace-drops-working-with-legion's keeps no
#   Working with Legion section (both rebuilt-replace-each-role-holds-its-file-in-place-of-legions-role-text);
#   overlay-differs reads `mode: overlay` as replace
#   (rebuilt-overlay-each-launch-is-the-launch-with-no-front-matter); unread-controller-skills
#   gives the controller none of its repository's skills
#   (rebuilt-the-controller-is-offered-its-default-repositorys-skills-and-reads-each-reference);
#   and guidance-in-generic-prompt puts the CI-lane rule of Legion's own files into the shipped
#   implementer role text, so the layer check fails
#   (rebuilt-legion-role-files-each-role-takes-its-repository-guidance-from-its-legion-file).
# Every directory the run makes is under TMPDIR and removed on any exit, and every process carrying
# the run's mark (LEGION_E2E_RUN) is killed then, a tmux server a timed-out driver left among them.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
test_name=TestEveryRoleSendsTheFirstRequestItsRoleProfileSelectsLive

controls='hidden-skill skill-without-reference legion-role-file-omitted unread-setting unread-role-file role-file-first precedence-reversed replace-keeps-role-text replace-drops-working-with-legion overlay-differs unread-controller-skills guidance-in-generic-prompt'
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
  hidden-skill) expected_failure=omitted-the-reviewer-loads-the-structure-audit-through-its-own-tool ;;
  unread-setting) expected_failure=rebuilt-each-prompt-is-the-selected-composition ;;
  unread-role-file | role-file-first) expected_failure=rebuilt-each-role-holds-its-repository-role-file-as-its-setting-says ;;
  precedence-reversed) expected_failure=rebuilt-each-repository-role-file-follows-the-precedence-line ;;
  replace-keeps-role-text | replace-drops-working-with-legion) expected_failure=rebuilt-replace-each-role-holds-its-file-in-place-of-legions-role-text ;;
  overlay-differs) expected_failure=rebuilt-overlay-each-launch-is-the-launch-with-no-front-matter ;;
  unread-controller-skills | skill-without-reference)
    expected_failure=rebuilt-the-controller-is-offered-its-default-repositorys-skills-and-reads-each-reference
    ;;
  legion-role-file-omitted | guidance-in-generic-prompt)
    expected_failure=rebuilt-legion-role-files-each-role-takes-its-repository-guidance-from-its-legion-file
    ;;
  *)
    echo "--control names one of: $controls; not '$control'" >&2
    exit 2
    ;;
esac

# control_mutation sets the one change a negative control's driver is built with, in a scratch
# copy of the checkout, and fails for a control that runs the proof's own driver: mutation_file,
# below the checkout, is rewritten by the sed script mutation_sed, after which mutation_count of
# its lines hold mutation_mark. scripts/e2e/README.md's bundle recipe makes the same changes.
control_mutation() {
  case $1 in
    unread-setting)
      mutation_file=packages/daemon/internal/config/stage3.go
      mutation_sed='s|^\t\tproject\.RoleProfile = RoleProfile(word)$|\t\t_ = word // the negative control: the setting is read and dropped|'
      mutation_mark='_ = word // the negative control'
      mutation_count=1
      ;;
    unread-role-file)
      mutation_file=packages/daemon/internal/daemon/specs.go
      mutation_sed='s#^\tif s\.roleProfile != config\.RoleProfileRebuilt {$#\tif true || s.roleProfile != config.RoleProfileRebuilt { // the negative control: no launch reads its repository role file#'
      mutation_mark='// the negative control: no launch reads its repository role file'
      mutation_count=1
      ;;
    role-file-first)
      mutation_file=packages/daemon/internal/runtime/systemprompt.go
      mutation_sed='s#^\t\tfragments = append(fragments, RepositoryRolePreamble+"\\n\\n"+strings\.TrimRight(parts\.RepositoryRole, "\\n"))$#\t\tfragments = append([]string{RepositoryRolePreamble + "\\n\\n" + strings.TrimRight(parts.RepositoryRole, "\\n")}, fragments...) // the negative control: the repository text before the role text#'
      mutation_mark='// the negative control: the repository text before the role text'
      mutation_count=1
      ;;
    precedence-reversed)
      mutation_file=packages/daemon/internal/runtime/systemprompt.go
      mutation_sed="s#work it applies over the text above, \" +\$#work the text above applies over it, \" + // the negative control: the precedence reversed#"
      mutation_mark='// the negative control: the precedence reversed'
      mutation_count=1
      ;;
    replace-keeps-role-text)
      mutation_file=packages/daemon/internal/daemon/specs.go
      mutation_sed='s#^\tif mode == prompts\.Replace {$#\tif false \&\& mode == prompts.Replace { // the negative control: replace keeps the role text#'
      mutation_mark='// the negative control: replace keeps the role text'
      mutation_count=2
      ;;
    replace-drops-working-with-legion)
      mutation_file=packages/daemon/internal/prompts/sections.go
      mutation_sed='s#text\.render(workingWithLegion)#text.render(len(roleSections)) /* the negative control: replace keeps no Working with Legion section */#'
      mutation_mark='/* the negative control: replace keeps no Working with Legion section */'
      mutation_count=1
      ;;
    overlay-differs)
      mutation_file=packages/daemon/internal/prompts/repository_role.go
      mutation_sed='s#{"overlay": Overlay, "replace": Replace}$#{"overlay": Replace, "replace": Replace} // the negative control: overlay reads as replace#'
      mutation_mark='// the negative control: overlay reads as replace'
      mutation_count=1
      ;;
    unread-controller-skills)
      mutation_file=packages/daemon/internal/daemon/repository_role.go
      mutation_sed='s#^\tif role == claim\.RoleController {$#\tif false \&\& role == claim.RoleController { // the negative control: the controller is given no repository skill#'
      mutation_mark='// the negative control: the controller is given no repository skill'
      mutation_count=1
      ;;
    guidance-in-generic-prompt)
      mutation_file=packages/daemon/internal/prompts/roles/implementer.md
      mutation_sed='$s#$#\n\n- **CI lanes (the negative control).** Add a `lane:<output>` label only for a need that the body names.#'
      mutation_mark='- **CI lanes (the negative control).**'
      mutation_count=1
      ;;
    *) return 1 ;;
  esac
}

# lib/live-daemon-proof.sh holds the run the driver gets (live_daemon_proof), which this script
# calls in a subshell of its own, and the helpers its checks share.
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
# shellcheck source-path=SCRIPTDIR source=lib/repository-head.sh
. "$root/scripts/e2e/lib/repository-head.sh"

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
  for name in envoy-listener legion "$prebuilt_driver"; do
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
export LEGION_E2E_REPO_ROOT=$root
mkdir -p "$prep/bin" "$prep/claude-code" "$prep/npm-cache"
if [ -n "$prebuilt" ]; then
  cp "$prebuilt/envoy-listener" "$prep/bin/envoy-listener" && chmod 0755 "$prep/bin/envoy-listener" ||
    fail "could not take the prebuilt checkout listener from $prebuilt"
  cp "$prebuilt/legion" "$prep/bin/legion" && chmod 0755 "$prep/bin/legion" ||
    fail "could not take the prebuilt legion from $prebuilt"
  export LEGION_E2E_LEGION_BINARY=$prep/bin/legion LEGION_E2E_CHECKOUT_ROOT=$root
  note "took this checkout's listener and legion from $prebuilt"
else
  go -C "$root/packages/envoy" build -o "$prep/bin/envoy-listener" ./cmd/listener || fail "./cmd/listener did not build"
fi
export LEGION_E2E_LISTENER_BIN=$prep/bin/envoy-listener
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
export LEGION_E2E_BUN_PATH=${LEGION_E2E_BUN_PATH:-$(command -v bun)}
export LEGION_E2E_CLAUDE_MODEL=${LEGION_E2E_CLAUDE_MODEL:-claude-sonnet-4-5}
note "this checkout's listener and claude-envoy; Claude Code $installed, model $LEGION_E2E_CLAUDE_MODEL; bun $LEGION_E2E_BUN_PATH"
pass

begin main-tree
# main's launches run main's plugins: the tree of main's commit, from this checkout's own store,
# with its node_modules, which pack-plugin.sh packs its pi-envoy and pi-legion from (the driver
# installs them), and its claude-envoy built as this checkout's is.
if jj -R "$root" --ignore-working-copy root >/dev/null 2>&1; then
  git_dir=$(jj -R "$root" --ignore-working-copy git root) || fail "jj git root failed in $root"
  main_commit=${LEGION_E2E_MAIN_COMMIT:-$(jj -R "$root" log --ignore-working-copy --no-graph -r 'fork_point(@ | main@origin)' -T 'commit_id ++ "\n"')} ||
    fail "jj names no fork point of the working copy and main@origin in $root; name main's commit in LEGION_E2E_MAIN_COMMIT"
else
  git_dir=$(git -C "$root" rev-parse --absolute-git-dir) || fail "$root is neither a jj nor a git checkout"
  main_commit=${LEGION_E2E_MAIN_COMMIT:-$(git -C "$root" merge-base HEAD origin/main)} ||
    fail "git names no merge base of HEAD and origin/main in $root; name main's commit in LEGION_E2E_MAIN_COMMIT"
fi
[[ $main_commit =~ ^[0-9a-f]{40}$ ]] || fail "main's commit is '$main_commit', which is no full commit id"
mkdir -p "$prep/main"
git --git-dir="$git_dir" archive "$main_commit" | tar -x -C "$prep/main" || fail "git archive of $main_commit from $git_dir failed"
# This checkout's daemon relaunches every process whose plugin speaks a daemon contract number
# other than its own ("the process speaks another plugin contract"), and a pack writes the number
# its tree's contract fixtures count (scripts/daemon-contract.sh, claude-envoy's build.ts). main's
# tree takes this checkout's fixtures, the one input of that number, so main's plugins are packed
# with this checkout's number and run under its daemon; what they send a model is main's.
contract_fixtures=packages/contracts/fixtures/daemon-api
rm -rf "$prep/main/$contract_fixtures/contracts"
cp -a "$root/$contract_fixtures/contracts" "$prep/main/$contract_fixtures/contracts" &&
  cp "$root/$contract_fixtures/released-contracts.json" "$prep/main/$contract_fixtures/released-contracts.json" ||
  fail "could not give main's tree this checkout's contract fixtures"
contract=$(cd "$root" && bash scripts/daemon-contract.sh) || fail "scripts/daemon-contract.sh failed in $root"
[ "$(cd "$prep/main" && bash scripts/daemon-contract.sh)" = "$contract" ] ||
  fail "main's tree counts another daemon contract than this checkout's after taking its fixtures"
note "main's plugins are packed with this checkout's daemon contract $contract"
(cd "$prep/main" && bun install --frozen-lockfile) >"$evidence/logs/main-bun-install.log" 2>&1 ||
  fail "bun install in main's tree failed; see $evidence/logs/main-bun-install.log"
(cd "$prep/main" && bun packages/claude-envoy/scripts/build.ts --out "$prep/main-claude-envoy") >"$evidence/logs/main-build-claude-envoy.log" 2>&1 ||
  fail "main's packages/claude-envoy did not build; see $evidence/logs/main-build-claude-envoy.log"
# This checkout's daemon refuses a plugin directory without the per-role plugins of the rebuilt
# rows (legion/roles/<role>/<source>/), which main's build predates. A project with no setting
# loads legion/ alone (claudelaunch.RolePluginDirs), which Claude Code reads without a roles/
# directory inside it, so main's Claude Code launch gets main's plugin with this checkout's
# per-role plugins beside it, unread.
if [ ! -e "$prep/main-claude-envoy/legion/roles" ]; then
  cp -a "$prep/claude-envoy/legion/roles" "$prep/main-claude-envoy/legion/roles" ||
    fail "could not put this checkout's per-role Claude Code plugins beside main's"
  note "main's claude-envoy build has no legion/roles/; this checkout's per-role plugins stand beside it, unread by a project with no setting"
fi
export LEGION_E2E_MAIN_TREE=$prep/main LEGION_E2E_MAIN_CLAUDE_PLUGIN_DIR=$prep/main-claude-envoy
note "main's tree at $main_commit in $prep/main, its claude-envoy plugins in $prep/main-claude-envoy"
pass

begin driver
driver=$prep/role-profile.test
if [ -n "$prebuilt" ]; then
  cp "$prebuilt/$prebuilt_driver" "$driver" && chmod 0755 "$driver" ||
    fail "could not take the prebuilt $prebuilt_driver from $prebuilt"
  note "took $prebuilt_driver from $prebuilt"
elif control_mutation "$control"; then
  # The negative control's driver: a scratch copy of the checkout with the one change the control
  # names (control_mutation), so the daemon it boots is that change's.
  mkdir "$prep/mutated"
  tar -C "$root" --exclude=node_modules -cf - go.work go.work.sum packages/daemon packages/envoy | tar -C "$prep/mutated" -xf -
  mutated=$prep/mutated/$mutation_file
  sed -i "$mutation_sed" "$mutated"
  [ "$(grep -cF -- "$mutation_mark" "$mutated")" = "$mutation_count" ] ||
    fail "the scratch copy's $mutation_file holds no line the $control control changes ($mutation_count lines must hold '$mutation_mark')"
  note "the $control control's change: $(diff "$root/$mutation_file" "$mutated" | tr '\n' ' ')"
  go -C "$prep/mutated/packages/daemon" test -c -tags e2e -o "$driver" ./internal/daemon || fail "the negative control's driver did not build"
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
  note "the negative control $control fails $expected_failure, as it must; every check that failed: $failed"
fi
pass
run_end
