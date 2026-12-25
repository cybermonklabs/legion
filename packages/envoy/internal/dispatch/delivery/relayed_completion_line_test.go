package delivery

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
)

const acceptedRelayLine = "dispatch delivery: relayed PR-checks completion accepted"

type acceptedRelay struct {
	runID      int64
	attempt    int
	conclusion string
}

func (r *checksRig) requireStoredCompletion(id int64, kind DeliveryRunKind, attempt int, done time.Time, conclusion DeliveryRunConclusion, when string) {
	r.t.Helper()
	stored, found := readStoredRun(r.t, r.ctx, r.pool, r.settings.DeployRepo, id)
	if !found || stored.run.Kind != kind || stored.run.RunAttempt == nil || *stored.run.RunAttempt != attempt ||
		stored.run.CompletedAt == nil || !stored.run.CompletedAt.Equal(done) || stored.run.Conclusion == nil || *stored.run.Conclusion != conclusion {
		r.t.Fatalf("%s: run %d is stored as %+v (found %v), want %s attempt %d completed at %s (%s)",
			when, id, stored.run, found, kind, attempt, describeMoment(&done), conclusion)
	}
}

func (r *checksRig) acceptedRelaySteps(observe func(step string, accepted *acceptedRelay)) {
	r.t.Helper()
	const relayed, deployed, replayed = 9961, 9962, 9963
	created := checksStart.Add(-2 * time.Hour)
	first, second := relayRowsAttempt(created, 1), relayRowsAttempt(created, 2)
	secondJobs := fmt.Sprintf("GET /repos/%s/actions/runs/%d/attempts/2/jobs", r.settings.DeployRepo, relayed)

	running, runningJobs := r.runningAnswer(relayed, created, second)
	r.github.put(relayed, running, runningJobs)
	r.github.take()
	requireAsked(r.t, "the intake's handling of attempt 2's in_progress envelope", r.relayEnvelopeAs("line-in-progress", relayed, 2, "in_progress"))
	observe("attempt 2's in_progress envelope", nil)

	answer, jobs := r.completedAnswer(relayed, created, second)
	r.github.put(relayed, answer, jobs)
	r.github.take()
	requireAsked(r.t, "the intake's handling of attempt 2's completed envelope", r.relayEnvelopeAs("line-completed", relayed, 2, "completed"), secondJobs)
	if why := r.completedMismatch(relayed, second); why != "" {
		r.t.Fatalf("after attempt 2's completed envelope: %s", why)
	}
	observe("attempt 2's completed envelope on the live intake", &acceptedRelay{runID: relayed, attempt: 2, conclusion: string(second.conclusion)})

	requireAsked(r.t, "a second handling of attempt 2's completed envelope", r.relayEnvelopeAs("line-completed", relayed, 2, "completed"), secondJobs)
	if why := r.completedMismatch(relayed, second); why != "" {
		r.t.Fatalf("after a second handling of attempt 2's completed envelope: %s", why)
	}
	observe("a second handling of attempt 2's completed envelope, whose run write committed on the first", nil)

	requireAsked(r.t, "attempt 2's completed envelope in a new delivery", r.relayEnvelopeAs("line-completed-again", relayed, 2, "completed"), secondJobs)
	if why := r.completedMismatch(relayed, second); why != "" {
		r.t.Fatalf("after attempt 2's completed envelope in a new delivery: %s", why)
	}
	observe("attempt 2's completed envelope in a new delivery, equal to the ordered row, which the order refuses", nil)

	answer, jobs = r.completedAnswer(relayed, created, first)
	r.github.put(relayed, answer, jobs)
	r.github.take()
	requireAsked(r.t, "the intake's handling of attempt 1's stale completed envelope", r.relayEnvelopeAs("line-older-attempt", relayed, 1, "completed"))
	if why := r.completedMismatch(relayed, second); why != "" {
		r.t.Fatalf("after attempt 1's stale completed envelope: %s", why)
	}
	observe("a completed envelope of attempt 1, whose snapshot the order refuses under attempt 2", nil)

	earlier := second
	earlier.done, earlier.conclusion = second.done.Add(-time.Minute), DeliveryRunConclusionSuccess
	answer, jobs = r.completedAnswer(relayed, created, earlier)
	r.github.put(relayed, answer, jobs)
	r.github.take()
	requireAsked(r.t, "the intake's handling of an earlier completion of attempt 2", r.relayEnvelopeAs("line-earlier-completion", relayed, 2, "completed"), secondJobs)
	r.requireStoredCompletion(relayed, DeliveryRunKindPRChecks, 2, second.done, second.conclusion, "after an earlier completion of attempt 2")
	observe("a completed envelope of attempt 2 whose earlier completion the order refuses under the later one", nil)

	deployDone := created.Add(10 * time.Minute)
	deploy, deployJobs := checksRunAnswer(r.settings.DeployRepo, r.settings.DeployWorkflowPath, deployed, 1, created, created, &deployDone)
	deploy["event"], deploy["head_branch"], deploy["pull_requests"] = "push", "main", []map[string]any{}
	r.github.put(deployed, deploy, deployJobs)
	r.github.take()
	deployRead := fmt.Sprintf("GET /repos/%s/actions/runs/%d", r.settings.DeployRepo, deployed)
	requireAsked(r.t, "the intake's handling of the deploy workflow's completed envelope", r.relayEnvelopeAs("line-deploy", deployed, 1, "completed"),
		deployRead, deployRead+"/jobs")
	r.requireStoredCompletion(deployed, DeliveryRunKindDeploy, 1, deployDone, DeliveryRunConclusionSuccess, "after the deploy workflow's completed envelope")
	observe("a completed envelope of the deploy workflow", nil)

	replayDone := created.Add(30 * time.Minute)
	answer, jobs = checksRunAnswer(r.settings.DeployRepo, r.settings.PRChecksWorkflowPath, replayed, 1, created, created, &replayDone)
	r.github.put(replayed, answer, jobs)
	payloads := listenerPayloads(r.t, checksDeliveryBody(r.t, answer, "completed"))
	if len(payloads) != 1 {
		r.t.Fatalf("the listener relayed %d envelopes of run %d's completion, want one", len(payloads), replayed)
	}
	raw, err := json.Marshal(payloads[0])
	if err != nil {
		r.t.Fatal(err)
	}
	replayJobs := fmt.Sprintf("GET /repos/%s/actions/runs/%d/attempts/1/jobs", r.settings.DeployRepo, replayed)
	replay := func(what string) {
		r.t.Helper()
		oweEnvelope(r.t, r.ctx, r.pool, "line-owed", ciResultsSubject(r.settings.PRChecksWorkflowPath, "completed"), string(raw), "an earlier store failed")
		r.github.take()
		failed, err := r.reconcile.replayOwedDeliveries(r.ctx, &r.settings, time.Now(), true, nil)
		if err != nil || len(failed) != 0 {
			r.t.Fatalf("%s = %d failures, %v; want it applied", what, len(failed), err)
		}
		if owed := owedCount(r.t, r.ctx, r.pool); owed != 0 {
			r.t.Fatalf("%d envelopes are still owed after %s, want none", owed, what)
		}
		requireAsked(r.t, what, r.github.take(), replayJobs)
		r.requireCompleted(replayed, 1, replayDone)
	}
	replay("the replay of run 9963's owed completion")
	observe("the replay of run 9963's owed completed envelope", &acceptedRelay{runID: replayed, attempt: 1, conclusion: "success"})
	replay("a second replay of run 9963's owed completion, owed again after its run write committed")
	observe("a second replay of run 9963's owed completed envelope, whose run write committed on the first", nil)
}

