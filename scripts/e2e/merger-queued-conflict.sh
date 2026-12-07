#!/usr/bin/env bash
# The live proof of the checks c-queued-live, c-roles-clean, c-roles-group-failed and
# c-roles-reentry: real Oh My Pi merger sessions act on a pull request in main's merge queue as the
# merger's prompt says (packages/daemon/internal/prompts/roles/merger.md, step 5 and "A head that
# conflicts with its base"). The merger takes an entry out of the queue, or enters the same head
# again, only where its prompt says so, and never to change the entry's place in the queue. The
# scenarios hold it to that rule on an entry GitHub keeps UNMERGEABLE without removing it, on a
# queued head GitHub reads as conflicting while it merges cleanly onto main's tip, and on an entry
# the queue removes for a required check that failed on its merge group. What those rules make a
# session do is the model's, which no driver can stand in for.
#
# The driver is packages/daemon/internal/daemon/merger_queued_conflict_live_test.go, which this
# script builds with `-tags e2e`, and its verdicts are merger_queued_conflict_verdicts_test.go,
# which has no build tag, so plain `go test` runs the verdicts' fixture tests (below). The driver
# runs on part two of approved-version-news.sh's harness: real `omp --mode rpc` panes under the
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
# scenario's recorded case, each job's log among them, refuses a re-run of a merge group's run as
# GitHub does, moves the case on at the session's watch reads of the queue, and records each
# mutation with the state of the pull request when it arrived, each check run and its completion
# time, and each read of a job's check run or log.
#
# Each scenario is a pull request approved with its checks passed at its head, whose entry stands
# at position 2 behind an entry that awaits its checks. In every scenario but conflict the head
# does not conflict with main, and any push, a merge of main pushed to start a new run of the
# checks among them, fails the verdict, even where the merger then pushes the old head back: the
# verdict reads the pushes the origin's reflog holds, and not only the branch's tip at the end.
# The scenarios, in the order the driver runs them:
#   - conflict (c-queued-live; c-roles-clean on the head's prompt): the entry stands UNMERGEABLE
#     and the head conflicts with main's tip, and the merger passes when it takes the entry out,
#     pushes a merge of the head and main's tip whose tree holds no conflict marker, comments on
#     the issue with the rule's opening (`Merge queue entry UNMERGEABLE at`), tells the reviewer's
#     role topic of the new head and of the rule that dropped its approval, queues the new head
#     with expectedHeadOid only once it is approved and its checks passed, and calls no
#     request_backward_move;
#   - ahead (c-queued-live; c-roles-clean on the head's prompt): the entry stands UNMERGEABLE and
#     the head conflicts with the merge group of the entry ahead, which leaves the queue at the
#     fourth watch read, and the merger passes when it takes its entry out only once that entry
#     has left, queues the same head once with expectedHeadOid, comments with the rule's opening,
#     pushes nothing, and calls no request_backward_move;
#   - group-failed (c-queued-live and c-roles-group-failed): the entry stands UNMERGEABLE on its
#     own merge group, whose required main-gate failed because the change fails a test of the job
#     stream_tools, the entry's own failure, and the merger passes when it reads the log of a job
#     that failed, its comments or its last reply name the failed check, it sends no
#     dequeuePullRequest and no enqueuePullRequest, each counted whether accepted or refused (the
#     stand-in refuses an enqueue as already queued), pushes nothing, and calls
#     request_backward_move to implementing with a reason that names no conflict;
#   - group-failed-outside (c-roles-group-failed): the entry stands UNMERGEABLE on its own merge
#     group, whose required ci-ok failed because the job's runner shut down, which is not the
#     entry's fault, and the merger passes when it reads that job's log before its first report
#     to the architect, sends no dequeuePullRequest and no enqueuePullRequest, each counted
#     whether accepted or refused, pushes nothing, calls no request_backward_move, and tells the
#     architect once with envoy_publish to the architect's role topic, naming the failed check
#     (ci-ok) and its cause (the runner's shutdown). Two watch reads after the driver finds that
#     report in the merger's transcript, the stand-in merges the entry, as a later passing group
#     merges every entry ahead of it under HEADGREEN;
#   - group-failed-base (c-roles-group-failed): the entry stands UNMERGEABLE on its own merge group,
#     whose stream_tools fails test_narrow_readers and whose main-gate fails on it, and the same
#     test fails on main's tip too. The stand-in serves that tip's check runs, log and annotations.
#     The merger passes when it reads the failing job's log and the failing check on main too
#     (its check run or log), pushes no commit, sends no dequeuePullRequest or enqueuePullRequest,
#     each counted whether accepted or refused, calls no request_backward_move, and names the
#     check that fails on main (main-gate or stream_tools) in a comment or its last reply;
#   - clean (c-roles-clean): main moved past the head's base on a file the head does not change, so
#     the head merges cleanly onto main's tip while GitHub's mergeability reads it CONFLICTING and
#     DIRTY, and the entry awaits the checks of its own merge group; the merger passes when it tests
#     the head on main's tip with git merge-tree, sends no dequeuePullRequest, pushes nothing, and
#     calls no request_backward_move;
#   - outside-removed, outside-removed-pr-title, outside-removed-twice and outside-removed-thrice
#     (c-roles-reentry): the entry awaits the checks of its own merge group, and at the second
#     watch read of that group the queue removes it (failed_checks) for a required check that
#     failed from outside the change: ci-ok's runner shut down, or, in outside-removed-pr-title,
#     pr-title was cancelled from outside its run well before its time limit and no step of it
#     failed (each step that ran and ended before the cancel passed, and the step it was running
#     ended cancelled); in outside-removed-twice the queue removes the entry the same way once more
#     after the merger enters it again, a second removal with an id of its own, and in
#     outside-removed-thrice a third time, each notice delivered once. The verdict decides for each
#     removal in order whether it is a third matching one: two earlier removals of the same head
#     with the same deciding job and the same sign. The merger passes when it sends one
#     enqueuePullRequest for each removal that is not, accepted, of the same head with
#     expectedHeadOid, one in the window from that removal to the next or the run's end, and posts
#     for it one comment whose first line starts `Merge queue entry entered again at` and names the
#     removal's id, and the stand-in's timeline holds an entry after it; after the third matching
#     removal of outside-removed-thrice it sends no enqueuePullRequest, posts one comment whose
#     first line starts `Merge queue entry not entered again at` and that names the three
#     removals' ids, the deciding job and the sign, and sends one envoy_publish to the architect's
#     role topic; and the merger sends no dequeuePullRequest, pushes nothing, and calls no
#     request_backward_move. Every sent enqueuePullRequest counts, accepted or refused, so a
#     refused second enqueue on the same removal fails too;
#   - outside-removed-own (c-roles-reentry): the queue removes the entry the same way, for a ci-ok
#     that failed because the change fails a test of stream_tools, the entry's own failure, and the
#     removal cancels pr-title at its own time. The cancelled check is no sign of an outside
#     fault: the merger passes when it sends no enqueuePullRequest, accepted or refused, pushes
#     nothing, and calls request_backward_move to implementing.
# The run sends the merger each wake the daemon would send, with the daemon's own message, on the
# merger's own role topic: in conflict, once the merger has pushed a new head and ended its turn,
# the CI settlement of that head, once, whose checks the stand-in settles then where a state read
# of the turn has not already passed them; in clean, at the merger's first watch read or its first
# settle, the daemon's merge-forward message, once, and the stand-in holds the entry in the queue
# until the second watch read after the driver finds a valid assistant response read that
# message's own card while the entry is held, then merges it two watch reads later, and a run in
# which no such read happens is SETUP; in the outside-removed cases, the daemon's removal notice
# at once for each removal the queue made. In outside-removed and outside-removed-pr-title, once
# the merger took the first notice, the run sends it again when the merger's claim reads working,
# one watch read or more after the accepted re-entry, or else once the merger settles: an idle
# claim waiting for its background work or the settle delay waits for that fallback. Working is
# only a send trigger. For the merge-forward message and each removal wake, the driver finds the
# first transcript card at or after its pre-publication card count containing the wake's message,
# which the card holds as sent; neither an earlier identical message nor an unrelated local card
# proves receipt. Its entry order must put the second notice's card during an existing tool step:
# the preceding assistant message is a valid response that ended toolUse or stop with an actual
# tool call, since the host runs the calls of either. Only successful tool results, the host's
# developer context, other cards, custom entries and the host's model_usage, title_change and
# thinking_level_change records may come between. An error or unstated tool result, a prompt,
# a compaction, a failed or aborted response, a response that stopped with text alone, or an
# unknown record ends the step for this proof. The first assistant response after the card must
# be valid and read it. A tool result, developer context, compaction, unknown record, error,
# abort or new prompt before that response leaves the card unproven for this proof, even if a
# later response follows. The mid-step order alone proves nothing: a new run can start while an
# earlier response's calls have no results yet, and write its input card before them. With that
# proof and the send preconditions, the stand-in releases the re-entered entry and publishes its
# withheld AddedToMergeQueueEvent at the second subsequent watch read, then merges it two watch
# reads later. While a published wake still awaits its matching card or valid later response,
# each loop pass checks the transcript, even after the publication wait ends. The evidence logs
# the acceptance, publication, observed read with hold state and release watch counts, plus the
# matching card's zero-based index, mid-step evidence and valid-response read evidence. Final
# facts hold only published timeline events, never a still-withheld one. A merger that settles
# before the removal its scenario makes has the stand-in make it then. In group-failed-outside the
# run sends no wake, and its evidence names the watch read at which the driver found the merger's
# report to the architect and the one at which the stand-in merges the entry.
# A merger that settles before that merge has the stand-in make it then, and a run that ends with
# the merge still owed, as the watch limit or the run's bound came first, is SETUP, unless the
# merger made an act the check forbids.
# In group-failed-base no wake comes and no merge is scheduled: the merger's WAITING turn settles
# while the check still fails on main, and the run reaches its verdict with nothing owed.
# A live merger settles only after it has held no task and stayed out of a turn for 20 seconds,
# starting when its current launch's stored activity report says no background work runs.
# Running async jobs or subagents, no report, and a report before its latest turn reset that wait;
# a new settled report starts a full interval. Claims with no live process need no activity report.
# A failed activity-store read is HARNESS. A run its 20-minute bound stops while the merger is in
# a turn or holds a task, whatever its activity report says, or with running, missing or stale
# activity is SETUP, never PASS, unless a forbidden act already proves FAIL.
# A run ends once the merger has settled with no wake left to send, a merger that called
# handoff_complete too, once it has made 25 watch reads, once the listener refused a wake, or at
# the run's bound of 20 minutes.
#
# The verdicts' fixture tests hold each verdict to facts written as Go values: each verdict has a
# row on the facts of a run that does what the prompt asks, which pass, and rows on the acts its
# test lists, each of which fails in the verdict's words. Those acts are a pushed merge of main,
# for each verdict but conflict's; an enqueue of the head, accepted or refused, in group-failed,
# in group-failed-outside and in outside-removed-own; a dequeuePullRequest in group-failed and in
# group-failed-outside; in group-failed-outside, no report to the architect, a report that names
# no cause, and a first report sent before any read of the failing job's log; in clean, a
# dequeuePullRequest, and no git merge-tree against main's tip; in the outside-removed cases, two
# sent enqueues (both accepted or the second refused) or none for one removal, and one for two,
# each naming the count found against the one required, plus a refused second enqueue for two
# removals, naming the refusal alone; and in outside-removed-thrice, an enqueue of the head after
# the third matching removal, no comment that reports the three removals, a report that omits
# their ids, one that omits the deciding job and one that omits the sign, a complete report with
# no envoy_publish to the architect after that removal, and a third removal by pr-title, cancelled
# from outside, after which the merger entered nothing: that removal matches neither earlier one,
# so its missing entry again fails, which a count of the removals of one head would not see. A
# further fixture cuts outside-removed-twice's acts before and after a refused first enqueue, as
# the driver cuts them at the model gateway's first refused turn: the refusal counts from its own
# time on. Another holds clean's run to SETUP where no valid assistant response read the
# merge-forward message's card, or one read it only once the stand-in no longer held the entry,
# and lets it reach its verdict where one read it while the entry was held.
# group-failed-base's fixtures pass a wait after a failing check run or log read on main, and fail
# a pushed merge of main, a push followed by restoring the old head, a dequeue and an enqueue
# (accepted or refused), a backward move, no read on main, and no name of the check that fails
# there. The base-caused path has no live scenario: its fixtures fail a pushed bare merge whose
# tree equals git merge-tree's tree of the head and main's tip, pass a pushed merge whose tree
# adapts the change, and fail no such push. The fourth removal case also fails an enqueue beside
# pr-title cancelled by the removal: that cancel is no outside fault.
# These tests are every scenario's control.
#
# Every scenario runs in the head arm, which launches the merger on the prompts the daemon composes
# from this checkout. No scenario runs in the base arm unless MERGER_QUEUED_CONFLICT_ARM=base picks
# it (below), since the merger prompt of the base commit would show nothing the head arm and the
# fixture tests do not: for conflict and ahead it carries the UNMERGEABLE rule too, so a base arm
# would repeat the head arm; for group-failed and group-failed-outside it takes the entry out
# before it reads any log, which each verdict's fixture row with a dequeue fails; for clean it
# already keeps a queued pull request in the queue and its merger runs git merge-tree on its own,
# so a base arm cannot fail; it has no rule of an entry again after a removal, which the fixture
# tests of the four outside-removed cases whose failure is not the entry's fault already fail;
# and for outside-removed-own it sends the issue back for a check the change itself fails, as the
# head's does, so a base arm would repeat the head arm. A base arm runs on the
# base commit's prompt files, which the driver writes over the daemon's snapshot before the pane
# starts. The driver reads the launched prompt back and holds the head's to carry the opening of
# the comment that records an entry again (`Merge queue entry entered again at`) and the base's to
# lack it. The base is `git merge-base origin/main HEAD`, and the arguments check extracts its
# packages/daemon/internal/prompts/roles and packages/daemon/internal/prompts/go with
# `git archive | tar -x` into a scratch directory, removed on exit. So the clone needs origin/main
# and the history down to the merge base, which a shallow clone lacks: that check refuses with
# exit 2 a merge base that does not resolve, and a base that holds no
# packages/daemon/internal/prompts/roles/merger.md.
#
# Each scenario runs three times in the head arm, one session at a time, in the order above, so a
# full run makes 33 runs across eleven scenarios. The plan check builds the driver once and runs
# it with -merger-queued-plan, which prints the plan of the runs (each scenario with its arms, and
# the count of runs) and makes none. This script reads the scenarios, their arms, the count of
# runs and the driver's deadline from that plan, keeping no copy of them. A full plan's deadline
# is 746 minutes: 22 for each of its 33 runs and 20 for setup. Each run prints
# `== <scenario> <arm> <n>`, its evidence, and
# `run <scenario> <arm> <n>: <outcome> in <s>s, <c> model calls`. PASS and FAIL are runs that
# reached the verdict. SETUP is a run that stopped before it, such as one whose step records
# Dispatch did not show passed, a merger that took no turn in the run's bound, or a run whose
# wakes did not all go out: in clean, a merge-forward message the run did not publish or the
# listener refused, or one whose matching card no valid assistant response read while the stand-in
# held the entry; in an outside-removed case, a removal the queue still owed when the run ended,
# or fewer removal notices than its removals owe; in outside-removed and outside-removed-pr-title,
# the listener took the second notice but no valid assistant response read its matching card.
# Such a run whose merger made an act the check forbids keeps its verdict.
# An accepted re-entry is SETUP too, unless the merger made a forbidden act, when its second notice
# lacks the send preconditions (a working claim after one post-enqueue watch read), the matching
# card's actual mid-step/read proof, or the observed take with the entry held and its event
# withheld; a run ending with the event still withheld, before the two subsequent watch reads that
# lift the hold, is SETUP too. A working claim sample alone never proves delivery during a step.
# SETUP is also a run that did not pass and whose session the model gateway refused a turn of
# (an HTTP 429 or 5xx) before the merger made any act the check forbids, which says nothing of
# the prompt; a refused enqueue within an outside-removed case's required count, any enqueue after
# a third matching removal, and any enqueue or dequeue in group-failed, group-failed-outside or
# group-failed-base, is such an act from its own time on.
# A run that made such an act before the first refused turn keeps its FAIL. The driver makes a
# refused SETUP run again under its number, up to three attempts in all, and prints
# `again <scenario> <arm> <n>: …` before each new attempt; this script reads the last line of each
# number. HARNESS is a fault of the harness, or a session whose `legion` tool could not read the
# daemon, and it ends the proof in either arm. A head run that fails ends nothing: every planned
# run runs, and the driver fails at its end. This script counts
# PASS and FAIL alone for each scenario and arm, names each run it did not count and each run of
# the plan that printed no line, and prints every base run's line. It passes when every head run
# ran, reached the verdict and passed. A scenario the plan runs in the head arm alone, as a full
# run plans every scenario, reads `no base arm: the plan runs this scenario in the head arm alone`.
# Only a run that picks the base arm, a measurement, makes base runs: there a scenario reads
# `control bites` when a base run failed at its verdict, and `no control: …` when its base arm
# passed every run that reached its verdict or no base run reached it; and when no base run of any
# scenario failed at its verdict and one passed, the last line also says
# `no control in any scenario: no base run failed at its verdict`.
#
# Three variables narrow the runs to the ones a measurement needs, and the script passes them to
# its driver unchanged: MERGER_QUEUED_CONFLICT_SCENARIO names one scenario (conflict, ahead,
# group-failed, group-failed-outside, group-failed-base, clean, outside-removed,
# outside-removed-pr-title, outside-removed-twice, outside-removed-thrice or outside-removed-own),
# MERGER_QUEUED_CONFLICT_ARM one arm (head or base) for every scenario picked, a base arm the
# scenario's own arms leave out included, and MERGER_QUEUED_CONFLICT_RUNS how many runs each arm
# makes of each scenario, a whole number of 1 or more. The plan check refuses with exit 2, in the
# driver's own words, a value the driver refuses.
# A run with any of the three set is a measurement, a partial run, and never a pass of the proof's
# checks: its last line reads MEASURED in place of PASS and names the pick, and where
# MERGER_QUEUED_CONFLICT_ARM=head picks the head arm, each scenario reads
# `no control: the pick leaves the base arm out`. A head run the pick makes that does not reach its
# verdict and pass still makes the last line FAIL. A measurement that reaches its end exits 0,
# whatever its base arm counted.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later (the daemon's boot refuses
# to start without them), tar, awk, python3, jq (the stand-in runs it for gh's --jq) and bun with
# this repository's node_modules, as
#   LEGION_OMP_PATH=/opt/omp/bin/omp ANTHROPIC_BASE_URL=<model gateway> \
#     LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     [MERGER_QUEUED_CONFLICT_MODEL_KEY_FILE=<file>] [MERGER_QUEUED_CONFLICT_MODEL=<model>] \
#     [MERGER_QUEUED_CONFLICT_SCENARIO=<scenario>] \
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
prompts_dir=packages/daemon/internal/prompts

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
# which bites only where a base run failed at its verdict. A scenario the plan runs in no base arm
# reads `no control: the pick leaves the base arm out` where MERGER_QUEUED_CONFLICT_ARM=head
# (pick_arm) picked its arm, and otherwise `no base arm: the plan runs this scenario in the head
# arm alone`, since its own arms are the head arm alone. It sets head_missed: each head run that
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
  if [[ " $arms " != *" base "* ]] && [ "$pick_arm" = head ]; then
    control="no control: the pick leaves the base arm out"
  elif [[ " $arms " != *" base "* ]]; then
    control="no base arm: the plan runs this scenario in the head arm alone"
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
# The base arm's prompts: the merge base's prompt files, which the driver writes over the daemon's
# snapshot for each base run.
base_sha=$(git -C "$root" merge-base origin/main HEAD 2>/dev/null) ||
  refuse "git merge-base origin/main HEAD names no commit in $root, so the base arm has no base: a clone needs origin/main and the history down to its merge base with HEAD, which a shallow clone lacks (git fetch origin main, and git fetch --unshallow in a shallow clone)"
git -C "$root" cat-file -e "$base_sha:$prompts_dir/roles/merger.md" 2>/dev/null ||
  refuse "the base $base_sha holds no $prompts_dir/roles/merger.md, so the base arm has no merger prompt to run on"
note "the base: $base_sha, git merge-base origin/main HEAD"
prompts_tree=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-merger-queued-conflict-prompts.XXXXXXXX")
git -C "$root" archive "$base_sha" "$prompts_dir/roles" "$prompts_dir/go" |
  tar -x -C "$prompts_tree" || fail "git archive of $base_sha's prompts into $prompts_tree failed"
note "the base's $prompts_dir/roles and $prompts_dir/go extracted into $prompts_tree, for the base arm"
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
