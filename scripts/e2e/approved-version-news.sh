#!/usr/bin/env bash
# The live proof of dispatch://INFRA-175 (its check c-live): one approval request covers a root's
# spec and its Verification document, one approval opens both and a new version of either closes
# the gate, and an approved new version reaches the worker holding each affected issue's phase,
# naming what changed, without the daemon moving an issue or stopping a turn. It is one script in
# two parts: a driver with no agent proves what the daemon sends, and real sessions prove what the
# prompts make an agent do, which no driver can stand in for.
#
# Part one is a driver with no agent (packages/daemon/internal/daemon/approved_version_news_live_test.go,
# which this script builds with `-tags e2e`): it builds and starts the real Dispatch server from
# the checkout, with its events on the run's own nats-server and the person `smoke` approving
# through Dispatch's own review route, boots the whole daemon with dispatch_url at it, and speaks
# each role's worker stream and HTTP routes as `legion worker-shim` and the plugin do, taking each
# task the daemon publishes to the role's Envoy topic by writing its card on the worker stream, as
# Oh My Pi does. Every claim
# it tells is started by the daemon's own start path, at the entry production gives it, and the
# boot fails the run as `FAIL setup: …` where a claim stands anywhere else, or where a told record
# row the driver writes by hand differs from the row that path writes. Its steps run in this
# order, A2's first, so the negative control's planted fault fails A2 before any other step reads
# the news. Each prints
# `== <step>`, what it drove and read, one `   assert <step>: …` line for each check that held,
# and `ok <step>`; the first check that does not hold prints `FAIL <step>: …` and ends the run:
#   - a2-the-reviewer-is-told-the-changed-sections: a tree registering its spec alone; the task of
#     an approved version that changed `## Design` reaches the reviewer in its open turn, whose
#     card it takes there while the turn goes on, names `Design` and both versions, and settles at
#     the turn's end; the issue stays in reviewing until the reviewer's request_backward_move; a
#     tree whose gate did not move is sent nothing in that window;
#   - a1-one-request-opens-both-rows: one request names both documents, register_gate takes
#     criteria then spec under root-issues, one approval opens both rows of GET /legion/v1/state's
#     gatedSteps, and a new Verification version closes the criteria row;
#   - a3-a-checks-change-reaches-accepting-and-implementing: a checks-only approval reaches the
#     root architect for a root in accepting and the implementer for one in implementing; an
#     answered ask block alone sends nothing, in a window the accepting root's task arrives in;
#   - a5-the-tester-passes-and-the-reviewer-is-told: a tester in a turn at a checks-only approval
#     completes with a pass, and the reviewer's start task names the changed check, while in a
#     second tree, whose root waits at admitted for its child, the start task of that child's
#     reviewer, whose issue its root's checks-only version changed nothing of, names none;
#   - a6-a-merged-root-is-told-nothing: a root whose pull request GitHub reports merged moves from
#     merging to verifying, where its close waits for its child, is sent nothing, and its merger's
#     request_backward_move is refused, while its unmerged child in reviewing is sent the task;
#   - a7-the-merger-waits-then-reads-the-opening: with the gate closed the merger is not launched,
#     in the window a merger whose gate is open is launched; the approval launches it with a start
#     task that holds the start's own text, a blank line, and then the news, which opens with the
#     gate's opening and names what changed;
#   - r6-only-the-root-is-told-of-its-checks: a root's checks-only approval reaches the root's
#     phase holder and the root's architect, each at the entry the daemon's start path gave it,
#     and its children's workers are sent no task;
#   - off-the-daemon-sends-nothing: a second daemon under gates.design off, on Dispatch again; an
#     approved version sends no holder anything, in the window another tree's reviewer is started.
# Part one passes only when every step printed its `ok` and the script counts, for each step, as
# many `assert` lines as it expects (part_one_checks below): the final line names the count it
# made beside the count expected.
#
# Part two is real Oh My Pi sessions
# (packages/daemon/internal/daemon/approved_version_news_sessions_live_test.go, the same `-tags e2e`
# build): real `omp --mode rpc` panes under the real `legion worker-shim`, this checkout's two
# plugins in a profile of the run's own, a real Envoy listener on natsd, both built from the
# checkout, the real Dispatch, and the real model behind the gateway ANTHROPIC_BASE_URL names. It
# runs the steps of the driver's step table, each as many times as the table says in each arm the
# table runs it in, the head's prompts and the base's (the base below): today
# a4-the-architect-tells-the-child-reviewer and
# answers-a-stale-reviewer-moves-back-a-current-one-comments three times in the head arm alone, and
# off-the-architect-tells-the-holders three times in each, which the driver's file describes. The
# plan check builds the driver first, the one build both parts then run, and runs it with
# -part-two-plan, which prints that plan (each step, its arms and the count of runs) and makes no
# run, and this script counts each step's arms and the driver's deadline from it, keeping no copy
# of the steps, their arms or the count. It prints each run's evidence and
# `run <step> <arm> <n>: <outcome> …`. PASS and FAIL are runs that
# reached the step's assertion. SETUP is a run that stopped before it, such as a holder that did
# not end its start turn in the run's bound, or an architect that did not write the version its
# task asks for. The a4 and off steps assert the telling of that version. HARNESS is a run the
# harness failed, before or after the step's own outcome, or one in which a session's `legion`
# tool could not read the daemon: the plugin refused the daemon's answer as a body the daemon API
# contract does not describe. The driver prints a run's line after it stops the run's daemon, so a
# fault in that stop makes the run HARNESS too. The driver ends the proof at a
# HARNESS run in either arm. This script counts PASS and FAIL alone for an arm, prints `<step>
# <arm>: <p> of <n> runs that reached the assertion passed` for each step and arm it runs, and
# names each run it did not count. Part two passes when every head run reached its assertion and
# passed: a head run that stopped before its assertion fails the run, and its FAIL line names it.
# The base arm is the control of each step it runs: it bites when a base run failed at its
# assertion. A base arm that passed every run that reached its assertion is printed as no control
# for that step, which fails nothing, and a setup failure is never counted as the control biting.
# The base arms of a4 and answers are retired, each by the measurement its entry of head_only
# below holds: each passed every one of its ten runs at the base, so the arms cannot be separated
# there, for a reason of its own. a4 runs through the child's own architect, which main's #4203
# gives every started child, and main's own text meets R4 since #4203 (a child's own architect
# tells its workers of a version once its parent approves it). The rule answers tests is written
# in the daemon's own news task (holderRule), which both arms run, since the daemon is the head's
# in both. The last line says so in each one's place: `a4 head 3/3 (head only: <why>)`, and
# answers' the same. Those measurements are the one fact of part two's steps the driver does not
# know, and the plan check fails the run, naming the step, where the driver's plan makes a step in
# the head arm alone that head_only holds no measurement for, or makes a step head_only holds one
# for in both arms or not at all. off is the one step whose control can bite at its base. The driver
# stops at the first head run that does not pass, since the proof then fails whatever the rest
# show.
#
# Part two's model key is a file: APPROVED_VERSION_NEWS_MODEL_KEY_FILE, by default
# /var/run/model-gateway-key/key, where a role pod mounts the gateway's key. Where that file holds
# no key, APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE names the audience the cluster model gateway
# takes a pod's identity token for, and part two runs on the pod's own Google identity token for
# that audience in its place: the GKE metadata server mints it, it lasts an hour, and the gateway
# takes it from a pod it lets in so, such as a Job of the builds namespace that carries the
# deployment's gateway label (<deployment domain>/model-gateway: "true"), which holds no key. The
# gateway-token check mints it into a key file of the run's own scratch, mode 600, before anything
# is built, and a refresher in the background mints it again whenever the token in that file has
# gateway_keep_seconds left, until the script ends (mint_gateway_token, refresh_gateway_token). A
# run of part two with no key in the file and no audience is refused with exit 2. Part two's
# driver reads the key file in its counting proxy at each model request and adds the key to the
# request it forwards, so a request made late carries the token minted last; each pane holds only
# a placeholder, so a session that prints its environment shows no key. This script exports
# no key and prints no token, and it unsets the caller's ANTHROPIC_API_KEY before either part, so
# no build, broker or service it starts holds one. Each function it runs that holds the key or the
# token turns the shell's xtrace off for itself (jwt_exp, mint_gateway_token, and key_leaks,
# lib/live-daemon-proof.sh's), and the loopback guard reads LEGION_TEST_PG_DSN by its name
# (require_loopback_env), so a run under `bash -x` traces no part of the key, the token or the DSN.
# Once part two ran, the key-leak check counts in the evidence directory, without printing them,
# the first 8 characters of the key file's key, or its header where that key is a JWT, or, for a
# minted token, the header of each token the run minted, and fails the run on any.
#
# Three variables narrow part two to the runs one measurement needs, and the script passes them to
# its driver unchanged: APPROVED_VERSION_NEWS_STEP names one step by the word the last line names
# it by (a4, off or answers), APPROVED_VERSION_NEWS_ARM one arm (head or base), and
# APPROVED_VERSION_NEWS_RUNS how many runs each arm makes of each step, a whole number of 1 or more.
# Each left unset keeps every step, each step's own arms (the head arm alone for a4 and answers,
# both for off), or three runs; an arm the pick names is the one arm of every step it keeps, a
# retired base arm among them. The driver's plan says which runs a pick makes: the plan check
# refuses with exit 2, in the driver's own words, a value the driver refuses because it names none
# of these, and the arguments check refuses with exit 2 any of the three beside --part one or
# --control, which run no part two. The script then counts each arm against the
# pick's count of runs, prints no line for a step the pick leaves out, and prints a step whose base
# arm the pick leaves out as no control. A run with any of the three set is a measurement, a
# partial run, and never c-live's pass: its last line reads MEASURED in place of PASS, and names
# the pick, each step and arm of a full run's plan that the pick leaves out, and the count of runs
# of each arm where it is not a full run's. A head run that the pick makes and that does not reach
# its assertion and pass still makes the last line FAIL. A measurement that reaches its end exits
# 0, as a control that bites does: what it is run for is the counts its last line prints, a base
# arm that failed at its assertion among them, which no exit status says. So the measurement that
# retired a base arm is repeated by one command, a4's here and answers' with
# APPROVED_VERSION_NEWS_STEP=answers:
#   APPROVED_VERSION_NEWS_STEP=a4 APPROVED_VERSION_NEWS_ARM=base APPROVED_VERSION_NEWS_RUNS=10 \
#     bash scripts/e2e/approved-version-news.sh
# with the variables of the usage below beside them.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later (the daemon's boot refuses
# to start without them), tar, awk, bun and python3, as
#   LEGION_OMP_PATH=/opt/omp/bin/omp ANTHROPIC_BASE_URL=<model gateway> \
#     LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     [APPROVED_VERSION_NEWS_MODEL_KEY_FILE=<file>] \
#     [APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE=<gateway audience>] \
#     [APPROVED_VERSION_NEWS_STEP=a4|off|answers] [APPROVED_VERSION_NEWS_ARM=head|base] \
#     [APPROVED_VERSION_NEWS_RUNS=<n>] \
#     bash scripts/e2e/approved-version-news.sh [--part one|both] [--control]
# LEGION_TEST_PG_DSN is required and names a loopback PostgreSQL with the pgvector extension: the
# drivers create their daemon runs' databases and Dispatch's on it and drop them on exit, and the
# arguments check refuses a DSN that is unset or whose host is not loopback with exit 2, before
# anything is built or extracted. LEGION_OMP_PATH (an executable), ANTHROPIC_BASE_URL and the
# model key, a key file that holds one or the audience of the pod's identity token, are part two's,
# refused with exit 2 when part two would run without them, and a minted token needs curl; part one
# needs none. APPROVED_VERSION_NEWS_MODEL names part two's model (default claude-opus-5-5, at the
# xhigh thinking level, the fleet's own: a cheaper model measures itself rather than the prompts).
# Part one's broker is the run's own: a nats-server from LEGION_E2E_NATS_BIN, or the pinned one the
# lib builds; part two's driver runs natsd beside it, since the listener is
# built and tested against the checkout's nats-server. APPROVED_VERSION_NEWS_EVIDENCE_DIR (default a
# fresh directory under TMPDIR, or /tmp when it is unset, kept and printed) keeps this script's
# transcript and, in fresh part-one.* and part-two.* directories of their own, the lib's: its
# transcript, the nats-server's log, the daemon's (daemon.log), Dispatch's (dispatch.log) and the
# driver's output (proof.log), and for part two natsd's and the listener's logs, each pane's own
# output (panes/) and each run's session transcripts (transcripts/). Nothing reaches github.com or
# a deployed Dispatch.
#
# The base is e3152081a4c3, the commit before the change this proof measures: the first parent of
# news_change, #3995's squash commit on main, which brought the approved-version news (news_base).
# Part two launches its base arm with the role prompt files archived from the base. A commit hash
# names one tree for good, so no later edit of the prompts moves the base, and a change to main
# cannot move the control input. The base is a fixed commit rather than the merge base with
# origin/main: the merge base of a branch merged forward past news_change holds that change, so
# its prompts are the head's. The base alone proves no negative control: the observed base
# outcomes determine whether it bites. Part two needs the checkout's history down to the base,
# which a shallow clone lacks: the arguments check refuses with exit 2 a run of both parts from a
# clone that holds no news_change, a HEAD whose history does not hold it, and a news_change whose
# parent the clone lacks, without selecting another revision.
#
# --control runs part one's negative control: this checkout's files as they stand, every tracked
# file still there and every untracked file git does not ignore, copied into a scratch tree under
# TMPDIR (copy_checkout), with one fault planted in the daemon there by `git apply` of
# control_patch, which takes the changed sections out of the news a holder is sent; part one is
# built and run there, daemon, driver and Dispatch, and nothing of this checkout is written. It
# runs part one alone, since the control is part one's. The run must fail at
# a2-the-reviewer-is-told-the-changed-sections, past that step's checks that the fault leaves
# standing, on the check that the news names the changed section, in that check's own words
# (control_failure below): the script reports the control as biting then. It reports no control
# for a pass, a failure in an earlier check or step, a build failure, a killed driver, a failure
# line that names no step, and a failure at that step in other words, such as the line the driver
# prints when its harness fails because the daemon died. A patch that no longer applies to this
# checkout fails the run before anything is built.
#
# Exit 0 is a pass, a control that bites, or a measurement that reached its end; exit 2 is an
# input of the caller's the run refuses, here, in the plan check or in the lib's prerequisites;
# exit 1 is every other failure. The run around each driver is lib/live-daemon-proof.sh's, made in
# a subshell, so this script reads its outcome and the driver's output and prints the last line.
# That line reads PASS, the control's verdict or MEASURED only for a run that reached one of the
# script's two ends, each of which calls run_end (lib/run-verdict.sh): a signal that ends the
# script leaves bash's EXIT trap a status of 0, and its line reads FAIL at the check it stopped
# in, with exit 1, or the signal's status.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# The negative control's planted fault (--control), a patch of this checkout's daemon.
control_patch=scripts/e2e/controls/approved-version-news/no-changed-sections.patch
# The change this proof measures, #3995's squash commit on main: its first parent is the base
# (news_base). The prompts part two's base arm takes from the base are prompts_dir.
news_change=b537812fb53d1e42b5cfe629404aeeb38a708218
prompts_dir=packages/daemon/internal/prompts
driver_test=TestAnApprovedVersionReachesItsHolderLive
sessions_test=TestRealSessionsTellAndAnswerANewVersionLive

