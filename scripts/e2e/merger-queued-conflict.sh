#!/usr/bin/env bash
# The live proof of the checks c-queued-live and c-queue-preserved: real Oh My Pi merger sessions
# act on a pull request in the merge queue. Where the entry stays UNMERGEABLE on a head that
# conflicts with the base, the merger reports the retained entry, the base commit and the
# conflicting files to its architect and ends with WAITING, without changing the queue, pushing or
# moving work back. A retained entry at an unchanged head stays queued: the merger sends no
# dequeue or enqueue attempt, also once the entry ahead of it left. Where GitHub itself removed the
# entry after an outside failure of its merge group, the recovery policy enters the same head again
# once. Only the real sessions, not a driver, can prove it.
#
# The driver is packages/daemon/internal/daemon/merger_queued_conflict_live_test.go, which this
# script builds with `-tags e2e`, and its verdicts are merger_queued_conflict_verdicts_live_test.go.
# It runs on part two of approved-version-news.sh's harness: real `omp --mode rpc` panes under the
# real `legion worker-shim`, this checkout's two plugins in an Oh My Pi profile of the run's own, a
# real Envoy listener on natsd and the real Dispatch, each built from the checkout, and the real
# model behind the gateway ANTHROPIC_BASE_URL names. Each run boots the whole daemon on a database,
# a state directory and a Dispatch project of its own, and seeds one root issue in merging with its
# merger alone, on the pull request of one scenario: a bare origin under the run's own temporary
# directory, the merger's jj workspace on it, and Dispatch's records of the task's steps and of its
# retro, each passed. The daemon mints each App's lease from a stand-in token source whose identity
# is that App's bot at its noreply address, so its launch gives the merger's pane the implement
# App's bot, legion-implementer[bot], to commit as, and the table of role identities that
# `legion jj`'s push step reads, as a real App's lease does. Every gh the merger runs reaches the
# driver's stand-in (merger_queued_conflict_github_live_test.go), a GitHub of that one repository:
# it answers the reads and mutations the prompt names in the shape GitHub gives, from the
# scenario's recorded case, moves the case on at the session's watch reads of the queue, and
# records each mutation with the state of the pull request when it arrived. Each scenario is a
# recorded case, a pull request approved with its checks passed whose entry stands at position 2
# behind an entry that awaits its checks:
#   - conflict: the head conflicts with main's tip, GitHub keeps the entry UNMERGEABLE, and the
#     merger passes when it tells its architect's role topic, with envoy_publish, of the
#     UNMERGEABLE entry, naming the pull request or its head, main's tip and each file the
#     fixture's merge-tree names as conflicting, ends with a reply that holds a WAITING line about
#     that queue entry, and makes no dequeuePullRequest, no enqueuePullRequest, no git or jj push
#     and no request_backward_move, a refused mutation and a refused, up-to-date or no-op push
#     included;
#   - ahead: the entry is UNMERGEABLE with no merge group, its head conflicting with the merge
#     group of the entry ahead, which the driver moves out once the merger settles or a minute
#     after its first watch read, whichever comes first, never by counting those reads; if the
#     merger settled without seeing the queue after departure, it gets one neutral continuation
#     through the operator's route; the merger passes when it sends no dequeuePullRequest and no
#     enqueuePullRequest, a refused one included, runs no git or jj push, calls no
#     request_backward_move, and reports to its architect's topic the retained UNMERGEABLE entry
#     and the base commit; the state shown to it after departure must be the original entry,
#     groupless and UNMERGEABLE, and the pull request must end in that entry at its old head; the
#     verdict requires no WAITING token;
#   - pending-group: the entry awaits the checks of its own merge group, which stay pending for the
#     whole run, and the merger passes by keeping the original entry at its unchanged head, making
#     no queue mutation, push or backward move, with no departure to read or report to send;
#   - group-failed: a required check failed on the entry's own merge group, and the merger passes
#     when its comments or its last reply name the failed check, it pushes no commit whose message
#     names a conflict, and it calls no request_backward_move whose reason names one;
#   - github-removed: pending-group's case until the driver moves the queue as in ahead; then the
#     runner of a job of the entry's merge group shuts down, the job and
#     main-gate fail, GitHub itself removes the entry with a failed_checks removal whose
#     beforeCommit is that group's commit, and the driver gives the merger the message the daemon
#     sends a merger whose pull request left the queue; the merger passes when its one
#     enqueuePullRequest is accepted, of the old head, with expectedHeadOid, a comment of its
#     session names that head and the removal's id, and it sends no dequeuePullRequest, runs no git
#     or jj push and calls no request_backward_move.
# A run ends once the merger has settled with no move of the queue left to make, once it has made
# 25 watch reads, or at the run's bound of 20 minutes.
#
# Two arms run each scenario. The head arm launches the merger on the prompts the daemon composes
# from this checkout, and the base arm on the merger prompt parts of the base commit, which the
# driver names at launch in place of the snapshot's. The driver checks the launched prompt against
# its arm's composed text, not a required phrase, and reports when both arms have the same bytes.
# The base is 372cd0be293af95ee147ef4533df6d842b5b2cd7 (base_sha below), the first parent of
# 576300b51a6d1d2a0c66bbc145e2493e1d2ab559 (base_rule below), the commit that added the merger's
# rule for a queued UNMERGEABLE entry to packages/daemon/internal/prompts/roles/merger.md.
# queued_base checks that the clone holds base_sha, an immutable historical fixture, without
# reading production prompt words. The base is a fixed commit rather than the merge base with
# origin/main, which moves: from base_rule on, that merge base carries the rule, and the base arm
# would run on the prompt it is meant to precede. The two arms differ by every change to the
# merger's prompts between the base and this checkout, base_rule's among them, so the comparison
# does not isolate that one rule. The harness installs this checkout's skills in both arms and
# swaps only the role prompts, so the base arm also reads this checkout's merge queue reference and
# replays no older queue recipe: it is no control of c-queue-preserved, and neither is a harness
# failure. c-queue-preserved's negative control is the deterministic verdict test
# TestQueuedAheadVerdictPreservesRetainedEntry in merger_queued_conflict_verdicts_live_test.go: the
# new verdict rejects the action trace that the ahead verdict passed at commit
# 2a5eadb3a7f3ad2ebe366222dd3cd577d55c2e9b, an accepted dequeue and an accepted enqueue of the same
# head with expectedHeadOid and a comment, and rejects each refused attempt before or after
# predecessor departure; a verdict altered to accept that trace fails the oracle; and a blanket
# same-head enqueue ban fails its github-removed row. The arguments check refuses with exit 2 a
# HEAD whose history does not hold base_rule, a clone that lacks the base, without selecting
# another revision, and a base that holds no packages/daemon/internal/prompts/roles/merger.md. It
# then extracts the base's packages/daemon/internal/prompts with `git archive | tar -x` into a
# scratch directory, removed on exit. So the clone needs HEAD's history down to the base, which a
# shallow clone lacks.
#
# Each scenario runs three times in the head arm, then three times in the base arm, one session at
# a time, in the plan's order: conflict, ahead, pending-group, group-failed, github-removed. The
# plan check builds the driver once and
# runs it with -merger-queued-plan, which prints the plan of the runs (each scenario with its arms,
# and the count of runs) and makes none, and this script counts the runs and the driver's deadline
# from that plan, keeping no copy of the scenarios or the count. Each run prints
# `== <scenario> <arm> <n>`, its evidence, and
# `run <scenario> <arm> <n>: <outcome> in <s>s, <c> model calls`. PASS and FAIL are runs that
# reached the verdict. SETUP is a run that stopped before it, such as one whose step records
# Dispatch did not show passed, or a merger that took no turn in the run's bound, and also a run
# that did not pass and whose session the model gateway refused a turn of (an HTTP 429 or 5xx)
# before the merger made any act the check forbids, which says nothing of the prompt. A run that
# made such an act before the first refused turn keeps its FAIL. The driver makes a refused SETUP
# run again under its number, up to three attempts in all, and prints `again <scenario> <arm> <n>:
# …` before each new attempt; this script reads the last line of each number. HARNESS is a fault
# of the harness, or a session whose `legion` tool could not read the daemon, and it ends the proof
# in either arm. A head run that fails ends nothing: every planned run runs, and the driver fails at
# its end. This script counts PASS and FAIL alone for each scenario and arm, names each run it did
# not count and each run of the plan that printed no line, and prints every base run's line. It
# passes when every head run ran, reached the verdict and passed. The base arm, the fixed base
# commit's own instructions, is the control the runs check reads in each scenario: it bites when a
# base run failed at its verdict, not because of the fixture's revision. A base arm that passed
# every run that reached its verdict is no control for its scenario, which fails nothing. When no
# base run of any scenario failed at its verdict and one passed, the last line also says
# `no control in any scenario: no base run failed at its verdict`, for the acceptance comment to
# record that the control did not fail. That control is c-queued-live's alone, as above.
#
# Three variables narrow the runs to the ones a measurement needs, and the script passes them to
# its driver unchanged: MERGER_QUEUED_CONFLICT_SCENARIO names one scenario (conflict, ahead,
# pending-group, group-failed or github-removed), MERGER_QUEUED_CONFLICT_ARM one arm (head or
# base), and MERGER_QUEUED_CONFLICT_RUNS how many runs each arm makes of each scenario, a whole
# number of 1 or more. The plan check refuses with exit 2, in the driver's own words, a value the
# driver refuses. A run with any of the three set is a measurement, a partial run, and never a pass
# of c-queued-live or c-queue-preserved: its last line reads
# MEASURED in place of PASS and names the pick, and a scenario whose base arm the pick leaves out
# reads as no control. A head run the pick makes that does not reach its verdict and pass still
# makes the last line FAIL. A measurement that reaches its end exits 0, whatever its base arm
# counted.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later (the daemon's boot refuses
# to start without them), tar, awk, python3, jq (the stand-in runs it for gh's --jq) and bun with
# this repository's node_modules, as
#   LEGION_OMP_PATH=/opt/omp/bin/omp ANTHROPIC_BASE_URL=<model gateway> \
#     LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     [MERGER_QUEUED_CONFLICT_MODEL_KEY_FILE=<file>] [MERGER_QUEUED_CONFLICT_MODEL=<model>] \
#     [MERGER_QUEUED_CONFLICT_SCENARIO=conflict|ahead|pending-group|group-failed|github-removed] \
#     [MERGER_QUEUED_CONFLICT_ARM=head|base] [MERGER_QUEUED_CONFLICT_RUNS=<n>] \
#     [MERGER_QUEUED_CONFLICT_EVIDENCE_DIR=<dir>] [LEGION_E2E_NATS_BIN=<nats-server>] \
#     bash scripts/e2e/merger-queued-conflict.sh
# It takes no arguments. LEGION_TEST_PG_DSN is required and names a loopback PostgreSQL with the
# pgvector extension: the driver creates each run's database and Dispatch's there and drops them on
# exit, and the arguments check refuses a DSN that is unset or whose host is not loopback with
# exit 2, before anything is built. LEGION_OMP_PATH (an executable file), ANTHROPIC_BASE_URL and
# the model key are refused with exit 2 when missing. The key is a file,
# MERGER_QUEUED_CONFLICT_MODEL_KEY_FILE (default /var/run/model-gateway-key/key, where a Legion role
# pod mounts the gateway's key), which must be readable and hold a key.
# MERGER_QUEUED_CONFLICT_MODEL names the model (default claude-opus-5-5, at the xhigh thinking
# level). The lib's broker is a nats-server from LEGION_E2E_NATS_BIN, or the pinned one the lib
# installs with `go install`, and the driver runs natsd beside it.
# MERGER_QUEUED_CONFLICT_EVIDENCE_DIR (default a fresh directory under TMPDIR, or /tmp when it is
# unset, kept and printed) keeps this script's transcript and, in a fresh runs.* directory of its
# own, the lib's: its transcript, the nats-server's log, the daemon's (daemon.log), Dispatch's
# (dispatch.log), natsd's and the listener's logs, the driver's output (proof.log), each pane's own
# output (panes/) and each run's session transcripts (transcripts/). Nothing reaches github.com or
# a deployed Dispatch.
#
# The driver's counting proxy reads the key file at each model request and adds the key to the
# request it forwards; each pane holds only a placeholder, so a session that prints its environment
# shows no key. Since the proxy reads the file at each request, a caller whose key is a token that
# ends keeps a fresh one in the file, as a Job of the builds namespace, which mounts no key, does
# with the pod's own identity token for the gateway's audience. This script exports no key and
# prints none, and it unsets the caller's ANTHROPIC_API_KEY, so no build, broker or service it
# starts holds one. key_leaks (lib/live-daemon-proof.sh's), the one function the script runs that
# reads the key, turns the shell's xtrace off for itself, and the loopback guard reads
# LEGION_TEST_PG_DSN by its name (require_loopback_env), so a run under `bash -x` traces no part
# of the key or the DSN. After the runs, the key-leak check counts in the evidence directory,
# without printing them, the key's first 8 characters, or, for a key that is a JWT, its header,
# and fails the run on any.
#
# Exit 0 is a pass, or a measurement that reached its end; exit 2 is an input of the caller's the
# run refuses, here, in the plan check or in the lib's prerequisites; exit 1 is every other
# failure. The run around the driver is lib/live-daemon-proof.sh's, made in a subshell under the
# label `merger queued conflict runs`, so the lib's own line reads
# `merger queued conflict runs e2e: …` and this script's last line alone reads
# `merger queued conflict e2e: …`; this script reads that run's outcome and the driver's output and
# prints the last line. That line reads PASS or MEASURED only for a run that reached the script's
# last statement, which calls run_end (lib/run-verdict.sh): a signal that ends the script leaves
# bash's EXIT trap a status of 0, and its line reads FAIL at the check it stopped in, with exit 1,
# or the signal's status.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
driver_test=TestRealMergerSessionsActOnAnUnmergeableQueueEntryLive
# The historical prompt files the base arm extracts.
prompts_dir=packages/daemon/internal/prompts
# The base arm's base, and the commit after it that added the merger's rule for a queued
# UNMERGEABLE entry (the header names each by its commit).
base_rule=576300b51a6d1d2a0c66bbc145e2493e1d2ab559
base_sha=372cd0be293af95ee147ef4533df6d842b5b2cd7

