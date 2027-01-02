package verification

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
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
