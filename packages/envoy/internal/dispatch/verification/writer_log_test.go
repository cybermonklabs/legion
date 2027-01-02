//go:build testhooks

package verification

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const postedMsg = "dispatch: verification: posted the check run"

// TestASharedHeadLogsEachPullRequestWithItsOwnRevision holds #1 of ACME-1 and #2 of ACME-2 at one
// head, so the run carries the higher of their two revisions, #2's. Each pull request's line names
// the revision of its own decision, the one `dispatch verification --pr <pr> --revision <revision>`
// finds: #1 has no decision of #2's revision. When only #2's decision changes, the new run's lines
// name #2's new revision and #1's unchanged one.
func TestASharedHeadLogsEachPullRequestWithItsOwnRevision(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.pull(2, head1, issue2)
	r.reader.pass(issue1, 1, head1)
	r.reader.pass(issue2, 2, head1)
	r.clearMarks()
	r.owe(issue1)
	r.round()
	writes := r.github.Posted()
	if len(writes) != 1 {
		t.Fatalf("want one post at the shared head, got %+v", writes)
	}
	first, second := r.decisionRevision(1, head1), r.decisionRevision(2, head1)
	if first == 0 || second == 0 || first == second {
		t.Fatalf("setup: #1's revision %d and #2's revision %d, want two different stored decisions", first, second)
	}
	want := []postedLine{
		{Msg: postedMsg, Repository: wRepo, PR: 1, Head: head1, CheckRunID: writes[0].ID, Conclusion: "success", Revision: first},
		{Msg: postedMsg, Repository: wRepo, PR: 2, Head: head1, CheckRunID: writes[0].ID, Conclusion: "success", Revision: second},
	}
	if lines := r.postedLines(); !slices.Equal(lines, want) {
		t.Fatalf("posted lines %+v, want each pull request's own revision %+v", lines, want)
	}
	r.reader.addCheck(issue2, 2, head1)
	r.owe(issue2)
	r.round()
	newer := r.decisionRevision(2, head1)
	if newer <= second || r.decisionRevision(1, head1) != first {
		t.Fatalf("setup: #2's revision %d after %d and #1's %d after %d, want a new decision of #2 alone", newer, second, r.decisionRevision(1, head1), first)
	}
	want = append(want,
		postedLine{Msg: postedMsg, Repository: wRepo, PR: 1, Head: head1, CheckRunID: writes[0].ID, Conclusion: "success", Revision: first},
		postedLine{Msg: postedMsg, Repository: wRepo, PR: 2, Head: head1, CheckRunID: writes[0].ID, Conclusion: "success", Revision: newer})
	if lines := r.postedLines(); !slices.Equal(lines, want) {
		t.Fatalf("posted lines after #2's new decision %+v, want %+v", lines, want)
	}
}

// TestAFailedReadAfterAPostLogsTheRunOnceOnTheRetry fails the writer's read of the journal after
// the publisher posted: GitHub took the write, and the writer could not read what it posted. The
// head keeps its mark, and the retry, which hands the publisher nothing since the run is posted,
// logs the run's line. A later round logs it no more.
func TestAFailedReadAfterAPostLogsTheRunOnceOnTheRetry(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.clearMarks()
	r.owe(issue1)
	r.writer.failLogReads(errors.New("the journal is unreadable"))
	r.round()
	writes := r.github.Posted()
	if len(writes) != 1 {
		t.Fatalf("want the publisher's one post, got %+v", writes)
	}
	if lines := r.postedLines(); len(lines) != 0 {
		t.Fatalf("a round that could not read the journal logged %+v", lines)
	}
	if n := r.marks(issue1); n != 1 {
		t.Fatalf("%s has %d marks after a post whose line is not logged, want its mark kept", issue1, n)
	}
	r.clock.Advance(time.Minute)
	r.round()
	if handed := r.publisher.handed(); len(handed) != 1 {
		t.Fatalf("the retry handed the publisher the posted run again: %+v", handed)
	}
	want := postedLine{Msg: postedMsg, Repository: wRepo, PR: 1, Head: head1, CheckRunID: writes[0].ID, Conclusion: "success",
		Revision: r.decisionRevision(1, head1)}
	if lines := r.postedLines(); len(lines) != 1 || lines[0] != want {
		t.Fatalf("the retry logged %+v, want exactly %+v", lines, want)
	}
	if n := r.marks(issue1); n != 0 {
		t.Fatalf("the retry that logged the run left %d marks of %s", n, issue1)
	}
	r.owe(issue1)
	r.round()
	if lines := r.postedLines(); len(lines) != 1 {
		t.Fatalf("a round after the retry logged the run again: %+v", lines)
	}
}

