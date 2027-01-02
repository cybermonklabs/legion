package verification

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestAnIssueChangeOfTheDecidingPullRequestDuringTheRoundGetsNoSuccess gives #1 to another issue at
// the same head after the round decided it for its first issue and before the publisher posts: the
// round's decision is no longer of the issue that owns #1, so its success is not posted, and the new
// owner is owed, so a later round posts the decision of the new owner.
func TestAnIssueChangeOfTheDecidingPullRequestDuringTheRoundGetsNoSuccess(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.reader.failCheck(issue2, 1, head1)
	r.clearMarks()
	r.owe(issue1)
	r.publisher.before = func(ctx context.Context, lease *pgxpool.Conn) {
		if _, err := lease.Exec(ctx, `update pull_request_heads set issue_key = $2 where repo = $1 and number = 1`, wRepo, issue2); err != nil {
			t.Error(err)
		}
	}
	r.round()
	if got := r.conclusion(head1); got == "success" {
		t.Fatalf("the writer posted the success of %s at %s after #1 passed to %s there", issue1, head1, issue2)
	}
	if n := r.marks(issue2); n == 0 {
		t.Fatalf("no mark of %s is left after it took #1 during the round, want it owed", issue2)
	}
	r.publisher.before = nil
	r.round()
	if got := r.conclusion(head1); got != "failure" {
		t.Fatalf("run at %s after a later round = %q, want the failure decided for %s", head1, got, issue2)
	}
	if n := r.count(`select count(*) from verification_decisions where issue_key = $1 and number = 1`, issue2); n != 1 {
		t.Fatalf("stored %d decisions of #1 for %s after a later round, want 1", n, issue2)
	}
}

// TestAPullRequestOfNoIssueOpeningAtTheHeadDuringTheRoundGetsNoSuccess opens #2, which no issue
// owns, at #1's head after the round decided #1 and before the publisher posts: #2 decides there
// too, and no decision of it is in the run, so #1's success is not posted, and #1's issue is owed,
// so a later round posts the failure that names #2.
func TestAPullRequestOfNoIssueOpeningAtTheHeadDuringTheRoundGetsNoSuccess(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.clearMarks()
	r.owe(issue1)
	r.publisher.before = func(ctx context.Context, lease *pgxpool.Conn) {
		if _, err := lease.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state)
			values ($1, 2, $2, 'feature/2', 'main', 'open')`, wRepo, head1); err != nil {
			t.Error(err)
		}
	}
	r.round()
	if got := r.conclusion(head1); got == "success" {
		t.Fatalf("the writer posted #1's success at %s after #2 of no issue opened there", head1)
	}
	if n := r.marks(issue1); n == 0 {
		t.Fatalf("no mark of %s is left after #2 opened at its head during the round, want it owed", issue1)
	}
	r.publisher.before = nil
	r.round()
	run := r.runs()[head1]
	if run.Conclusion != "failure" || !strings.Contains(run.Summary, "#2 has no issue") {
		t.Fatalf("run at %s after a later round = %q with summary %q, want failure naming #2", head1, run.Conclusion, run.Summary)
	}
}

// TestAPullRequestOfTheRepositoryOpeningWhereForksDecidedDuringTheRoundGetsNoSuccess decides two
// passing forks at a head, then opens #3, whose head branch is in the repository, there before the
// publisher posts: #3 alone decides the head now, so the forks' success is not posted, and their
// issue is owed, so a later round posts #3's failure.
func TestAPullRequestOfTheRepositoryOpeningWhereForksDecidedDuringTheRoundGetsNoSuccess(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.pull(2, head1, issue2)
	r.claim(1, false)
	r.claim(2, false)
	r.reader.pass(issue1, 1, head1)
	r.reader.pass(issue2, 2, head1)
	r.reader.failCheck(issue3, 3, head1)
	r.clearMarks()
	r.owe(issue1)
	r.publisher.before = func(ctx context.Context, lease *pgxpool.Conn) {
		if _, err := lease.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key)
			values ($1, 3, $2, 'feature/3', 'main', 'open', $3)`, wRepo, head1, issue3); err != nil {
			t.Error(err)
		}
		if _, err := lease.Exec(ctx, `insert into merge_bot_pull_request_claims (repo, number, head_sha, body_issue_key, head_in_repo)
			values ($1, 3, $2, '', true)`, wRepo, head1); err != nil {
			t.Error(err)
		}
	}
	r.round()
	if got := r.conclusion(head1); got == "success" {
		t.Fatalf("the writer posted the forks' success at %s after #3 of the repository opened there", head1)
	}
	if n := r.marks(issue1); n == 0 {
		t.Fatalf("no mark of %s is left after #3 opened at its head during the round, want it owed", issue1)
	}
	r.publisher.before = nil
	r.round()
	run := r.runs()[head1]
	if run.Conclusion != "failure" || !strings.Contains(run.Summary, "#3") {
		t.Fatalf("run at %s after a later round = %q with summary %q, want failure naming #3", head1, run.Conclusion, run.Summary)
	}
}