func acceptedLineMismatch(record slog.Record, repo string, want acceptedRelay) string {
	var got [][2]string
	record.Attrs(func(attr slog.Attr) bool {
		got = append(got, [2]string{attr.Key, attr.Value.Resolve().String()})
		return true
	})
	wanted := [][2]string{{"repo", repo}, {"run_id", strconv.FormatInt(want.runID, 10)}, {"run_attempt", strconv.Itoa(want.attempt)}, {"conclusion", want.conclusion}}
	if record.Level != slog.LevelInfo || !slices.Equal(got, wanted) {
		return fmt.Sprintf("a %s line with %v, want an INFO line with exactly %v, in that order", record.Level, got, wanted)
	}
	return ""
}

type acceptedLines struct {
	t       *testing.T
	records *logtest.Recorder
	repo    string
	seen    int
}

func (l *acceptedLines) require(step string, accepted *acceptedRelay) {
	l.t.Helper()
	all := l.records.Records()
	var lines []slog.Record
	for _, record := range all[l.seen:] {
		if record.Message == acceptedRelayLine {
			lines = append(lines, record)
		}
	}
	l.seen = len(all)
	want := 0
	if accepted != nil {
		want = 1
	}
	if len(lines) != want {
		l.t.Fatalf("%s wrote %d %q lines %v, want %d", step, len(lines), acceptedRelayLine, lines, want)
	}
	if accepted == nil {
		return
	}
	if why := acceptedLineMismatch(lines[0], l.repo, *accepted); why != "" {
		l.t.Fatalf("%s wrote %s", step, why)
	}
}