// TestAnUnchangedRunLogsNothingAgain posts a run at a head of two pull requests and one at a second
// head, then runs rounds that find the first run unchanged: one beside a new post at the second
// head, and one of a writer started afresh on the same database, as after a restart. Neither logs
// the first run again: the writer keeps the run it logged last at each head in the database.
func TestAnUnchangedRunLogsNothingAgain(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.pull(2, head1, issue1)
	r.pull(3, head2, issue1)
	r.reader.pass(issue1, 1, head1)
	r.reader.pass(issue1, 2, head1)
	r.reader.pass(issue1, 3, head2)
	r.clearMarks()
	r.owe(issue1)
	r.round()
	logged := func() []string {
		var got []string
		for _, line := range r.postedLines() {
			got = append(got, fmt.Sprintf("%s#%d", line.Head[:1], line.PR))
		}
		return got
	}
	if got, want := logged(), []string{"1#1", "1#2", "2#3"}; !slices.Equal(got, want) {
		t.Fatalf("the first round logged head#pr %v, want %v", got, want)
	}
	r.reader.addCheck(issue1, 3, head2)
	r.owe(issue1)
	r.round()
	if got, want := logged(), []string{"1#1", "1#2", "2#3", "2#3"}; !slices.Equal(got, want) {
		t.Fatalf("a round that posted only at the second head logged head#pr %v, want %v", got, want)
	}
	restarted := &Writer{AppID: r.writer.AppID, Reader: r.writer.Reader, Publisher: r.writer.Publisher,
		Repos: r.writer.Repos, Log: r.writer.Log, Clock: r.writer.Clock}
	r.owe(issue1)
	r.roundOf(restarted)
	if got, want := logged(), []string{"1#1", "1#2", "2#3", "2#3"}; !slices.Equal(got, want) {
		t.Fatalf("a restarted writer's round that posted nothing logged head#pr %v, want %v", got, want)
	}
	if handed := r.publisher.handed(); len(handed) != 3 {
		t.Fatalf("the publisher was handed %d posts, want 3: the restarted writer's run is unchanged", len(handed))
	}
}

func TestAnInterruptedReceiptReplaysThePostedLines(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.pull(2, head1, issue2)
	r.reader.pass(issue1, 1, head1)
	r.reader.pass(issue2, 2, head1)
	r.exec(`create function refuse_log_receipt() returns trigger language plpgsql as $$
		begin raise exception 'refused the log receipt'; end $$`)
	r.exec(`create trigger refuse_log_receipt before insert on verification_logged_runs
		for each row execute function refuse_log_receipt()`)
	r.round()
	writes := r.github.Posted()
	if len(writes) != 1 || writes[0].ID == 0 {
		t.Fatalf("want a check run posted before the receipt fault, got %+v", writes)
	}
	first, second := r.decisionRevision(1, head1), r.decisionRevision(2, head1)
	if first == 0 || second == 0 || first == second {
		t.Fatalf("want two distinct decision revisions, got %d and %d", first, second)
	}
	want := []postedLine{
		{Msg: postedMsg, Repository: wRepo, PR: 1, Head: head1, CheckRunID: writes[0].ID, Conclusion: "success", Revision: first},
		{Msg: postedMsg, Repository: wRepo, PR: 2, Head: head1, CheckRunID: writes[0].ID, Conclusion: "success", Revision: second},
	}
	if lines := r.postedLines(); !slices.Equal(lines, want) {
		t.Fatalf("the refused receipt left posted lines %+v, want both lines before the receipt write %+v", lines, want)
	}
	r.exec(`drop trigger refuse_log_receipt on verification_logged_runs`)
	r.clock.Advance(time.Minute)
	r.round()
	want = append(slices.Clone(want), want...)
	if lines := r.postedLines(); !slices.Equal(lines, want) {
		t.Fatalf("the receipt retry logged %+v, want a replay of the same lines %+v", lines, want)
	}
	if r.marks(issue1)+r.marks(issue2) != 0 {
		t.Fatal("the successful receipt retry left marks owed")
	}
	r.owe(issue1)
	r.round()
	if lines := r.postedLines(); !slices.Equal(lines, want) {
		t.Fatalf("the round after recording the receipt logged %+v, want %+v", lines, want)
	}
}