// TestAnotherPullRequestOfTheIssueTakingTheHeadDuringTheRoundGetsNoSuccess closes #1 and opens #2
// of the same issue at #1's head after the round decided #1 and before the publisher posts: as many
// pull requests of the same issue decide there as before, but #2's decision is not in the run, so
// #1's success is not posted, and the issue is owed, so a later round posts #2's failure.
func TestAnotherPullRequestOfTheIssueTakingTheHeadDuringTheRoundGetsNoSuccess(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.reader.failCheck(issue1, 2, head1)
	r.clearMarks()
	r.owe(issue1)
	r.publisher.before = func(ctx context.Context, lease *pgxpool.Conn) {
		if _, err := lease.Exec(ctx, `update pull_request_heads set state = 'closed' where repo = $1 and number = 1`, wRepo); err != nil {
			t.Error(err)
		}
		if _, err := lease.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key)
			values ($1, 2, $2, 'feature/2', 'main', 'open', $3)`, wRepo, head1, issue1); err != nil {
			t.Error(err)
		}
	}
	r.round()
	if got := r.conclusion(head1); got == "success" {
		t.Fatalf("the writer posted #1's success at %s after #2 of %s took its place there", head1, issue1)
	}
	if n := r.marks(issue1); n == 0 {
		t.Fatalf("no mark of %s is left after #2 took #1's place at its head during the round, want it owed", issue1)
	}
	r.publisher.before = nil
	r.round()
	run := r.runs()[head1]
	if run.Conclusion != "failure" || !strings.Contains(run.Summary, "#2") {
		t.Fatalf("run at %s after a later round = %q with summary %q, want failure naming #2", head1, run.Conclusion, run.Summary)
	}
}

func TestAnInputOfAnotherDecidingOwnerInvalidatesTheQueuedSuccess(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.pull(2, head1, issue2)
	r.reader.pass(issue1, 1, head1)
	r.reader.pass(issue2, 2, head1)
	r.clearMarks()
	r.owe(issue1)
	r.publisher.before = func(context.Context, *pgxpool.Conn) {
		r.reader.failCheck(issue2, 2, head1)
		inputWrite(t, r.db.Pool, issue2, "k9")
	}
	r.round()
	r.publisher.before = nil
	r.wantConclusion(head1, "", "an owner outside the round invalidated the queued success")
	r.round()
	r.wantConclusion(head1, "failure", "the retry decided both owners again")
}

func TestVisibilityChangeBeforeRenderingKeepsTheHeadOwed(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.reader.onRead[2] = func() {
		r.exec(`update projects set visibility = 'private' where key = 'ACME'`)
	}
	r.round()
	if got := r.publisher.handed(); len(got) != 0 {
		t.Fatalf("the writer handed the publisher text after the project's visibility changed: %+v", got)
	}
	r.clock.Advance(2 * time.Second)
	r.round()
	run := r.runs()[head1]
	if run.Conclusion != "success" || strings.Contains(run.Title, issue1) || strings.Contains(run.Summary, issue1) {
		t.Fatalf("the retry published %+v, want a success with the private issue key omitted", run)
	}
}

func TestFailureRenderedBeforeProjectBecomesPrivateDoesNotReachGitHub(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.failCheck(issue1, 1, head1)
	r.publisher.before = func(ctx context.Context, lease *pgxpool.Conn) {
		if _, err := lease.Exec(ctx, `update projects set visibility = 'private' where key = 'ACME'`); err != nil {
			t.Fatal(err)
		}
	}
	r.round()
	r.publisher.before = nil
	handed := r.publisher.handed()
	if len(handed) != 1 || handed[0].Conclusion != "failure" || !strings.Contains(handed[0].Summary, issue1) {
		t.Fatalf("the publisher was handed %+v, want one failure that was rendered while %s was public", handed, issue1)
	}
	for _, run := range r.github.Posted() {
		if strings.Contains(run.Title, issue1) || strings.Contains(run.Summary, issue1) {
			t.Fatalf("GitHub received a failure naming %s after its project became private: %+v", issue1, run)
		}
	}

	r.clock.Advance(time.Minute)
	r.round()
	writes := r.github.Posted()
	if len(writes) == 0 {
		t.Fatal("the writer did not publish a failure after retrying")
	}
	for _, run := range writes {
		if strings.Contains(run.Title, issue1) || strings.Contains(run.Summary, issue1) {
			t.Fatalf("GitHub received a failure naming %s after its project became private: %+v", issue1, run)
		}
	}
	run := r.runs()[head1]
	if run.Conclusion != "failure" || !strings.Contains(run.Summary, "private project") {
		t.Fatalf("the retry published %+v, want a failure for an issue of a private project", run)
	}
}

// TestSameSHAHeadRefChangeDuringPublicationRejectsStaleSuccess preserves the owed generation
// so that the send guard has to check the branch used to decide the pull request.
func TestSameSHAHeadRefChangeDuringPublicationRejectsStaleSuccess(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.publisher.before = func(ctx context.Context, lease *pgxpool.Conn) {
		var gen int64
		var due time.Time
		if err := lease.QueryRow(ctx, `select gen, due_at from verification_owed where issue_key = $1`, issue1).Scan(&gen, &due); err != nil {
			t.Fatal(err)
		}
		if _, err := lease.Exec(ctx, `update pull_request_heads set head_ref = $2 where repo = $1 and number = 1`, wRepo, "legion/"+issue1); err != nil {
			t.Fatal(err)
		}
		if _, err := lease.Exec(ctx, `update verification_owed set gen = $2, due_at = $3 where issue_key = $1`, issue1, gen, due); err != nil {
			t.Fatal(err)
		}
	}
	r.round()
	r.publisher.before = nil
	handed := r.publisher.handed()
	if len(handed) != 1 || handed[0].Head != head1 || handed[0].Conclusion != "success" {
		t.Fatalf("the publisher was handed %+v, want one success for %s from before the branch changed", handed, head1)
	}
	if got := r.conclusion(head1); got == "success" {
		t.Fatalf("GitHub received the stale success at %s after #1 moved to its Legion branch", head1)
	}

	r.clock.Advance(time.Minute)
	r.round()
	r.wantConclusion(head1, "failure", "the retry requires Legion evidence after the branch changed")
}

const countedResultID = "00000000-0000-4000-8000-000000000001"

type projectedCheckReader struct {
	*writerReader
	q store.Queryer
}

func (r projectedCheckReader) Checks(ctx context.Context, issue string, pr PR) ([]Check, error) {
	check := agentPass("k1", pr.Head)
	err := r.q.QueryRow(ctx, `select state from check_states
		where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = 'k1'`,
		issue, pr.Repo, pr.Head).Scan(&check.State)
	check.Pass = check.State == "yes"
	check.Results[0].ID = countedResultID
	return []Check{check}, err
}

func (r *writerRig) recordManualPass() {
	r.t.Helper()
	r.exec(`with doc as (
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ($1, 'ACME', 'checks', 'Checks', 'doc', '{"kind":"user","id":"alice"}') returning id)
		insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
			check_sha256, role, commit_sha, commit_repo, verdict, actor)
		select $2, $3, $1, id, 'k1', 1, 'check-digest', 'tester', $4, $5, 'pass', '{"kind":"user","id":"alice"}'
		from doc`, issue1, countedResultID, issue2, head1, wRepo)
}

func (r *writerRig) projectManualPass() {
	r.t.Helper()
	r.exec(`insert into check_states (issue_key, repo, head_sha, check_block_id, check_artifact_id, check_version, state, event_seq)
		select check_issue_key, commit_repo, commit_sha, check_block_id, check_artifact_id, check_version, 'yes', 1
		from check_results where id = $1`, countedResultID)
	r.settleCheckScopes()
	r.reader.pass(issue1, 1, head1)
	r.writer.Reader = projectedCheckReader{writerReader: r.reader, q: r.db.Pool}
}

func (r *writerRig) retractManualPass() {
	r.t.Helper()
	r.exec(`insert into check_result_retractions (result_id, reason, actor)
		values ($1, 'It counted a broken run', '{"kind":"user","id":"alice"}')`, countedResultID)
}

func (r *writerRig) changeAttribution(complete bool) {
	r.t.Helper()
	r.exec(`update pull_request_heads set attribution_complete = $2 where repo = $1 and number = 1`, wRepo, complete)
}

func (r *writerRig) keepGenerationDuringSend(write func()) {
	r.publisher.before = func(_ context.Context, _ *pgxpool.Conn) {
		gen := r.markOf(issue1).gen
		write()
		r.exec(`update verification_owed set gen = $2 where issue_key = $1`, issue1, gen)
	}
}

func TestVerificationWaitsForRetractedPassToSettle(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.recordManualPass()
	r.projectManualPass()
	r.retractManualPass()

	r.round()
	r.wantConclusion(head1, "", "a retracted pass still in the projection cannot supply a new success")
	if n := r.decisions(); n != 0 {
		t.Fatalf("stored %d decisions while the projection still read yes, want none", n)
	}
	if r.count(`select count(*) from verification_owed where issue_key = $1 and due_at > $2`, issue1, r.clock.Now()) != 1 {
		t.Fatal("the writer did not keep the issue mark in backoff")
	}

	r.exec(`update check_states set state = 'no', event_seq = 2 where issue_key = $1`, issue1)
	r.settleCheckScopes()
	r.round()
	r.wantConclusion(head1, "failure", "the settled projection shows the pass stopped holding")
}

func TestVerificationSendRejectsRetractedPassBeforeSettlement(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.recordManualPass()
	r.projectManualPass()
	r.keepGenerationDuringSend(r.retractManualPass)

	r.round()
	if posts := r.publisher.handed(); len(posts) != 1 || posts[0].Conclusion != "success" {
		t.Fatalf("plans handed to the publisher = %+v, want one success planned before the retraction", posts)
	}
	r.wantConclusion(head1, "", "a retraction committed before the send fence while the projection still read yes")
}

func TestVerificationResultWritesWakeBeforeSettlement(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.clearMarks()
	r.recordManualPass()
	first := r.markOf(issue1)
	if first.rows != 1 || !first.due || r.marks(issue2) != 0 {
		t.Errorf("recording a pass left mark %+v for the check owner and %d marks for its recorder, want only the check owner's mark due",
			first, r.marks(issue2))
	}
	r.retractManualPass()
	if next := r.markOf(issue1); next.rows != 1 || next.gen <= first.gen || !next.due {
		t.Errorf("retracting the pass left mark %+v after %+v, want a newer mark due for the check owner", next, first)
	}
	if got := r.count(`select count(*) from check_state_pull_scope_owed where issue_key = $1`, issue1); got != 2 {
		t.Errorf("writing and retracting a pass left %d unsettled generations, want two", got)
	}
}

func TestVerificationWaitsForCompleteAttribution(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	before := r.markOf(issue1)
	r.changeAttribution(false)
	r.settleCheckScopes()
	if mark := r.markOf(issue1); mark.gen <= before.gen {
		t.Errorf("the body edit left generation %d, want a newer mark than %d", mark.gen, before.gen)
	}
	r.round()
	r.wantConclusion(head1, "", "the body edit kept the old owner but attribution is incomplete")
	if n := r.decisions(); n != 0 {
		t.Fatalf("stored %d decisions for the former owner without complete attribution, want none", n)
	}

	r.clearMarks()
	r.changeAttribution(true)
	r.settleCheckScopes()
	r.round()
	r.wantConclusion(head1, "success", "completing the attribution marked the issue due again")
}

func TestVerificationSendRejectsIncompleteAttribution(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.keepGenerationDuringSend(func() {
		r.changeAttribution(false)
		r.settleCheckScopes()
	})

	r.round()
	if posts := r.publisher.handed(); len(posts) != 1 || posts[0].Conclusion != "success" {
		t.Fatalf("plans handed to the publisher = %+v, want one success planned before the body edit", posts)
	}
	r.wantConclusion(head1, "", "the body edit kept the old owner and invalidated attribution before the send fence")
}

func TestVerificationWaitsOnlyForDecidingIssues(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		ownPR bool
		want  string
	}{
		{name: "both forks decide", want: ""},
		{name: "the repository pull excludes the fork", ownPR: true, want: "success"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			r := newWriterRig(t)
			r.pull(1, head1, issue1)
			r.pull(2, head1, issue2)
			r.claim(1, test.ownPR)
			r.claim(2, false)
			r.reader.pass(issue1, 1, head1)
			r.reader.pass(issue2, 2, head1)
			r.exec(`select check_scope_owe_issue($1)`, issue2)
			r.clearMarks()
			r.owe(issue1)

			r.round()
			r.wantConclusion(head1, test.want, "only the second issue is waiting for settlement")
			r.settleCheckScopes()
			r.clock.Advance(time.Minute)
			r.round()
			r.wantConclusion(head1, "success", "the writer retries after settlement even if the passing evidence is unchanged")
		})
	}
}