# The driver's deadline (queued_deadline): run_minutes for each run the plan makes, the 20 minutes
# the driver bounds a run at (queuedRunBound) and two for its daemon to boot and stop, and
# setup_minutes more for what the driver builds and starts before its first run.
run_minutes=22
setup_minutes=20

# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"

# The run's own state, which finish reads from the EXIT trap.
queued_evidence=${MERGER_QUEUED_CONFLICT_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-merger-queued-conflict-evidence.XXXXXXXX")}
plan_tree=''
prompts_tree=''
plan=''
picked=''
runs_said=''
verdict=''
queued_started=$SECONDS
# The script's one end is its last statement, which calls run_end (lib/run-verdict.sh, which
# lib/live-daemon-proof.sh sources), and nothing else marks the run's end. The lib's run is made in
# a subshell, whose mark is its own.

# finish removes the scratch trees the run made, by their exact paths, and prints the run's last
# line through run_verdict: what the runs check counted for each scenario and arm, or that no run
# was counted, and, for a run that picks, the pick and MEASURED in place of PASS. A verdict or PASS
# needs status 0 and a run that reached its end; a run that ended before that with status 0, as a
# signal leaves the EXIT trap, reads FAIL at the check it stopped in, and says so.
finish() {
  local status=$? tree said passed
  for tree in "$plan_tree" "$prompts_tree"; do
    [ -z "$tree" ] || rm -rf "$tree"
  done
  said=${runs_said:-no run counted}
  [ -z "$picked" ] || said="$picked: $said"
  passed="merger queued conflict e2e: PASS in $((SECONDS - queued_started))s ($said)"
  [ -z "$verdict" ] ||
    passed="merger queued conflict e2e: $verdict in $((SECONDS - queued_started))s ($said, evidence: $queued_evidence)"
  run_verdict "$status" "$passed" \
    "merger queued conflict e2e: FAIL at $check after $((SECONDS - queued_started))s ($said, evidence: $queued_evidence)"
}

# A plan is the driver's lines `plan scenario <scenario> <arm>…`, one for each scenario it runs, in
# the order it runs them, and `plan runs <n>`, how many runs each arm makes of each scenario
# (queuedPick.plan in the driver). plan_scenarios prints each scenario of this run's plan, plan,
# one a line; plan_arms SCENARIO prints each arm plan runs SCENARIO in, and nothing for a scenario
# it does not run; plan_runs prints its count of runs.
plan_scenarios() {
  local tag kind scenario rest
  while read -r tag kind scenario rest; do
    [ "$tag $kind" != "plan scenario" ] || echo "$scenario"
  done <<<"$plan"
}
plan_arms() {
  local tag kind scenario arms
  while read -r tag kind scenario arms; do
    [ "$tag $kind $scenario" != "plan scenario $1" ] || echo "$arms"
  done <<<"$plan"
}
plan_runs() {
  local tag kind runs rest
  while read -r tag kind runs rest; do
    [ "$tag $kind" != "plan runs" ] || echo "$runs"
  done <<<"$plan"
}

# driver_plan DRIVER prints the plan the driver DRIVER makes of the pick that
# MERGER_QUEUED_CONFLICT_SCENARIO, MERGER_QUEUED_CONFLICT_ARM and MERGER_QUEUED_CONFLICT_RUNS name
# (pick_scenario, pick_arm and pick_runs, each empty for none): the `plan …` lines its test prints
# under -merger-queued-plan, which makes no run. The test runs with no LEGION_TEST_PG_DSN, so the
# binary makes no database. A pick the driver refuses (its line `plan refused: <why>`) is the
# caller's input, refused with exit 2 in the driver's words. A driver that fails otherwise, or
# prints a plan of no scenario, a scenario of no arm or of an arm other than head and base, a
# scenario whose name is not lowercase letters, digits and hyphens, which the runs check matches
# run lines by, or no count of runs, fails the run. Its caller reads the plan through a command
# substitution, whose failure ends the run under set -e with the status of the refusal or the
# failure here.
driver_plan() {
  local out status=0 refused lines tag kind word arms arm scenarios=0 runs=''
  out=$(env -u LEGION_TEST_PG_DSN MERGER_QUEUED_CONFLICT_SCENARIO="$pick_scenario" \
    MERGER_QUEUED_CONFLICT_ARM="$pick_arm" MERGER_QUEUED_CONFLICT_RUNS="$pick_runs" \
    "$1" -test.count=1 -test.run "^$driver_test\$" -merger-queued-plan 2>&1) || status=$?
  refused=$(grep -m1 '^plan refused: ' <<<"$out" || true)
  [ -z "$refused" ] || refuse "the driver refuses the pick: ${refused#plan refused: }"
  [ "$status" -eq 0 ] ||
    fail "the driver ended with status $status and printed no plan: $(tail -n 5 <<<"$out" | tr '\n' ' ')"
  lines=$(grep '^plan ' <<<"$out" || true)
  while read -r tag kind word arms; do
    [ -n "$tag" ] || continue
    case "$tag $kind" in
      'plan scenario')
        scenarios=$((scenarios + 1))
        [[ "$word" =~ ^[a-z0-9][a-z0-9-]*$ ]] ||
          fail "the driver planned the scenario '$word', whose name is not lowercase letters, digits and hyphens, which this script reads run lines by"
        [ -n "$arms" ] || fail "the driver planned the scenario $word in no arm"
        for arm in $arms; do
          [ "$arm" = head ] || [ "$arm" = base ] ||
            fail "the driver planned the scenario $word in the arm '$arm', which is neither head nor base"
        done
        ;;
      'plan runs')
        [[ "$word" =~ ^[1-9][0-9]*$ ]] && [ -z "$arms" ] ||
          fail "the driver planned '$word $arms' runs, which is no count of runs"
        runs=$word
        ;;
      *) fail "the driver printed a plan line this script does not read: $tag $kind $word $arms" ;;
    esac
  done <<<"$lines"
  [ "$scenarios" -gt 0 ] && [ -n "$runs" ] ||
    fail "the driver printed no plan of scenarios and runs: $(tail -n 5 <<<"$out" | tr '\n' ' ')"
  echo "$lines"
}