# Each step of part one and how many checks it makes, in the order the driver runs them. The
# driver prints one `   assert <step>: …` line per check that held; a step that made fewer checks
# than it says here, or more, fails the run however it ended.
part_one_checks=(
  a2-the-reviewer-is-told-the-changed-sections:11
  a1-one-request-opens-both-rows:5
  a3-a-checks-change-reaches-accepting-and-implementing:7
  a5-the-tester-passes-and-the-reviewer-is-told:9
  a6-a-merged-root-is-told-nothing:5
  a7-the-merger-waits-then-reads-the-opening:7
  r6-only-the-root-is-told-of-its-checks:4
  off-the-daemon-sends-nothing:5
)
# The step the negative control must fail at, and how many of its checks come before the check
# its planted fault breaks: the two trees' setup approvals, the new version that closes the gate,
# the reviewer's open turn, the approval that opens the gate again and the news reaching the
# reviewer in that turn, each of which the fault leaves standing. A control that fails earlier
# failed for another reason.
control_step=a2-the-reviewer-is-told-the-changed-sections
control_setup_checks=6
# The words that check fails with under the planted fault, as an extended regular expression: the
# news the reviewer was handed names no changed section. The control bites on these words alone. A
# failure at that check in other words is something else stopping the run, such as the driver's
# harness when the daemon dies, and says nothing about the fault.
control_failure='the reviewer of [^ ]+'\''s task names .*, want the changed section "Design", not the unchanged "Summary", and versions 2 and 1: '