func TestAnUnreadPostIsLoggedBeforeAChangedDecisionPosts(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.writer.failLogReads(errors.New("the journal is unreadable after the first post"))
	r.round()
	first := r.decisionRevision(1, head1)
	if lines := r.postedLines(); len(r.github.Posted()) != 1 || len(lines) != 0 {
		t.Fatalf("the first post should be confirmed but unread, got %d writes and %+v", len(r.github.Posted()), lines)
	}
	r.reader.failCheck(issue1, 1, head1)
	r.owe(issue1)
	r.publisher.before = func(context.Context, *pgxpool.Conn) {
		if lines := r.postedLines(); len(lines) != 1 || lines[0].Conclusion != "success" || lines[0].Revision != first {
			t.Errorf("before handing the new decision, logged %+v, want the first run at revision %d", lines, first)
		}
	}
	r.roundOf(r.writerOf(wApp, wRepo))
	if lines := r.postedLines(); len(lines) != 2 || lines[0].Conclusion != "success" ||
		lines[1].Conclusion != "failure" || lines[1].Revision <= first || r.marks(issue1) != 0 {
		t.Fatalf("after the new post, logged %+v, want one success and one failure with the mark served", lines)
	}
}

func TestARecoveredCreateIsLoggedWhenAChangedDecisionPosts(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.exec(`create function refuse_verdict_confirmation() returns trigger language plpgsql as $$
		begin raise exception 'refused the verdict confirmation'; end $$`)
	r.exec(`create trigger refuse_verdict_confirmation before insert on check_run_verdicts
		for each row execute function refuse_verdict_confirmation()`)
	r.round()
	writes := r.github.Posted()
	first := r.decisionRevision(1, head1)
	if len(writes) != 1 || writes[0].ID == 0 || writes[0].Conclusion != "success" || first == 0 {
		t.Fatalf("want the first successful create and its decision, got %+v and revision %d", writes, first)
	}
	originalID := writes[0].ID
	if n := r.count(`select count(*) from check_run_post_attempts
		where repo = $1 and head_sha = $2 and creates_run and unresolved and received_run_id = $3`, wRepo, head1, originalID); n != 1 {
		t.Fatalf("want one unresolved create with the GitHub run ID %d, got %d", originalID, n)
	}
	if n := r.count(`select count(*) from check_run_verdicts where repo = $1 and head_sha = $2 and confirmed`, wRepo, head1); n != 0 {
		t.Fatalf("the refused confirmation left %d confirmed journal rows, want none", n)
	}
	if lines := r.postedLines(); len(lines) != 0 {
		t.Fatalf("the refused confirmation left posted lines %+v, want none", lines)
	}

	r.reader.failCheck(issue1, 1, head1)
	r.owe(issue1)
	r.exec(`drop trigger refuse_verdict_confirmation on check_run_verdicts`)
	r.clock.Advance(time.Minute)
	reads := r.github.PublicationReads()
	r.roundOf(r.writerOf(wApp, wRepo))
	if r.github.PublicationReads() <= reads {
		t.Fatal("the shared publisher did not look up the unresolved create")
	}
	writes = r.github.Posted()
	second := r.decisionRevision(1, head1)
	if len(writes) != 2 || writes[1].Conclusion != "failure" || second <= first {
		t.Fatalf("want the recovered create followed by the changed decision's failure, got %+v and revisions %d, %d", writes, first, second)
	}
	want := []postedLine{
		{Msg: postedMsg, Repository: wRepo, PR: 1, Head: head1, CheckRunID: originalID, Conclusion: "success", Revision: first},
		{Msg: postedMsg, Repository: wRepo, PR: 1, Head: head1, CheckRunID: writes[1].ID, Conclusion: "failure", Revision: second},
	}
	if lines := r.postedLines(); !slices.Equal(lines, want) {
		t.Fatalf("after recovering the create and posting the replacement, logged %+v, want %+v", lines, want)
	}
	r.owe(issue1)
	r.round()
	if lines := r.postedLines(); !slices.Equal(lines, want) {
		t.Fatalf("the clean retry logged %+v, want %+v", lines, want)
	}
}