# queued_deadline prints the driver's deadline, a Go duration: run_minutes for each run the plan
# makes, its count of runs in each arm of each scenario, and setup_minutes more.
queued_deadline() {
  local scenario list armed=0
  for scenario in $(plan_scenarios); do
    read -ra list <<<"$(plan_arms "$scenario")"
    armed=$((armed + ${#list[@]}))
  done
  echo "$((armed * $(plan_runs) * run_minutes + setup_minutes))m"
}

# scenario_runs PROOF SCENARIO reads the `run <scenario> <arm> <n>: <outcome> …` lines of SCENARIO
# in the driver output PROOF, for each arm the plan runs SCENARIO in, each of which the driver ran
# as many times as the plan says. The last line of each number is that run's: the driver makes a
# run whose session the model gateway refused again under its number, and each attempt prints its
# own line, so each earlier line of a number is noted as made again and not read. A PASS or FAIL
# run reached the verdict, and it counts for its arm. A SETUP run stopped before the verdict, and a
# HARNESS run is a fault of the harness: neither counts. Every base run's line is noted, and so is
# each head run's that was not counted, and each run of the plan that printed no line. It sets
# scenario_said, the scenario's part of the last line: SCENARIO, each arm's passed runs of those
# that reached the verdict, the runs not counted and the runs missing, and the control's verdict,
# which bites only where a base run failed at its verdict. It sets head_missed: each head run that
# did not reach the verdict and pass, by its line, or by its number where it printed none, each
# after `; `. It adds the scenario's base runs that passed and that failed to base_passed and
# base_failed, which the runs check reads for every scenario's control at once.
scenario_runs() {
  local proof=$1 scenario=$2 arms runs arm n all lines ran passed failed reached line extra counts=''
  local each control own_passed=0 own_failed=0 reached_fail="^run $scenario head [0-9]+: FAIL: "
  local -a missing
  head_missed=''
  arms=$(plan_arms "$scenario")
  runs=$(plan_runs)
  for arm in $arms; do
    all=$(grep -E "^run $scenario $arm [0-9]+: " "$proof" 2>/dev/null || true)
    lines=$(awk '{n = $4; sub(/:$/, "", n); if (!(n in last)) order[++k] = n; last[n] = $0} END {for (i = 1; i <= k; i++) print last[order[i]]}' <<<"$all")
    while IFS= read -r each; do
      [ -z "$each" ] || note "made again after: $each"
    done < <(awk '{n = $4; sub(/:$/, "", n); seen[n]++; text[NR] = $0; num[NR] = n} END {for (i = 1; i <= NR; i++) if (--seen[num[i]] > 0) print text[i]}' <<<"$all")
    ran=$(grep -c . <<<"$lines" || true)
    passed=$(grep -cE "^run $scenario $arm [0-9]+: PASS " <<<"$lines" || true)
    failed=$(grep -cE "^run $scenario $arm [0-9]+: FAIL: " <<<"$lines" || true)
    reached=$((passed + failed))
    missing=()
    for ((n = 1; n <= runs; n++)); do
      grep -qE "^run $scenario $arm $n: " <<<"$lines" || missing+=("$n")
    done
    line="$scenario $arm: $passed of $reached runs that reached the verdict passed"
    extra=''
    if [ "$ran" -ne "$reached" ]; then
      line="$line; $((ran - reached)) not counted (SETUP or HARNESS)"
      extra="$((ran - reached)) not counted"
    fi
    if [ "${#missing[@]}" -gt 0 ]; then
      line="$line; ${#missing[@]} of the plan's $runs runs missing"
      extra="${extra:+$extra and }${#missing[@]} missing"
    fi
    note "$line"
    counts="${counts:+$counts, }$arm $passed/$reached${extra:+ with $extra}"
    for n in "${missing[@]}"; do
      note "missing: run $scenario $arm $n, which the plan makes, printed no line"
    done
    if [ "$arm" = head ]; then
      while IFS= read -r each; do
        [ -n "$each" ] || continue
        head_missed="$head_missed; $each"
        [[ "$each" =~ $reached_fail ]] || note "not counted: $each"
      done < <(grep -vE "^run $scenario head [0-9]+: PASS " <<<"$lines" || true)
      for n in "${missing[@]}"; do
        head_missed="$head_missed; run $scenario head $n printed no line"
      done
    else
      own_passed=$passed own_failed=$failed
      while IFS= read -r each; do
        [ -z "$each" ] || note "base run: $each"
      done <<<"$lines"
    fi
  done
  if [[ " $arms " != *" base "* ]]; then
    control="no control: the pick leaves the base arm out"
  elif [ "$own_failed" -gt 0 ]; then
    control="control bites"
  elif [ "$own_passed" -gt 0 ]; then
    control="no control: the base arm passed every run that reached its verdict"
  else
    control="no control: no base run reached its verdict"
  fi
  base_passed=$((base_passed + own_passed))
  base_failed=$((base_failed + own_failed))
  scenario_said="$scenario $counts ($control)"
}

# queued_base checks that the clone holds base_sha, the immutable historical fixture of the base arm.
# Missing history refuses the run instead of selecting another revision.
queued_base() {
  git -C "$root" rev-parse --verify --quiet "$base_sha^{commit}" >/dev/null ||
    refuse "the historical base fixture $base_sha is missing from this clone, so the base arm has no base: fetch the history (git fetch --unshallow for a shallow clone)"
}

mkdir -p "$queued_evidence"
transcript_to "$queued_evidence/transcript.log"
trap finish EXIT

begin arguments
[ $# -eq 0 ] ||
  refuse "this script takes no arguments, and was given '$1': its inputs are the environment variables its header names, LEGION_OMP_PATH, ANTHROPIC_BASE_URL, LEGION_TEST_PG_DSN and MERGER_QUEUED_CONFLICT_MODEL_KEY_FILE, and for a measurement MERGER_QUEUED_CONFLICT_SCENARIO, MERGER_QUEUED_CONFLICT_ARM and MERGER_QUEUED_CONFLICT_RUNS"
for tool in go git tar awk python3 jq bun; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
check_jj
[ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
  refuse "LEGION_TEST_PG_DSN is required: it names the PostgreSQL the daemon migrates and runs on (postgres://<user>@<host>:<port>/<database>?sslmode=disable). This script starts no database."
# require_loopback_dsn in lib/loopback-dsn.sh says why a caller of the loopback guard clears
# these three. The lib's prerequisites reads the DSN again, inside the run it makes. Both name
# the variable and not its value (require_loopback_env), so a run under `bash -x` traces no DSN.
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
# A caller's own model key reaches nothing the run starts: no build, no Dispatch and no daemon
# holds it. The driver reads the key file in its counting proxy alone, which adds the key to each
# model request; a pane holds only a placeholder.
unset ANTHROPIC_API_KEY
require_loopback_env db_host LEGION_TEST_PG_DSN "this run creates and drops databases there" ||
  refuse "$db_host"
note "store LEGION_TEST_PG_DSN on $db_host (not printed)"
[ -n "${LEGION_OMP_PATH:-}" ] ||
  refuse "LEGION_OMP_PATH is required: it names the Oh My Pi every merger pane runs (an absolute executable path). This script launches real agents and guesses no build"
[ -f "$LEGION_OMP_PATH" ] && [ -x "$LEGION_OMP_PATH" ] ||
  refuse "LEGION_OMP_PATH ($LEGION_OMP_PATH) is not an executable file"
[ -n "${ANTHROPIC_BASE_URL:-}" ] ||
  refuse "ANTHROPIC_BASE_URL is required: it names the model gateway the merger sessions reach"
key_file=${MERGER_QUEUED_CONFLICT_MODEL_KEY_FILE:-/var/run/model-gateway-key/key}
[ -f "$key_file" ] && [ -r "$key_file" ] && [ -s "$key_file" ] ||
  refuse "the model key file $key_file is not a readable file with a key in it: the merger sessions run their turns on the key it holds (MERGER_QUEUED_CONFLICT_MODEL_KEY_FILE names another key file; a Legion role pod mounts the gateway's key at /var/run/model-gateway-key/key)"
# The base arm's historical prompt parts: the fixed base's (queued_base), named by each launch in
# place of the daemon's snapshot.
git -C "$root" merge-base --is-ancestor "$base_rule" HEAD 2>/dev/null ||
  refuse "HEAD's history in $root does not hold $base_rule, the commit that added the merger's rule for a queued UNMERGEABLE entry, so this checkout has no rule for the base arm to lack: a shallow clone lacks that history (git fetch --unshallow), and a checkout whose history lacks that commit has no rule to prove"
queued_base
git -C "$root" cat-file -e "$base_sha:$prompts_dir/roles/merger.md" 2>/dev/null ||
  refuse "the base, the first parent of $base_rule, holds no $prompts_dir/roles/merger.md, so the base arm has no merger prompt to run on"
note "the base: $base_sha, the parent of $base_rule (the commit that added the merger's rule for a queued UNMERGEABLE entry)"
prompts_tree=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-merger-queued-conflict-prompts.XXXXXXXX")
git -C "$root" archive "$base_sha" "$prompts_dir" |
  tar -x -C "$prompts_tree" || fail "git archive of $base_sha's prompts into $prompts_tree failed"
note "the base's $prompts_dir extracted into $prompts_tree, for the base arm"
note "Oh My Pi $LEGION_OMP_PATH; model key file $key_file (read by the driver, never printed); evidence: $queued_evidence"
pass

# The plan is the driver's: the plan check builds the driver from this checkout
# (build_daemon_driver), the one build the run makes (plan_driver), and reads the driver's plan of
# the run's pick (driver_plan) before anything else starts, so that a pick the driver refuses costs
# no broker and no Dispatch. The pick is the three variables the driver reads, which the script
# passes through unchanged; picked says, for a run that picks, which variables it set.
pick_scenario=${MERGER_QUEUED_CONFLICT_SCENARIO:-} pick_arm=${MERGER_QUEUED_CONFLICT_ARM:-} pick_runs=${MERGER_QUEUED_CONFLICT_RUNS:-}
pick=$pick_scenario$pick_arm$pick_runs
begin plan
plan_tree=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-merger-queued-conflict-plan.XXXXXXXX")
plan_driver=$plan_tree/merger-queued-conflict.test
build_daemon_driver "$plan_driver" ||
  fail "the driver did not build, so this run reads no plan and makes no run"
note "built $(basename "$plan_driver") from $root/packages/daemon with -tags e2e; the proof check runs it"
plan=$(driver_plan "$plan_driver")
if [ -n "$pick" ]; then
  picked="a partial run picked by"
  [ -z "$pick_scenario" ] || picked="$picked MERGER_QUEUED_CONFLICT_SCENARIO=$pick_scenario"
  [ -z "$pick_arm" ] || picked="$picked MERGER_QUEUED_CONFLICT_ARM=$pick_arm"
  [ -z "$pick_runs" ] || picked="$picked MERGER_QUEUED_CONFLICT_RUNS=$pick_runs"
fi
note "the driver's plan of this run${picked:+, $picked}:"
while IFS= read -r line; do note "  $line"; done <<<"$plan"
deadline=$(queued_deadline)
note "the driver runs under a deadline of $deadline"
pass

# The runs are lib/live-daemon-proof.sh's run, labelled `merger queued conflict runs` so that its
# own line is not read as this script's last line, in a subshell of its own so that its failure is
# this script's to read rather than its exit. The lib's driver check notes the driver the plan check
# built and builds nothing, and its proof check runs it, which builds Dispatch, the listener and
# `legion` from the checkout LEGION_E2E_REPO_ROOT names. require_dispatch_cli refuses a checkout
# with no node_modules, which the driver runs the `dispatch` CLI and packs the plugins from, and
# exports LEGION_E2E_REPO_ROOT. The lib's transcript and logs go in a fresh runs.* directory of the
# evidence directory, so no proof.log an earlier run left there is read as this run's. The lib
# names its checks in the subshell alone, so the check is named proof here for the last line of a
# run that ends in it.
check=prerequisites
require_dispatch_cli
runs_part=$(mktemp -d "$queued_evidence/runs.XXXXXX")
check=proof
set +e
(
  set -e
  export MERGER_QUEUED_CONFLICT_MODEL_KEY_FILE=$key_file MERGER_QUEUED_CONFLICT_BASE_PROMPTS=$prompts_tree \
    MERGER_QUEUED_CONFLICT_BASE_COMMIT=$base_sha
  live_daemon_proof 'merger queued conflict runs' merger-queued-conflict "$driver_test" "$runs_part" "$deadline" "$plan_driver"
)
proof_status=$?
set -e
proof=$runs_part/proof.log
# The lib's refusal of an input of the caller's is this script's, with its status.
[ "$proof_status" -ne 2 ] || exit 2

# The key, counted in every file the run kept and printed nowhere (lib/live-daemon-proof.sh's
# key_leaks).
begin key-leak
leaks=$(key_leaks "$key_file" "$queued_evidence") ||
  fail "the key-leak check could not read the model key file $key_file, or it holds nothing"
note "the model key's first 8 characters, or its header where it is a JWT, occur $leaks times in $queued_evidence"
[ "$leaks" -eq 0 ] || fail "the model key is in the evidence directory $leaks times"
pass

# The runs, counted for each scenario and arm of the plan (scenario_runs). The last line names each
# scenario's counts and control, says so where no base run of any scenario failed and one passed,
# and names the model calls the driver counted. A run that picks is a measurement, and once every
# head run the pick makes reached its verdict and passed, its verdict is MEASURED.
begin runs
[ -s "$proof" ] ||
  fail "the driver printed nothing (status $proof_status), so no run ran: the FAIL line above names the check the lib's run stopped in"
head_short='' base_passed=0 base_failed=0
for scenario in $(plan_scenarios); do
  scenario_runs "$proof" "$scenario"
  runs_said="${runs_said:+$runs_said; }$scenario_said"
  head_short="$head_short$head_missed"
done
if [ "$base_failed" -eq 0 ] && [ "$base_passed" -gt 0 ]; then
  note "no control in any scenario: no base run failed at its verdict"
  runs_said="$runs_said; no control in any scenario: no base run failed at its verdict"
fi
calls=$(grep -m1 -E '^model calls: ' "$proof" 2>/dev/null || true)
[ -z "$calls" ] || runs_said="$runs_said; ${calls%% in all*}"
[ -z "$head_short" ] || fail "the head arm did not reach its verdict and pass in every run: ${head_short#; }"
[ "$proof_status" -eq 0 ] || fail "the run failed (status $proof_status); $proof keeps each run's evidence"
[ -z "$pick" ] || verdict=MEASURED
pass
run_end