# Part two's steps, the arms each runs in and how many runs each arm makes are the driver's step
# table's alone (sessionsSteps and pickSessions in
# packages/daemon/internal/daemon/approved_version_news_transcript_test.go), and this script keeps
# no copy of them: the plan check builds the driver and reads its plan (driver_plan), once with no
# pick, a full run's plan (full_plan), and, for a run that picks, once more with the run's pick
# (part_two_plan, which is full_plan for a run that picks nothing). The driver's own deadline is
# the lib's for part two, part_two_minutes for each run this run's plan makes, the eight minutes
# the driver bounds a run at and one for its daemon to boot and stop, with part_two_setup_minutes
# more for what the driver builds and starts before its first run: eighteen runs of real sessions
# took 44 minutes in a measured run.
part_two_minutes=9
part_two_setup_minutes=20
# The measurement that retired a step's base arm, as `<word>:<why>`, which the last line prints in
# the step's place (head_only_why): the one fact of part two's steps the driver does not know. The
# driver's plan of a full run makes each such step in the head arm alone, and the plan check fails
# the run, naming the step, where that plan makes a step in the head arm alone that has no entry
# here, or makes the step of an entry here in both arms or not at all (check_plan). Each was
# measured by APPROVED_VERSION_NEWS_STEP=<word> APPROVED_VERSION_NEWS_ARM=base
# APPROVED_VERSION_NEWS_RUNS=10, then ARM=head RUNS=3, alone; that command repeats it, and a base
# arm that passed 3 or more of the 10 cannot be told from the head arm at that base.
#   - a4 drives R4 through the child's own architect, which main's #4203 gives every started
#     child, and the base commit's own prompts tell that architect to tell its workers of a
#     version once its parent approves it. At 26392323 against its merge base, main 578c6abb, the
#     base arm passed 10 of 10 runs (dispatch://INFRA-175/artifact/a4-base10-2639232-txt) and the
#     head arm 3 of 3 (dispatch://INFRA-175/artifact/a4-head3-2639232-txt).
#   - answers tests the rule that a holder whose work a new version makes stale moves back with a
#     reason naming the version and the change, and one whose work it leaves current writes a
#     comment naming the version and why. The daemon's own news task states that rule
#     (holderRule, packages/daemon/internal/workflow/design_news.go), and both arms run the head's
#     daemon, so the base's role prompts need not carry it. At e5081eb2 against its merge base,
#     main 578c6abb, the base arm passed 10 of 10 runs
#     (dispatch://INFRA-175/artifact/answers-base10-e5081eb-txt) and the head arm 3 of 3
#     (dispatch://INFRA-175/artifact/answers-head3-e5081eb-txt).
# off is the one step left whose base arm the full run makes: its base arm passed 0 of 3 runs.
head_only=(
  "a4:the base arm passed 10 of 10 at 578c6abb, main meets R4 since #4203"
  "answers:the base arm passed 10 of 10 at 578c6abb, the daemon's news task states the rule in both arms"
)

# Part two's identity token, where the run mints one (the header says when). A token the metadata
# server mints lasts an hour, and the refresher mints the next once the one in the key file has
# gateway_keep_seconds left, 20 minutes after an hour's token was minted. A run of part two reads
# the file at its start and keeps that token for part_two_minutes at the most, so it never holds a
# token that ends inside it, even after 31 minutes of mints that failed. A mint that fails is tried
# again gateway_retry_seconds later, and each mint has gateway_mint_seconds at the most, its curl's
# retries with it (timeout).
gateway_keep_seconds=2400
gateway_retry_seconds=30
gateway_mint_seconds=30

# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"