func TestAnUnreadPostIsLoggedAfterItsPullRequestCloses(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.writer.failLogReads(errors.New("refused the read of the confirmed run for its log receipt"))
	r.round()
	writes := r.github.Posted()
	first := r.decisionRevision(1, head1)
	if len(writes) != 1 || writes[0].ID == 0 || first == 0 {
		t.Fatalf("want one check run and its decision, got %+v and revision %d", writes, first)
	}
	if n := r.count(`select count(*) from check_run_verdicts
		where repo = $1 and head_sha = $2 and check_run_id = $3 and decision_revision = $4 and confirmed and conclusion = 'success'`,
		wRepo, head1, writes[0].ID, first); n != 1 {
		t.Fatalf("want the confirmed success for run %d at revision %d, got %d rows", writes[0].ID, first, n)
	}
	if lines := r.postedLines(); len(lines) != 0 {
		t.Fatalf("the refused journal read should leave no posted line, got %+v", lines)
	}
	r.exec(`update pull_request_heads set state = 'closed' where repo = $1 and number = 1`, wRepo)
	r.clock.Advance(time.Minute)
	r.roundOf(r.writerOf(wApp, wRepo))

	want := postedLine{Msg: postedMsg, Repository: wRepo, PR: 1, Head: head1, CheckRunID: writes[0].ID, Conclusion: "success", Revision: first}
	if lines := r.postedLines(); len(lines) != 1 || lines[0] != want {
		t.Fatalf("after closing the pull request, logged %+v, want exactly %+v", lines, want)
	}
	r.owe(issue1)
	r.round()
	if lines := r.postedLines(); len(lines) != 1 || lines[0] != want {
		t.Fatalf("the clean retry logged %+v, want exactly %+v", lines, want)
	}
	if writes := r.github.Posted(); len(writes) != 1 {
		t.Fatalf("closing the pull request caused another check write, got %+v", writes)
	}
}

func TestAnAcknowledgedUpdateIsLoggedAfterItsPullRequestCloses(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.round()
	writes := r.github.Posted()
	first := r.decisionRevision(1, head1)
	if len(writes) != 1 || writes[0].ID == 0 || writes[0].Conclusion != "success" || first == 0 {
		t.Fatalf("want the first successful create and its decision, got %+v and revision %d", writes, first)
	}
	id := writes[0].ID
	want := []postedLine{
		{Msg: postedMsg, Repository: wRepo, PR: 1, Head: head1, CheckRunID: id, Conclusion: "success", Revision: first},
	}
	r.reader.failCheck(issue1, 1, head1)
	r.owe(issue1)
	r.exec(`create function refuse_verdict_confirmation() returns trigger language plpgsql as $$
		begin raise exception 'refused the verdict confirmation'; end $$`)
	r.exec(`create trigger refuse_verdict_confirmation before insert on check_run_verdicts
		for each row execute function refuse_verdict_confirmation()`)
	r.round()
	writes = r.github.Posted()
	second := r.decisionRevision(1, head1)
	if len(writes) != 2 || writes[1].Method != "PATCH" || writes[1].ID != id || writes[1].Conclusion != "failure" || second <= first {
		t.Fatalf("want GitHub to accept a failure update to run %d, got %+v and revisions %d, %d", id, writes, first, second)
	}
	if n := r.count(`select count(*) from check_run_post_attempts
		where repo = $1 and head_sha = $2 and not creates_run and unresolved and received_run_id = $3`, wRepo, head1, id); n != 1 {
		t.Fatalf("want one unresolved update with the acknowledged run ID %d, got %d", id, n)
	}
	if lines := r.postedLines(); !slices.Equal(lines, want) {
		t.Fatalf("with confirmation refused, logged %+v, want only the original success %+v", lines, want)
	}

	r.exec(`update pull_request_heads set state = 'closed' where repo = $1 and number = 1`, wRepo)
	r.exec(`drop trigger refuse_verdict_confirmation on check_run_verdicts`)
	r.clock.Advance(2 * time.Hour)
	r.roundOf(r.writerOf(wApp, wRepo))
	want = append(want, postedLine{Msg: postedMsg, Repository: wRepo, PR: 1, Head: head1, CheckRunID: id, Conclusion: "failure", Revision: second})
	if lines := r.postedLines(); !slices.Equal(lines, want) {
		t.Fatalf("after closing the pull request, logged %+v, want the acknowledged failure after the original success %+v", lines, want)
	}
	if writes := r.github.Posted(); len(writes) != 2 {
		t.Fatalf("recovering the acknowledged update caused another check write, got %+v", writes)
	}
}

func TestACompletePublisherWithoutAMatchingRunLeavesTheHeadOwed(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.publisher.completeWithoutWriting = true
	r.round()
	if mark := r.markOf(issue1); mark.rows != 1 || mark.failures != 1 {
		t.Fatalf("a complete publisher with no confirmed journal run left %+v, want one failed mark", mark)
	}
	r.publisher.completeWithoutWriting = false
	r.clock.Advance(time.Minute)
	r.round()
	r.wantConclusion(head1, "success", "the retry published the missing run")
}
