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

// decisionRevision is the newest stored revision of number's decision at head, or 0.
func (r *writerRig) decisionRevision(number int, head string) int64 {
	r.t.Helper()
	var revision int64
	if err := r.db.Pool.QueryRow(r.t.Context(), `select coalesce(max(revision), 0) from verification_decisions where number = $1 and head_sha = $2`,
		number, head).Scan(&revision); err != nil {
		r.t.Fatal(err)
	}
	return revision
}

// TestASharedHeadLogsEachPullRequestWithItsOwnRevision holds #1 of ACME-1 and #2 of ACME-2 at one
// head, so the run carries the higher of their two revisions, #2's. Each pull request's line names
// the revision of its own decision, the one `dispatch verification --pr <pr> --revision <revision>`
// finds: #1 has no decision of #2's revision. When only #2's decision changes, the new run's lines
// name #2's new revision and #1's unchanged one.
func TestASharedHeadLogsEachPullRequestWithItsOwnRevision(t *testing.T) {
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
	// logged is each posted line as the first digit of its head, '#' and its pull request.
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
	restarted := &Writer{AppID: r.writer.AppID, Pool: r.writer.Pool, Reader: r.writer.Reader, Publisher: r.writer.Publisher,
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

func TestARefusedLogReceiptLeavesNoDuplicatePostedLines(t *testing.T) {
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
	if len(r.github.Posted()) != 1 {
		t.Fatal("the check run was not posted before the receipt fault")
	}
	r.exec(`drop trigger refuse_log_receipt on verification_logged_runs`)
	r.clock.Advance(time.Minute)
	r.round()
	if lines := r.postedLines(); len(lines) != 2 || lines[0].PR != 1 || lines[1].PR != 2 {
		t.Fatalf("posted lines = %+v, want exactly one per pull request", lines)
	}
	if r.marks(issue1)+r.marks(issue2) != 0 {
		t.Fatal("the successful receipt retry left marks owed")
	}
}

func TestAnUnreadPostIsLoggedBeforeAChangedDecisionPosts(t *testing.T) {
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

func TestACompletePublisherWithoutAMatchingRunLeavesTheHeadOwed(t *testing.T) {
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