# The run's own state, which finish reads from the EXIT trap.
version_news_evidence=${APPROVED_VERSION_NEWS_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-approved-version-news-evidence.XXXXXXXX")}
control_tree=''
prompts_tree=''
plan_tree=''
full_plan=''
part_two_plan=''
counted=0
expected=0
verdict=''
part_two_said=''
# The identity token's state (mint_gateway_token, refresh_gateway_token): the audience, empty for a
# run on a key file's key, the scratch directory its key file is in, the refresher's pid, the exp
# claim of the token in the key file, and the reason the last mint failed, empty after one that
# did not.
gateway_audience=''
gateway_tree=''
gateway_refresher=''
gateway_exp=0
gateway_said=''
version_news_started=$SECONDS
# Each of the script's two ends, the exit of a run of part one alone and the last statement, calls
# run_end (lib/run-verdict.sh, which lib/live-daemon-proof.sh sources), and nothing else marks the
# run's end. The runs of part one and part two are made in subshells, whose marks are their own.

# finish stops the refresher of the identity token, removes the scratch trees the run made, by
# their exact paths, and prints the run's last line through run_verdict: what part one counted
# beside what it expects, what part two counted in each arm, or that it did not run, and, for the
# control, whether it bit, or, for a run that picks part two's runs, MEASURED in place of PASS
# (pick_said). A verdict or PASS needs status 0 and a run that reached one of its ends; a run that
# ended before that with status 0, as a signal leaves the EXIT trap, reads FAIL at the check it
# stopped in, and says so.
finish() {
  local status=$? said passed
  # The refresher first, so that it writes no token into the directory removed below.
  if [ -n "$gateway_refresher" ]; then
    kill "$gateway_refresher" 2>/dev/null || :
    wait "$gateway_refresher" 2>/dev/null || :
  fi
  for tree in "$control_tree" "$prompts_tree" "$plan_tree" "$gateway_tree"; do
    [ -z "$tree" ] || rm -rf "$tree"
  done
  said="assertions: $counted/$expected"
  if [ "$parts" = one ]; then
    said="$said; part one alone, part two did not run"
  elif [ -n "$part_two_said" ]; then
    said="$said; part two: $part_two_said"
  fi
  passed="approved version news e2e: PASS in $((SECONDS - version_news_started))s ($said)"
  [ -z "$verdict" ] ||
    passed="approved version news e2e: $verdict in $((SECONDS - version_news_started))s ($said, evidence: $version_news_evidence)"
  run_verdict "$status" "$passed" \
    "approved version news e2e: FAIL at $check after $((SECONDS - version_news_started))s ($said, evidence: $version_news_evidence)"
}

# control_verdict PROOF STATUS is part one's negative control, read from the driver output PROOF of
# the run with the planted fault and that run's status STATUS. It sets counted to the checks of
# $control_step that held, and control_said to what the control saw. It answers 0 when the control
# bites, which is one ending alone: the run failed, its first FAIL line is $control_step's, the
# step's $control_setup_checks checks the fault leaves standing held before it, and the line holds
# the broken check's own words (control_failure). Every other ending is no control, and
# control_said says which: a pass, no driver output, no FAIL line (a killed or timed-out driver), a
# failure in another step or at another check of the step, or a failure at that check in other
# words.
control_verdict() {
  local proof=$1 status=$2 failure own="^FAIL $control_step: $control_failure"
  counted=$(grep -c "^   assert $control_step: " "$proof" 2>/dev/null || true)
  counted=${counted:-0}
  failure=$(grep -m1 '^FAIL ' "$proof" 2>/dev/null || true)
  if [ "$status" -eq 0 ]; then
    control_said="no control: part one passed with the planted fault"
  elif [ ! -s "$proof" ]; then
    control_said="no control: the run with the planted fault failed (status $status) before its driver ran"
  elif [ -z "$failure" ]; then
    control_said="no control: the driver of the run with the planted fault ended (status $status) with no FAIL line naming a step, a killed or timed-out run"
  elif [[ "$failure" != "FAIL $control_step: "* ]]; then
    control_said="no control: the run with the planted fault failed somewhere other than $control_step: $failure"
  elif [ "$counted" -ne "$control_setup_checks" ]; then
    control_said="no control: the run with the planted fault failed at $control_step after $counted of its checks, not at the check the fault breaks after the $control_setup_checks checks it leaves standing: $failure"
  elif ! [[ "$failure" =~ $own ]]; then
    control_said="no control: the run with the planted fault stopped at $control_step's check that the news names the changed section, but not on that check's own failure, so its harness or another fault stopped it: $failure"
  else
    control_said=$failure
    return 0
  fi
  return 1
}

# news_base sets base_sha to the base of part two's base arm: the first parent of news_change, the
# change this proof measures, which HEAD's history must hold. A clone that holds no commit
# news_change, as a shallow clone does not, a HEAD whose history does not hold it, and a
# news_change whose parent the clone lacks, as at the edge of a shallow clone, are each refused
# with exit 2, naming the remedies.
news_base() {
  local remedy status=0
  remedy="a shallow clone lacks that history: fetch it (git fetch --unshallow), or run part one alone (--part one)"
  git -C "$root" cat-file -e "$news_change^{commit}" 2>/dev/null ||
    refuse "this clone holds no commit $news_change, the change this proof measures, so this run finds no base for part two's base arm: $remedy"
  git -C "$root" merge-base --is-ancestor "$news_change" HEAD || status=$?
  case $status in
    0) ;;
    1) refuse "HEAD's history does not hold $news_change, the change this proof measures, so its parent is no base of this checkout: run from a checkout whose HEAD descends from it, or run part one alone (--part one)" ;;
    *) fail "git merge-base could not read whether HEAD's history holds $news_change (status $status)" ;;
  esac
  base_sha=$(git -C "$root" rev-parse --verify --quiet "$news_change^1^{commit}") ||
    refuse "$news_change, the change this proof measures, has no parent in this clone, so this run finds no base for part two's base arm: $remedy"
  note "the base: $base_sha, the parent of $news_change, the change this proof measures"
}

# copy_checkout TREE copies this checkout's files as they stand into TREE: every tracked file that
# is still there, with its edits, and every untracked file git does not ignore, so the negative
# control builds what a run of part one builds here but for the fault it plants.
copy_checkout() {
  local tree=$1
  git -C "$root" ls-files -z --cached --others --exclude-standard |
    while IFS= read -r -d '' path; do
      if [ -e "$root/$path" ] || [ -L "$root/$path" ]; then
        printf '%s\0' "$path"
      fi
    done |
    tar -C "$root" --null --no-recursion -T - -cf - |
    tar -xf - -C "$tree"
}