// TestDeliveryRelayedCompletionAcceptedWritesOneLine (R1): each completed PR-checks envelope whose
// completion its own ordered run write stores (upsertCheckRun) writes one INFO line,
// acceptedRelayLine, with repo, run_id, run_attempt and conclusion in that order, as the envelope
// names them (acceptedRelaySteps): attempt 2's completed envelope of run 9961 on the live intake,
// and the owed completed envelope of run 9963 on the reconcile's replay, whose run no earlier
// handling wrote. Neither reads the run from GitHub: each reads only the jobs of the attempt it
// names. The controls write none: attempt 2's in_progress envelope; a second handling of attempt
// 2's completed delivery, and a second replay of run 9963's delivery, owed again, each after its run
// write committed; attempt 2's completion again in a new delivery, equal to the ordered row, which
// the order refuses, as over an ordered row it stores only a later completion; a
// completed envelope of attempt 1, which the order refuses under attempt 2; a completed envelope of
// attempt 2 whose earlier completion the order refuses under the later one; and a completed run of
// the deploy workflow (run 9962). Each refused control of attempt 2 finds the row at that attempt,
// completed, and reads its jobs, so the row reads completed and still no line comes: the line comes
// from the write, not from a read of the row. The intake's and the reconcile's loggers write to one
// recorder.
func TestDeliveryRelayedCompletionAcceptedWritesOneLine(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	var records logtest.Recorder
	logger := slog.New(&records)
	tuningFor(t).log = logger
	rig.reconcile.log = logger
	lines := acceptedLines{t: t, records: &records, repo: rig.settings.DeployRepo}
	rig.acceptedRelaySteps(lines.require)
}

func (r *checksRig) restoreAtTheNextRunInsert(run DeliveryRun) {
	r.t.Helper()
	var conclusion *string
	if run.Conclusion != nil {
		c := string(*run.Conclusion)
		conclusion = &c
	}
	for _, statement := range []string{
		`create table relay_restore_snapshot as select repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at,
			created_at, completed_at, conclusion, url, head_branch, event, run_attempt from delivery_runs with no data`,
		`create function relay_restore_refused() returns trigger language plpgsql as $restore$
		declare
			restored relay_restore_snapshot;
		begin
			delete from relay_restore_snapshot returning * into restored;
			if found then
				execute $frozen$` + releaseBeforeUpsertRun + `$frozen$
				using restored.repo, restored.run_id, restored.kind, restored.pr_number, restored.head_sha, restored.head_commit_at,
					restored.started_at, restored.created_at, restored.completed_at, restored.conclusion, restored.url,
					restored.head_branch, restored.event, restored.run_attempt;
			end if;
			return null;
		end $restore$`,
	} {
		if _, err := r.pool.Exec(r.ctx, statement); err != nil {
			r.t.Fatalf("make the previous release's restore of run %d: %v", run.RunID, err)
		}
	}
	if _, err := r.pool.Exec(r.ctx, `insert into relay_restore_snapshot values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
		run.Repo, run.RunID, string(run.Kind), run.PRNumber, run.HeadSHA, run.HeadCommitAt, run.StartedAt, run.CreatedAt, run.CompletedAt,
		conclusion, run.URL, run.HeadBranch, run.Event, run.RunAttempt); err != nil {
		r.t.Fatalf("hold attempt %s of run %d for the previous release's restore: %v", describeCount(run.RunAttempt), run.RunID, err)
	}
	if _, err := r.pool.Exec(r.ctx, `create trigger relay_restore_refused after insert on delivery_runs
		for each statement execute function relay_restore_refused()`); err != nil {
		r.t.Fatalf("arm the previous release's restore of run %d: %v", run.RunID, err)
	}
}

func (r *checksRig) endRestore() bool {
	r.t.Helper()
	var held int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from relay_restore_snapshot`).Scan(&held); err != nil {
		r.t.Fatalf("read whether the previous release's restore ran: %v", err)
	}
	for _, statement := range []string{
		`drop trigger relay_restore_refused on delivery_runs`,
		`drop function relay_restore_refused()`,
		`drop table relay_restore_snapshot`,
	} {
		if _, err := r.pool.Exec(r.ctx, statement); err != nil {
			r.t.Fatalf("remove the previous release's restore: %v", err)
		}
	}
	return held == 0
}

