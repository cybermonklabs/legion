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

func (r *checksRig) requireFirstAsked(asked []string, read, what string) {
	r.t.Helper()
	if len(asked) == 0 || asked[0] != read {
		r.t.Fatalf("%s asked GitHub %v, want %s first: the intake must read the run before it decides", what, asked, read)
	}
}

func (r *checksRig) acceptedRelaySteps(observe func(step string, accepted *acceptedRelay)) {
	r.t.Helper()
	const relayed, deployed, replayed = 9961, 9962, 9963
	created := checksStart.Add(-2 * time.Hour)
	first, second := relayRowsAttempt(created, 1), relayRowsAttempt(created, 2)
	runRead := fmt.Sprintf("GET /repos/%s/actions/runs/%d", r.settings.DeployRepo, relayed)

	running, runningJobs := r.runningAnswer(relayed, created, second)
	r.github.put(relayed, running, runningJobs)
	r.github.take()
	requireAsked(r.t, "the intake's handling of attempt 2's in_progress envelope", r.relayEnvelopeAs("line-in-progress", relayed, 2, "in_progress"))
	observe("attempt 2's in_progress envelope", nil)

	answer, jobs := r.completedAnswer(relayed, created, second)
	r.github.put(relayed, answer, jobs)
	r.github.take()
	requireAsked(r.t, "the intake's handling of attempt 2's completed envelope", r.relayEnvelopeAs("line-completed", relayed, 2, "completed"),
		runRead, runRead+"/attempts/2/jobs")
	if why := r.completedMismatch(relayed, second); why != "" {
		r.t.Fatalf("after attempt 2's completed envelope: %s", why)
	}
	observe("attempt 2's completed envelope on the live intake", &acceptedRelay{runID: relayed, attempt: 2, conclusion: string(second.conclusion)})

	requireAsked(r.t, "a second handling of attempt 2's completed envelope", r.relayEnvelopeAs("line-completed", relayed, 2, "completed"),
		runRead, runRead+"/attempts/2/jobs")
	if why := r.completedMismatch(relayed, second); why != "" {
		r.t.Fatalf("after a second handling of attempt 2's completed envelope: %s", why)
	}
	observe("a second handling of attempt 2's completed envelope, whose run write committed on the first", nil)

	answer, jobs = r.completedAnswer(relayed, created, first)
	r.github.put(relayed, answer, jobs)
	r.github.take()
	requireAsked(r.t, "the intake's handling of attempt 1's stale completed envelope", r.relayEnvelopeAs("line-older-attempt", relayed, 1, "completed"), runRead)
	if why := r.completedMismatch(relayed, second); why != "" {
		r.t.Fatalf("after attempt 1's stale completed envelope: %s", why)
	}
	observe("a completed envelope of attempt 1, whose snapshot the guard refuses under attempt 2", nil)

	earlier := second
	earlier.done, earlier.conclusion = second.done.Add(-time.Minute), DeliveryRunConclusionSuccess
	answer, jobs = r.completedAnswer(relayed, created, earlier)
	r.github.put(relayed, answer, jobs)
	r.github.take()
	r.requireFirstAsked(r.relayEnvelopeAs("line-earlier-completion", relayed, 2, "completed"), runRead,
		"the intake's handling of an earlier completion of attempt 2")
	r.requireStoredCompletion(relayed, DeliveryRunKindPRChecks, 2, second.done, second.conclusion, "after an earlier completion of attempt 2")
	observe("a completed envelope of attempt 2 whose earlier completion the guard refuses under the later one", nil)

	deployDone := created.Add(10 * time.Minute)
	deploy, deployJobs := checksRunAnswer(r.settings.DeployRepo, r.settings.DeployWorkflowPath, deployed, 1, created, created, &deployDone)
	deploy["event"], deploy["head_branch"], deploy["pull_requests"] = "push", "main", []map[string]any{}
	r.github.put(deployed, deploy, deployJobs)
	r.github.take()
	r.requireFirstAsked(r.relayEnvelopeAs("line-deploy", deployed, 1, "completed"), fmt.Sprintf("GET /repos/%s/actions/runs/%d", r.settings.DeployRepo, deployed),
		"the intake's handling of the deploy workflow's completed envelope")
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
	replayRead := fmt.Sprintf("GET /repos/%s/actions/runs/%d", r.settings.DeployRepo, replayed)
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
		requireAsked(r.t, what, r.github.take(), replayRead, replayRead+"/attempts/1/jobs")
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
// completion its own run write stores writes one INFO line, acceptedRelayLine, with repo, run_id,
// run_attempt and conclusion in that order, as GitHub's read of the run names them (acceptedRelaySteps):
// attempt 2's completed envelope of run 9961 on the live intake, and the owed completed envelope of
// run 9963 on the reconcile's replay, whose run no earlier handling wrote. The controls write none:
// attempt 2's in_progress envelope; a second handling of attempt 2's completed delivery, and a
// second replay of run 9963's delivery, owed again, each after its run write committed; a completed
// envelope of attempt 1 whose stale snapshot the not-older guard refuses under attempt 2; a
// completed envelope of attempt 2 whose earlier completion the guard refuses under the later one;
// and a completed run of the deploy workflow (run 9962). Each control after the in_progress one
// reads the run from GitHub first, so no line comes from the decision, not from a missed read. The
// intake's and the reconcile's loggers write to one recorder.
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
// only by the handling whose own guarded run write stores the completion. Attempt 2 of run 9971 is
// stored by its completed envelope, which writes its line. Attempt 1's completed envelope, which
// GitHub's read reports completed, then reaches the intake: the not-older guard refuses it, no row
// of the run changes and no line is written. A second delivery of it reaches the intake while a
// statement-level AFTER INSERT trigger on delivery_runs runs the previous release's run statement
// (releaseBeforeUpsertRun) once, with GitHub's read of attempt 1, at the end of the intake's guarded
// insert, after the guard refused and before the intake rereads the row. The row then holds attempt
// 1's completion, the reread reports it, and the intake reads attempt 1's numbered jobs, but writes
// no line: the guard refused its write. Each of the two refused deliveries is then handled again
// while the row holds the completion it names: its run receipt skips the run write, the intake reads
// attempt 1's numbered jobs, and it writes no line; the second handling of the restored delivery
// changes no row. Attempt 2's completed envelope, in a new delivery, raises the row again and writes
// its line. A second handling of attempt 2's first delivery, whose run write committed, then
// changes no row and writes no line. The trigger is the only seam; storetest.Open gives each test
// its own database, so no other test writes through it.
func TestDeliveryRelayedCompletionRefusedThenRestoredWritesNoLine(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	var records logtest.Recorder
	tuningFor(t).log = slog.New(&records)
	lines := acceptedLines{t: t, records: &records, repo: rig.settings.DeployRepo}
	const relayed = 9971
	created := checksStart.Add(-2 * time.Hour)
	first, second := relayRowsAttempt(created, 1), relayRowsAttempt(created, 2)
	runRead := fmt.Sprintf("GET /repos/%s/actions/runs/%d", rig.settings.DeployRepo, relayed)

	answer, jobs := rig.completedAnswer(relayed, created, second)
	rig.github.put(relayed, answer, jobs)
	rig.github.take()
	requireAsked(t, "the intake's handling of attempt 2's completed envelope", rig.relayEnvelopeAs("restore-accepted", relayed, 2, "completed"),
		runRead, runRead+"/attempts/2/jobs")
	if why := rig.completedMismatch(relayed, second); why != "" {
		t.Fatalf("after attempt 2's completed envelope: %s", why)
	}
	lines.require("attempt 2's completed envelope", &acceptedRelay{runID: relayed, attempt: 2, conclusion: string(second.conclusion)})

	rows := runRowsFingerprint(t, rig.ctx, rig.pool, rig.settings.DeployRepo, relayed)

	stale, staleJobs := rig.completedAnswer(relayed, created, first)
	rig.github.put(relayed, stale, staleJobs)
	rig.github.take()
	requireAsked(t, "the intake's handling of attempt 1's completed envelope", rig.relayEnvelopeAs("restore-refused", relayed, 1, "completed"), runRead)
	if after := runRowsFingerprint(t, rig.ctx, rig.pool, rig.settings.DeployRepo, relayed); after != rows {
		t.Fatalf("attempt 1's completed envelope changed the rows of run %d from\n%s\nto\n%s\nwant them unchanged: the guard refuses attempt 1 under attempt 2",
			relayed, rows, after)
	}
	lines.require("attempt 1's completed envelope, whose run write the guard refuses under attempt 2", nil)

	rig.restoreAtTheNextRunInsert(StoredRun(rig.settings.DeployRepo, DeliveryRunKindPRChecks, fetchedOf(t, stale)))
	asked := rig.relayEnvelopeAs("restore-restored", relayed, 1, "completed")
	if !rig.endRestore() {
		t.Fatalf("the previous release's write never ran inside the intake's run write of attempt 1, so the reread could not see it")
	}
	rig.requireStoredCompletion(relayed, DeliveryRunKindPRChecks, 1, first.done, first.conclusion,
		"after the previous release restored attempt 1 inside the intake's refused run write")
	requireAsked(t, "the intake's handling of attempt 1's completed envelope, restored before the reread", asked, runRead, runRead+"/attempts/1/jobs")
	lines.require("attempt 1's completed envelope, whose run write the guard refused and the previous release's write then restored before the reread", nil)

	restored := runRowsFingerprint(t, rig.ctx, rig.pool, rig.settings.DeployRepo, relayed)
	requireAsked(t, "a second handling of attempt 1's restored delivery", rig.relayEnvelopeAs("restore-restored", relayed, 1, "completed"),
		runRead, runRead+"/attempts/1/jobs")
	if after := runRowsFingerprint(t, rig.ctx, rig.pool, rig.settings.DeployRepo, relayed); after != restored {
		t.Fatalf("a second handling of attempt 1's restored delivery changed the rows of run %d from\n%s\nto\n%s\nwant them unchanged: its receipts skip its writes",
			relayed, restored, after)
	}
	lines.require("a second handling of attempt 1's restored delivery, whose run write the guard refused, while the row holds the completion it names", nil)

	requireAsked(t, "a second handling of attempt 1's first refused delivery", rig.relayEnvelopeAs("restore-refused", relayed, 1, "completed"),
		runRead, runRead+"/attempts/1/jobs")
	if why := rig.completedMismatch(relayed, first); why != "" {
		t.Fatalf("after a second handling of attempt 1's first refused delivery: %s", why)
	}
	lines.require("a second handling of attempt 1's first refused delivery, while the row holds the completion it names", nil)

	rig.github.put(relayed, answer, jobs)
	rig.github.take()
	requireAsked(t, "the intake's handling of attempt 2's completed envelope in a new delivery", rig.relayEnvelopeAs("restore-raised", relayed, 2, "completed"),
		runRead, runRead+"/attempts/2/jobs")
	if why := rig.completedMismatch(relayed, second); why != "" {
		t.Fatalf("after attempt 2's completed envelope in a new delivery: %s", why)
	}
	lines.require("attempt 2's completed envelope in a new delivery, which raises the restored row", &acceptedRelay{runID: relayed, attempt: 2, conclusion: string(second.conclusion)})

	raised := runRowsFingerprint(t, rig.ctx, rig.pool, rig.settings.DeployRepo, relayed)
	requireAsked(t, "a second handling of attempt 2's first delivery", rig.relayEnvelopeAs("restore-accepted", relayed, 2, "completed"),
		runRead, runRead+"/attempts/2/jobs")
	if after := runRowsFingerprint(t, rig.ctx, rig.pool, rig.settings.DeployRepo, relayed); after != raised {
		t.Fatalf("a second handling of attempt 2's first delivery changed the rows of run %d from\n%s\nto\n%s\nwant them unchanged: its receipts skip its writes",
			relayed, raised, after)
	}
	lines.require("a second handling of attempt 2's first delivery, whose run write committed on the first", nil)
}