# jwt_exp TOKEN prints the exp claim of the JWT TOKEN, the second it ends at, read from its payload
# with no check of its signature, which is the gateway's to check. It prints nothing and fails
# where the payload holds no exp claim. Like every reader of a secret here, it turns the shell's
# xtrace off for itself (`local -`) before it expands TOKEN, so a run under `bash -x` writes no
# part of the token into its transcript.
jwt_exp() {
  local -
  set +x
  local payload=${1#*.} claims
  payload=${payload%%.*}
  case $((${#payload} % 4)) in
    2) payload+='==' ;;
    3) payload+='=' ;;
  esac
  claims=$(tr '_-' '/+' <<<"$payload" | base64 -d 2>/dev/null) || return 1
  [[ "$claims" =~ \"exp\":[[:space:]]*([0-9]+) ]] || return 1
  echo "${BASH_REMATCH[1]}"
}

# mint_gateway_token mints the pod's identity token for gateway_audience from the GKE metadata
# server (format=full), as the deployment repository's cluster-grants/methodrun.sh does
# (read_gateway_token), and writes it alone to key_file, mode 600, beside it first and then moved
# over, so the driver never reads half a token. It sets gateway_exp to the token's exp claim, and
# adds the token's header, the part before its first dot, to the list the key-leak check reads
# (gateway_tree/headers). The token is in no output and in no command's arguments: curl writes it
# into this shell's variable, and printf, a builtin, writes it to the file. It turns the shell's
# xtrace off for itself (`local -`) before the token stands in a variable, so a run under `bash -x`
# traces no command that holds the token or a part of it. A mint that fails, an answer that is no
# JWT, and a token whose exp claim leaves it gateway_keep_seconds or less write nothing: each sets
# gateway_said to the reason and fails.
mint_gateway_token() {
  local -
  set +x
  local token exp now header
  if ! token=$(timeout "$gateway_mint_seconds" curl -sSf --retry 3 -H 'Metadata-Flavor: Google' \
    "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/identity?audience=$gateway_audience&format=full"); then
    gateway_said="the metadata server minted no identity token for the audience $gateway_audience; curl's error, when it printed one, is above"
    return 1
  fi
  if ! [[ "$token" =~ ^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$ ]]; then
    gateway_said="the metadata server answered the audience $gateway_audience with something other than a JWT"
    return 1
  fi
  if ! exp=$(jwt_exp "$token"); then
    gateway_said="the identity token the metadata server minted for the audience $gateway_audience holds no exp claim"
    return 1
  fi
  printf -v now '%(%s)T' -1
  if [ $((exp - now)) -le "$gateway_keep_seconds" ]; then
    gateway_said="the identity token the metadata server minted for the audience $gateway_audience has $((exp - now)) seconds left, $gateway_keep_seconds or less"
    return 1
  fi
  if ! (umask 077 && printf '%s' "$token" >"$key_file.new") || ! mv -f "$key_file.new" "$key_file"; then
    gateway_said="the identity token could not be written to $key_file"
    return 1
  fi
  header=${token%%.*}
  grep -qxF -e "$header" "$gateway_tree/headers" 2>/dev/null || printf '%s\n' "$header" >>"$gateway_tree/headers"
  gateway_exp=$exp
}

# refresh_gateway_token is the refresher, which the gateway-token check starts in the background
# after the first mint, and finish stops. It sleeps until the token in key_file has
# gateway_keep_seconds left, mints the next (mint_gateway_token) and says so, with the seconds the
# new token has. After a mint that fails it says why, with the seconds the token in the file has
# left, and tries again gateway_retry_seconds later, for as long as the script runs. It ends by
# itself, and mints nothing more, once the script's own process is gone, as after a KILL that ran
# no finish. Its sleep holds none of the script's output open, so a sleep it leaves behind keeps no
# reader of that output waiting. A TERM ends the refresher and its sleep: bash runs the trap as
# soon as the TERM interrupts the wait, or once a mint in flight has ended.
refresh_gateway_token() {
  local pause now sleeper=''
  trap 'kill "$sleeper" 2>/dev/null; exit 0' TERM
  while :; do
    printf -v now '%(%s)T' -1
    if [ -n "$gateway_said" ]; then
      pause=$gateway_retry_seconds
    else
      pause=$((gateway_exp - now - gateway_keep_seconds))
    fi
    [ "$pause" -gt 0 ] || pause=1
    sleep "$pause" >/dev/null 2>&1 &
    sleeper=$!
    wait "$sleeper" || :
    kill -0 "$$" 2>/dev/null || exit 0
    gateway_said=''
    if mint_gateway_token; then
      printf -v now '%(%s)T' -1
      note "the identity token for the audience $gateway_audience was minted again at $(date -u +%Y-%m-%dT%H:%M:%SZ) into $key_file (not printed), with $((gateway_exp - now)) seconds left"
    else
      printf -v now '%(%s)T' -1
      note "the identity token for the audience $gateway_audience was not minted again at $(date -u +%Y-%m-%dT%H:%M:%SZ): $gateway_said; the token in $key_file has $((gateway_exp - now)) seconds left, and the next try is in $gateway_retry_seconds s" >&2
    fi
  done
}

# head_only_why WORD prints the why of WORD's entry of head_only, and answers 1 for a step that
# has none, whose base arm the driver's plan of a full run makes (check_plan).
head_only_why() {
  local entry
  for entry in "${head_only[@]}"; do
    if [ "${entry%%:*}" = "$1" ]; then
      echo "${entry#*:}"
      return 0
    fi
  done
  return 1
}

# A plan is part two's driver's lines `plan step <word> <name> <arm>…`, one for each step it makes,
# in the order it makes them, and `plan runs <n>`, how many runs each arm makes of each step
# (sessionsPick.plan in the driver's step table). plan_words PLAN prints the word of each step of
# the plan PLAN, in its order, one a line; plan_step PLAN WORD prints the name of WORD's step and
# each arm PLAN makes it in, `<name> <arm>…`, and nothing for a step PLAN does not make; plan_runs
# PLAN prints its count of runs.
plan_words() {
  local tag kind word rest
  while read -r tag kind word rest; do
    [ "$tag $kind" != "plan step" ] || echo "$word"
  done <<<"$1"
}
plan_step() {
  local tag kind word rest
  while read -r tag kind word rest; do
    [ "$tag $kind $word" != "plan step $2" ] || echo "$rest"
  done <<<"$1"
}
plan_runs() {
  local tag kind runs rest
  while read -r tag kind runs rest; do
    [ "$tag $kind" != "plan runs" ] || echo "$runs"
  done <<<"$1"
}

# driver_plan DRIVER STEP ARM RUNS prints the plan part two's driver DRIVER makes of the pick that
# APPROVED_VERSION_NEWS_STEP, APPROVED_VERSION_NEWS_ARM and APPROVED_VERSION_NEWS_RUNS name as STEP,
# ARM and RUNS, each empty for none: the `plan …` lines its one test of part two prints under
# -part-two-plan, which makes no run. The test runs with no LEGION_TEST_PG_DSN, so the binary makes
# no database. A pick the driver refuses (its line `plan refused: <why>`) is the caller's input,
# refused with exit 2 in the driver's words. A driver that fails otherwise, or prints a plan of no
# step, a step of no arm or of an arm other than head and base, or no count of runs, fails the run.
# Its caller reads the plan through a command substitution, whose failure ends the run under
# set -e with the status of the refusal or the failure here.
driver_plan() {
  local out status=0 refused plan tag kind word name arms arm steps=0 runs=''
  out=$(env -u LEGION_TEST_PG_DSN APPROVED_VERSION_NEWS_STEP="$2" APPROVED_VERSION_NEWS_ARM="$3" \
    APPROVED_VERSION_NEWS_RUNS="$4" "$1" -test.count=1 -test.run "^$sessions_test\$" -part-two-plan 2>&1) ||
    status=$?
  refused=$(grep -m1 '^plan refused: ' <<<"$out" || true)
  [ -z "$refused" ] || refuse "part two's driver refuses the pick: ${refused#plan refused: }"
  [ "$status" -eq 0 ] ||
    fail "part two's driver ended with status $status and printed no plan: $(tail -n 5 <<<"$out" | tr '\n' ' ')"
  plan=$(grep '^plan ' <<<"$out" || true)
  while read -r tag kind word name arms; do
    [ -n "$tag" ] || continue
    case "$tag $kind" in
      'plan step')
        steps=$((steps + 1))
        [ -n "$arms" ] || fail "part two's driver planned $word in no arm: $tag $kind $word $name"
        for arm in $arms; do
          [ "$arm" = head ] || [ "$arm" = base ] ||
            fail "part two's driver planned $word in the arm '$arm', which is neither head nor base"
        done
        ;;
      'plan runs')
        [[ "$word" =~ ^[1-9][0-9]*$ ]] && [ -z "$name$arms" ] ||
          fail "part two's driver planned '$word $name $arms' runs, which is no count of runs"
        runs=$word
        ;;
      *) fail "part two's driver printed a plan line this script does not read: $tag $kind $word $name $arms" ;;
    esac
  done <<<"$plan"
  [ "$steps" -gt 0 ] && [ -n "$runs" ] ||
    fail "part two's driver printed no plan of steps and runs: $(tail -n 5 <<<"$out" | tr '\n' ' ')"
  echo "$plan"
}

# check_plan fails the run, naming the step, where the driver's plan of a full run (full_plan) and
# head_only disagree: a step the plan makes in the head arm alone that head_only holds no
# measurement for, whose control would be gone with nothing to say why; a step the plan makes in
# both arms that head_only holds a measurement for, whose control the last line would print as
# retired where it can bite; and an entry of head_only for a step the plan does not make.
check_plan() {
  local word name arms entry
  for word in $(plan_words "$full_plan"); do
    read -r name arms <<<"$(plan_step "$full_plan" "$word")"
    if [[ " $arms " == *" base "* ]]; then
      ! head_only_why "$word" >/dev/null ||
        fail "the driver's plan of a full run makes $word in both arms ($arms), and head_only holds a measurement that retired its base arm"
    else
      head_only_why "$word" >/dev/null ||
        fail "the driver's plan of a full run makes $word in the head arm alone ($arms), and head_only holds no measurement that retired its base arm"
    fi
  done
  for entry in "${head_only[@]}"; do
    [ -n "$(plan_step "$full_plan" "${entry%%:*}")" ] ||
      fail "head_only holds a measurement that retired the base arm of ${entry%%:*}, which the driver's plan of a full run does not make"
  done
}

# part_two_deadline prints the driver's deadline for part two, a Go duration: part_two_minutes for
# each run this run's plan (part_two_plan) makes, its count of runs in each arm of each step, and
# part_two_setup_minutes more.
part_two_deadline() {
  local word name arms list armed=0
  for word in $(plan_words "$part_two_plan"); do
    read -r name arms <<<"$(plan_step "$part_two_plan" "$word")"
    read -ra list <<<"$arms"
    armed=$((armed + ${#list[@]}))
  done
  echo "$((armed * $(plan_runs "$part_two_plan") * part_two_minutes + part_two_setup_minutes))m"
}

# pick_said prints what a run that picks part two's runs made of a full run, which opens its part
# of the last line: that it is a partial run; the pick, by each variable it set; each step and arm
# the driver's plan of a full run (full_plan) makes and this run's plan (part_two_plan) does not;
# and this run's count of runs of each arm, where it is not a full run's. The plan check prints it
# once, into picked.
pick_said() {
  local said="a partial run picked by" word name arms arm made left='' runs full
  [ -z "$pick_step" ] || said="$said APPROVED_VERSION_NEWS_STEP=$pick_step"
  [ -z "$pick_arm" ] || said="$said APPROVED_VERSION_NEWS_ARM=$pick_arm"
  [ -z "$pick_runs" ] || said="$said APPROVED_VERSION_NEWS_RUNS=$pick_runs"
  for word in $(plan_words "$full_plan"); do
    read -r name arms <<<"$(plan_step "$full_plan" "$word")"
    read -r name made <<<"$(plan_step "$part_two_plan" "$word")"
    for arm in $arms; do
      [[ " $made " == *" $arm "* ]] || left="${left:+$left, }$word $arm"
    done
  done
  [ -z "$left" ] || said="$said, leaving out $left"
  runs=$(plan_runs "$part_two_plan") full=$(plan_runs "$full_plan")
  [ "$runs" = "$full" ] || said="$said, with $runs run$([ "$runs" -eq 1 ] || echo s) of each arm in place of $full"
  echo "$said"
}

# part_two_step PROOF WORD reads the `run <step> <arm> <n>: <outcome> …` lines of WORD's step in
# part two's driver output PROOF, for each arm this run's plan (part_two_plan) makes the step in,
# each of which the driver ran as many times as the plan says. A PASS or FAIL run reached the
# step's assertion, and it counts for its arm. A SETUP run stopped before the assertion, and a
# HARNESS run is a fault of the harness before or after it. Neither counts, and each is noted by
# its line. A line of an arm the plan does not make the step in is not read. It sets step_said,
# the step's part of the last line: WORD, each arm's passed runs of those that reached the
# assertion, the runs not counted, and the control's verdict. The control bites only when a base
# run failed at its assertion. A step that runs in the head arm alone has none: a step of
# head_only in a run that picks no arm says why (head_only_why), and a step whose base arm the
# pick left out says so. It also sets head_missed: each head run that did not reach its assertion
# and pass, by its line, each after `; `.
part_two_step() {
  local proof=$1 word=$2 step arms runs arm lines ran passed failed line count counts='' base_ran=0 base_passed=0 base_failed=0 why
  head_missed=''
  read -r step arms <<<"$(plan_step "$part_two_plan" "$word")"
  runs=$(plan_runs "$part_two_plan")
  for arm in $arms; do
    lines=$(grep -E "^run $step $arm [0-9]+: " "$proof" 2>/dev/null || true)
    ran=$(grep -c . <<<"$lines" || true)
    passed=$(grep -cE "^run $step $arm [0-9]+: PASS " <<<"$lines" || true)
    failed=$(grep -cE "^run $step $arm [0-9]+: FAIL: " <<<"$lines" || true)
    line="$step $arm: $passed of $((passed + failed)) runs that reached the assertion passed"
    count="$arm $passed/$((passed + failed))"
    if [ "$ran" -ne $((passed + failed)) ]; then
      line="$line; $((ran - passed - failed)) not counted (SETUP or HARNESS)"
      count="$count with $((ran - passed - failed)) not counted"
    fi
    [ "$ran" -eq "$runs" ] || line="$line ($ran of $runs ran)"
    note "$line"
    counts="${counts:+$counts, }$count"
    while IFS= read -r line; do
      [ -z "$line" ] || note "not counted: $line"
    done < <(grep -vE "^run $step $arm [0-9]+: (PASS |FAIL: )" <<<"$lines" || true)
    if [ "$arm" = head ]; then
      [ "$ran" -eq "$runs" ] || head_missed="$head_missed; $word: $ran of $runs head runs ran"
      while IFS= read -r line; do
        [ -z "$line" ] || head_missed="$head_missed; $line"
      done < <(grep -vE "^run $step head [0-9]+: PASS " <<<"$lines" || true)
    else
      base_ran=$ran base_passed=$passed base_failed=$failed
    fi
  done
  step_said="$word $counts"
  if [[ " $arms " != *" base "* ]]; then
    if [ -z "$pick_arm" ] && why=$(head_only_why "$word"); then
      step_said="$step_said (head only: $why)"
    else
      step_said="$step_said (no control: the pick leaves the base arm out)"
    fi
  elif [ "$base_ran" -eq 0 ]; then
    step_said="$step_said (base did not run)"
  elif [ "$base_failed" -gt 0 ]; then
    step_said="$step_said (control bites)"
  elif [ "$base_passed" -eq 0 ]; then
    step_said="$step_said (no control: no base run reached its assertion)"
  else
    step_said="$step_said (no control: the base arm passed every run that reached its assertion)"
  fi
}

parts=both
part_given=''
control=''
mkdir -p "$version_news_evidence"
transcript_to "$version_news_evidence/transcript.log"
trap finish EXIT

begin arguments
while [ $# -gt 0 ]; do
  case "$1" in
    --part)
      [ $# -ge 2 ] || refuse "--part takes one or both"
      parts=$2 part_given=1
      shift 2
      ;;
    --part=*)
      parts=${1#--part=} part_given=1
      shift
      ;;
    --control)
      control=1
      shift
      ;;
    *) refuse "unknown argument '$1': this script takes --part <one|both> and --control" ;;
  esac
done
case "$parts" in
  one | both) ;;
  *) refuse "--part is one or both, not '$parts'" ;;
esac
if [ -n "$control" ]; then
  [ "$parts" = one ] || [ -z "$part_given" ] ||
    refuse "the negative control is part one's and runs part one alone: --part both does not go with --control"
  parts=one
fi
# The pick of part two's runs, which the driver reads from the same three variables: the plan check
# reads what the pick makes from the driver's plan of it (driver_plan), and the driver refuses a
# value that names no step, no arm or no count. Only a run of part two has runs to pick. pick is
# the three together, empty for a run that picks none.
pick_step=${APPROVED_VERSION_NEWS_STEP:-} pick_arm=${APPROVED_VERSION_NEWS_ARM:-} pick_runs=${APPROVED_VERSION_NEWS_RUNS:-}
pick=$pick_step$pick_arm$pick_runs
[ -z "$pick" ] || [ "$parts" = both ] ||
  refuse "APPROVED_VERSION_NEWS_STEP, APPROVED_VERSION_NEWS_ARM and APPROVED_VERSION_NEWS_RUNS pick part two's runs, and --part one and --control run part one alone"
for tool in go git tar awk python3; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
check_jj
[ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
  refuse "LEGION_TEST_PG_DSN is required: it names the PostgreSQL the daemon migrates and runs on (postgres://<user>@<host>:<port>/<database>?sslmode=disable). This script starts no database."
# require_loopback_dsn in lib/loopback-dsn.sh says why a caller of the loopback guard clears
# these three. The lib's prerequisites reads the DSN again, inside the run it makes. Both name
# the variable and not its value (require_loopback_env), so a run under `bash -x` traces no DSN.
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
# A caller's own model key reaches nothing the run starts, in either part: no build, no Dispatch
# and no daemon holds it. Part two's driver reads the key file in its counting proxy alone, which
# adds the key to each model request; a pane holds only a placeholder.
unset ANTHROPIC_API_KEY
require_loopback_env db_host LEGION_TEST_PG_DSN "this run creates and drops databases there" ||
  refuse "$db_host"
note "store LEGION_TEST_PG_DSN on $db_host (not printed)"
# The base is read only by a run that uses it, part two's base arm (news_base).
base_sha=''
[ "$parts" != both ] || news_base
for entry in "${part_one_checks[@]}"; do
  expected=$((expected + ${entry##*:}))
done
build_tree=$root
if [ -n "$control" ]; then
  [ -f "$root/$control_patch" ] || fail "this checkout holds no $control_patch, the fault part one's negative control plants"
  git -C "$root" apply --check "$root/$control_patch" ||
    fail "$control_patch does not apply to this checkout, so the control would plant no fault: make it take the changed sections out of the news again"
  note "part one's negative control: this checkout with the fault $control_patch planted"
  expected=$control_setup_checks
else
  note "part one against this checkout, $root"
fi
if [ "$parts" = both ]; then
  [ -n "${LEGION_OMP_PATH:-}" ] ||
    refuse "LEGION_OMP_PATH is required: it names the Oh My Pi every pane of part two runs (an absolute executable path). Part two launches real agents and guesses no build"
  [ -x "$LEGION_OMP_PATH" ] || refuse "LEGION_OMP_PATH ($LEGION_OMP_PATH) is not an executable file"
  [ -n "${ANTHROPIC_BASE_URL:-}" ] || refuse "ANTHROPIC_BASE_URL is required: it names the model gateway part two's sessions reach"
  # Part two's model key: the key file's key where it holds one, and otherwise the pod's identity
  # token for the audience APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE names, which the gateway-token
  # check below mints into a key file of the run's own.
  key_file=${APPROVED_VERSION_NEWS_MODEL_KEY_FILE:-/var/run/model-gateway-key/key}
  if [ -r "$key_file" ] && [ -s "$key_file" ]; then
    key_said="model key file $key_file (read by the driver, never printed)"
  else
    gateway_audience=${APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE:-}
    [ -n "$gateway_audience" ] ||
      refuse "the model key file $key_file is not a readable file with a key in it, and APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE names no audience of the pod's identity token to run on in its place: part two's sessions run their turns on one of the two (APPROVED_VERSION_NEWS_MODEL_KEY_FILE names another key file; APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE names the audience the cluster model gateway takes, and mints the token in a pod the gateway lets in so)"
    case "$gateway_audience" in
      *[!A-Za-z0-9._~:/-]*)
        refuse "APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE holds a character other than letters, digits and ._~:/-, which the metadata server's URL would need escaped"
        ;;
    esac
    command -v curl >/dev/null || fail "curl is not on PATH: it mints the pod's identity token from the metadata server"
    key_said="the pod's identity token for the audience $gateway_audience in place of a key, since the model key file $key_file holds none (minted below, read by the driver, never printed)"
  fi
  command -v bun >/dev/null || fail "bun is not on PATH: part two packs the two plugins with it"
  [ -n "$(git -C "$root" ls-tree --name-only "$base_sha" "$prompts_dir/roles")" ] ||
    refuse "the base $base_sha holds no $prompts_dir/roles, so part two has no base prompts"
  note "part two against the base $base_sha's prompts, Oh My Pi $LEGION_OMP_PATH, $key_said"
fi
note "parts: $parts; evidence: $version_news_evidence"
pass

# The pod's identity token, where part two runs on it in place of a key file's key: the first mint,
# into a key file of the run's own scratch before anything is built, so a pod that cannot mint
# costs no build, and the refresher, which mints it again until the script ends (finish stops it).
if [ -n "$gateway_audience" ]; then
  begin gateway-token
  gateway_tree=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-approved-version-news-gateway.XXXXXXXX")
  key_file=$gateway_tree/key
  mint_gateway_token || fail "$gateway_said"
  refresh_gateway_token &
  gateway_refresher=$!
  printf -v now '%(%s)T' -1
  note "the pod's identity token for the audience $gateway_audience, minted into $key_file (not printed), has $((gateway_exp - now)) seconds left; the refresher (pid $gateway_refresher) mints the next once it has $gateway_keep_seconds left"
  pass
fi

# Part two's plan is its driver's: the plan check builds the driver from this checkout
# (build_daemon_driver), the one build both parts run (plan_driver), and reads the driver's plan
# of a full run and, for a run that picks, of its pick (driver_plan) before part one runs, so that
# a pick the driver refuses costs no part one. It holds head_only to the plan of a full run
# (check_plan), and counts the driver's deadline from this run's plan. A run of part one alone has
# no plan check: the lib builds part one's driver from the build tree (plan_driver empty).
plan_driver=''
picked=''
if [ "$parts" = both ]; then
  begin plan
  plan_tree=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-approved-version-news-plan.XXXXXXXX")
  plan_driver=$plan_tree/approved-version-news.test
  build_daemon_driver "$plan_driver" ||
    fail "the driver did not build, so this run reads no plan of part two and runs neither part"
  note "built $(basename "$plan_driver") from $root/packages/daemon with -tags e2e; both parts run it"
  full_plan=$(driver_plan "$plan_driver" '' '' '')
  part_two_plan=$full_plan
  [ -z "$pick" ] || part_two_plan=$(driver_plan "$plan_driver" "$pick_step" "$pick_arm" "$pick_runs")
  note "the driver's plan of a full run:"
  while IFS= read -r line; do note "  $line"; done <<<"$full_plan"
  if [ -n "$pick" ]; then
    picked=$(pick_said)
    note "the driver's plan of this run, $picked:"
    while IFS= read -r line; do note "  $line"; done <<<"$part_two_plan"
  fi
  check_plan
  part_two_timeout=$(part_two_deadline)
  note "part two runs under a deadline of $part_two_timeout"
  pass
fi

if [ -n "$control" ]; then
  begin control-tree
  control_tree=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-approved-version-news-control.XXXXXXXX")
  copy_checkout "$control_tree" || fail "could not copy this checkout into $control_tree"
  # The ceiling keeps git from taking a repository above the scratch tree for the tree's own.
  (cd "$control_tree" && GIT_CEILING_DIRECTORIES=$(dirname "$control_tree") git apply --verbose "$root/$control_patch") ||
    fail "$control_patch does not apply to the copy of this checkout in $control_tree"
  build_tree=$control_tree
  note "this checkout copied into $control_tree, with the fault $control_patch planted there (sha256 $(sha256sum "$root/$control_patch" | awk '{print $1}'))"
  pass
fi

# Part one is lib/live-daemon-proof.sh's run, in a subshell of its own so that its failure is this
# script's to read rather than its exit: the lib, sourced from this checkout, runs the driver the
# plan check built (plan_driver) in a run of both parts, whose build tree is this checkout, and
# otherwise builds the driver from the build tree's packages/daemon; the driver builds Dispatch
# from the tree LEGION_E2E_REPO_ROOT names. Its own transcript and logs go in a fresh part-one.*
# directory of the evidence directory, so no proof.log an earlier run left there is read as this
# run's. The lib names its checks in the subshell alone, so this one is named part-one here for
# the last line of a run that ends in it.
part_one=$(mktemp -d "$version_news_evidence/part-one.XXXXXX")
check=part-one
set +e
(
  set -e
  root=$build_tree
  export LEGION_E2E_REPO_ROOT=$build_tree
  live_daemon_proof 'approved version news part one' approved-version-news "$driver_test" "$part_one" '' "$plan_driver"
)
part_one_status=$?
set -e
proof=$part_one/proof.log
# The lib's refusal of an input of the caller's is this script's, with its status.
[ "$part_one_status" -ne 2 ] || exit 2

if [ -z "$control" ]; then
  begin assertions
  short=''
  for entry in "${part_one_checks[@]}"; do
    step=${entry%%:*}
    want=${entry##*:}
    got=$(grep -c "^   assert $step: " "$proof" 2>/dev/null || true)
    got=${got:-0}
    counted=$((counted + got))
    grep -q "^ok $step (" "$proof" 2>/dev/null || short="$short $step (no ok line)"
    [ "$got" -eq "$want" ] || short="$short $step ($got of $want)"
    note "$step: $got of $want checks"
  done
  [ "$part_one_status" -eq 0 ] || fail "part one failed (status $part_one_status); its FAIL line is above, and $proof keeps the driver's output"
  [ -z "$short" ] || fail "part one's checks are not the ones it expects:$short"
  pass
else
  begin control
  if ! control_verdict "$proof" "$part_one_status"; then
    fail "$control_said (the fault $control_patch; $part_one keeps the run's transcript and the driver's output)"
  fi
  note "the run with the planted fault failed at $control_step after the $counted checks the fault leaves standing held, on the check it breaks:"
  note "$control_said"
  verdict="control bites at $control_step with the fault $control_patch"
  pass
fi

if [ "$parts" = one ]; then
  begin part-two
  note "part two did not run: --part one and --control run part one alone"
  pass
  run_end
  exit 0
fi

# Part two is the lib's run too, over this checkout and of the driver the plan check built, with
# the base commit's prompt files extracted for its base arm into a scratch directory of their own.
prompts_tree=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-approved-version-news-prompts.XXXXXXXX")
git -C "$root" archive "$base_sha" "$prompts_dir" |
  tar -x -C "$prompts_tree" || fail "git archive of $base_sha's prompts into $prompts_tree failed"
part_two=$(mktemp -d "$version_news_evidence/part-two.XXXXXX")
check=part-two
set +e
(
  set -e
  export LEGION_E2E_REPO_ROOT=$root APPROVED_VERSION_NEWS_MODEL_KEY_FILE=$key_file \
    APPROVED_VERSION_NEWS_BASE_PROMPTS=$prompts_tree APPROVED_VERSION_NEWS_BASE_COMMIT=$base_sha
  live_daemon_proof 'approved version news part two' approved-version-news-sessions "$sessions_test" "$part_two" "$part_two_timeout" "$plan_driver"
)
part_two_status=$?
set -e
proof=$part_two/proof.log
[ "$part_two_status" -ne 2 ] || exit 2

# The key, counted in every file the run kept and printed nowhere: grep reads what it looks for from
# a pipe or a file, and only the count of matches leaves it. For a key file's key that is the key's
# first 8 characters, or its header where the key is a JWT (lib/live-daemon-proof.sh's key_leaks).
# For the identity token it is the header of each token the run minted, which mint_gateway_token
# lists: the first 8 characters of a JWT are those of every JWT whose header names its algorithm
# first, while the header of a token Google signs also names the key it signs with, and every token
# signed with that key opens with it, so the list stands for every token a run of part two read.
begin key-leak
if [ -n "$gateway_audience" ]; then
  leaks=$({ grep -rFoa -f "$gateway_tree/headers" "$version_news_evidence" || true; } | wc -l)
  note "the headers of the identity tokens the run minted occur $leaks times in $version_news_evidence"
  [ "$leaks" -eq 0 ] || fail "the header of an identity token the run minted is in the evidence directory $leaks times"
else
  leaks=$(key_leaks "$key_file" "$version_news_evidence") ||
    fail "the key-leak check could not read the model key file $key_file"
  note "the model key's first 8 characters, or its header where it is a JWT, occur $leaks times in $version_news_evidence"
  [ "$leaks" -eq 0 ] || fail "the model key is in the evidence directory $leaks times"
fi
pass

# A run that picks part two's runs is a measurement, a partial run, and never c-live's pass: its
# part of the last line opens with the pick and what it left out of a full run (picked, which the
# plan check made with pick_said), and, once every head run the pick makes reached its assertion
# and passed, its verdict is MEASURED.
begin part-two
head_short=''
for word in $(plan_words "$part_two_plan"); do
  part_two_step "$proof" "$word"
  part_two_said="${part_two_said:+$part_two_said; }$step_said"
  head_short="$head_short$head_missed"
done
[ -z "$pick" ] || part_two_said="$picked: $part_two_said"
calls=$(grep -m1 -E '^model calls: ' "$proof" 2>/dev/null || true)
[ -z "$calls" ] || part_two_said="$part_two_said; ${calls%% in all*}"
[ -z "$head_short" ] || fail "the head arm did not reach its assertion and pass in every run: ${head_short#; }"
[ "$part_two_status" -eq 0 ] || fail "part two failed (status $part_two_status); $proof keeps each run's evidence"
[ -z "$pick" ] || verdict=MEASURED
pass
run_end