// TestDeliveryRelayedCompletionRefusedThenRestoredWritesNoLine (R4): acceptedRelayLine is written
// only by the handling whose own ordered run write stores the completion, never from a read of the
// row. The previous build's five-minute listing stores attempt 2 of run 9971 completed, with its
// jobs and proof and no order columns (previousBuildPoll). An envelope of attempt 2 whose completion
// is a minute earlier then reaches the intake: on a row no ordered write stored, an envelope
// completion earlier than the stored one is not newer (checkRunNewer), so its write changes nothing,
// the intake reads attempt 2's numbered jobs, as the row holds that attempt completed, and writes no
// line. A second delivery of it reaches the intake while a statement-level AFTER INSERT trigger on
// delivery_runs runs the release before's run statement (releaseBeforeUpsertRun) once, with that
// earlier completion, at the end of the intake's ordered insert, after the order refused and before
// the intake rereads the row. delivery_runs_keep_newer_check_run keeps that write, as the row holds
// no order (rule 3 acts only on an ordered row): the row then holds the very completion the envelope
// names, and the intake reads attempt 2's jobs but writes no line, as its own write was refused. A
// second handling of each refused delivery, while the row holds the completion it names, finds its
// receipts, changes no row and writes no line. Attempt 2's later completion, in a new delivery, is
// newer than the unordered row: its write stores it, orders the row and writes its line, and a
// second handling of that delivery changes no row and writes no line. Last, the same restore is
// armed on the ordered row and the earlier completion arrives in a new delivery: the order refuses
// the intake's write, and the trigger skips the release before's (rule 3: a write of the stored
// attempt that names no order and changes a run fact of an ordered row, not its first completion),
// so the row keeps the later completion and its order, the intake reads attempt 2's jobs, and no
// line is written. The trigger is the only seam; storetest.Open gives each test its own database,
// so no other test writes through it.
func TestDeliveryRelayedCompletionRefusedThenRestoredWritesNoLine(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	var records logtest.Recorder
	tuningFor(t).log = slog.New(&records)
	lines := acceptedLines{t: t, records: &records, repo: rig.settings.DeployRepo}
	const relayed = 9971
	repo := rig.settings.DeployRepo
	created := checksStart.Add(-2 * time.Hour)
	second := relayRowsAttempt(created, 2)
	earlier := second
	earlier.done, earlier.conclusion = second.done.Add(-time.Minute), DeliveryRunConclusionSuccess
	jobsRead := fmt.Sprintf("GET /repos/%s/actions/runs/%d/attempts/2/jobs", repo, relayed)
	requireOrder := func(when string, ordered bool) {
		t.Helper()
		status, updated := storedRunOrder(t, rig.ctx, rig.pool, repo, relayed)
		switch {
		case ordered && (status == nil || *status != "completed" || updated == nil || !updated.Equal(second.done)):
			t.Fatalf("%s run %d holds run_status %s and run_updated_at %s, want completed at %s, as the ordered write of the later completion stored it",
				when, relayed, orderStatusText(status), describeMoment(updated), describeMoment(&second.done))
		case !ordered && (status != nil || updated != nil):
			t.Fatalf("%s run %d holds run_status %s and run_updated_at %s, want neither: no ordered write has stored the row",
				when, relayed, orderStatusText(status), describeMoment(updated))
		}
	}

	answer, jobs := rig.completedAnswer(relayed, created, second)
	rig.github.put(relayed, answer, jobs)
	rig.github.take()
	if err := rig.previousBuildPoll(fetchedOf(t, answer), nil); err != nil {
		t.Fatalf("store attempt 2 completed as the previous build's listing does: %v", err)
	}
	requireAsked(t, "the previous build's listing of attempt 2 completed", rig.github.take(), jobsRead)
	if why := rig.completedMismatch(relayed, second); why != "" {
		t.Fatalf("after the previous build's listing of attempt 2 completed: %s", why)
	}

	stale, _ := rig.completedAnswer(relayed, created, earlier)
	rig.github.put(relayed, stale, jobs)
	rig.github.take()
	requireAsked(t, "the intake's handling of attempt 2's earlier completion", rig.relayEnvelopeAs("restore-refused", relayed, 2, "completed"), jobsRead)
	rig.requireStoredCompletion(relayed, DeliveryRunKindPRChecks, 2, second.done, second.conclusion, "after attempt 2's earlier completion")
	requireOrder("after attempt 2's earlier completion", false)
	lines.require("attempt 2's earlier completion, whose run write the order refuses on the unordered row", nil)

	rig.restoreAtTheNextRunInsert(StoredRun(repo, DeliveryRunKindPRChecks, fetchedOf(t, stale)))
	asked := rig.relayEnvelopeAs("restore-restored", relayed, 2, "completed")
	if !rig.endRestore() {
		t.Fatalf("the release before's write never ran inside the intake's run write of attempt 2's earlier completion, so the reread could not see it")
	}
	requireAsked(t, "the intake's handling of attempt 2's earlier completion, restored before the reread", asked, jobsRead)
	rig.requireStoredCompletion(relayed, DeliveryRunKindPRChecks, 2, earlier.done, earlier.conclusion,
		"after the release before restored attempt 2's earlier completion inside the intake's refused run write")
	requireOrder("after the release before's restore", false)
	lines.require("attempt 2's earlier completion, whose run write the order refused and the release before's write then restored before the reread", nil)

	restored := runRowsFingerprint(t, rig.ctx, rig.pool, repo, relayed)
	for _, delivery := range []string{"restore-restored", "restore-refused"} {
		requireAsked(t, "a second handling of delivery "+delivery, rig.relayEnvelopeAs(delivery, relayed, 2, "completed"), jobsRead)
		if after := runRowsFingerprint(t, rig.ctx, rig.pool, repo, relayed); after != restored {
			t.Fatalf("a second handling of delivery %s changed the rows of run %d from\n%s\nto\n%s\nwant them unchanged: its receipts skip its writes",
				delivery, relayed, restored, after)
		}
		lines.require("a second handling of delivery "+delivery+", whose run write the order refused, while the row holds the completion it names", nil)
	}

	rig.github.put(relayed, answer, jobs)
	rig.github.take()
	requireAsked(t, "the intake's handling of attempt 2's later completion in a new delivery", rig.relayEnvelopeAs("restore-raised", relayed, 2, "completed"), jobsRead)
	if why := rig.completedMismatch(relayed, second); why != "" {
		t.Fatalf("after attempt 2's later completion in a new delivery: %s", why)
	}
	requireOrder("after attempt 2's later completion in a new delivery", true)
	lines.require("attempt 2's later completion in a new delivery, which is newer than the restored row", &acceptedRelay{runID: relayed, attempt: 2, conclusion: string(second.conclusion)})

	raised := runRowsFingerprint(t, rig.ctx, rig.pool, repo, relayed)
	requireAsked(t, "a second handling of attempt 2's later completion", rig.relayEnvelopeAs("restore-raised", relayed, 2, "completed"), jobsRead)
	if after := runRowsFingerprint(t, rig.ctx, rig.pool, repo, relayed); after != raised {
		t.Fatalf("a second handling of attempt 2's later completion changed the rows of run %d from\n%s\nto\n%s\nwant them unchanged: its receipts skip its writes",
			relayed, raised, after)
	}
	lines.require("a second handling of attempt 2's later completion, whose run write committed on the first", nil)

	rig.github.put(relayed, stale, jobs)
	rig.restoreAtTheNextRunInsert(StoredRun(repo, DeliveryRunKindPRChecks, fetchedOf(t, stale)))
	asked = rig.relayEnvelopeAs("restore-blocked", relayed, 2, "completed")
	if !rig.endRestore() {
		t.Fatalf("the release before's write never ran inside the intake's run write of attempt 2's earlier completion on the ordered row")
	}
	requireAsked(t, "the intake's handling of attempt 2's earlier completion on the ordered row", asked, jobsRead)
	if why := rig.completedMismatch(relayed, second); why != "" {
		t.Fatalf("after the release before's write of attempt 2's earlier completion on the ordered row: %s", why)
	}
	requireOrder("after the release before's write of attempt 2's earlier completion on the ordered row", true)
	lines.require("attempt 2's earlier completion on the ordered row, whose run write the order refused and whose restore the trigger skipped", nil)
}
