package verification

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	groupOne   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa1"
	groupTwo   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa2"
	groupThree = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa3"
	mainHead   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

type queued struct {
	Number   int    `json:"number,omitempty"`
	Head     string `json:"head,omitempty"`
	Group    string `json:"group,omitempty"`
	Position int    `json:"position,omitempty"`
	State    string `json:"state,omitempty"`
}

func (r *writerReader) split(issue string, number int, checkAt, acceptAt string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.checks[pullKey(issue, number)] = []Check{agentPass("k1", checkAt)}
	r.accept(issue, number, acceptAt)
}

func (r *writerRig) recordGroup(head string) {
	r.t.Helper()
	r.exec(`insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ($1, $2, '', $3)
		on conflict (repo, head_sha) do nothing`, wRepo, head, mainHead)
}

func (r *writerRig) readQueue(entries ...queued) {
	r.t.Helper()
	body, err := json.Marshal(entries)
	if err != nil {
		r.t.Fatal(err)
	}
	r.exec(`insert into merge_window_queues (repo, read_at, entries) values ($1, clock_timestamp(), $2::jsonb)
		on conflict (repo) do update set read_at = excluded.read_at, entries = excluded.entries`, wRepo, string(body))
}

func (r *writerRig) moveHead(number int, head string) {
	r.t.Helper()
	r.exec(`update pull_request_heads set head_sha = $3 where lower(repo) = lower($1) and number = $2`, wRepo, number, head)
}

func (r *writerRig) drain() {
	r.t.Helper()
	for range 10 {
		if !r.round() && r.count(`select count(*) from verification_owed_groups where due_at <= now()`) == 0 &&
			r.count(`select count(*) from verification_owed_group_binds`) == 0 &&
			r.count(`select count(*) from verification_owed where due_at <= now()`) == 0 {
			return
		}
	}
	r.t.Fatal("marks were still due after ten rounds")
}

func (r *writerRig) run(head string) (conclusion, title, summary string) {
	r.t.Helper()
	posted, ok := r.runs()[head]
	if !ok {
		return "", "", ""
	}
	return posted.Conclusion, posted.Title, posted.Summary
}

func (r *writerRig) members(head string) string {
	r.t.Helper()
	var out string
	if err := r.db.Pool.QueryRow(r.t.Context(), `
		select coalesce(string_agg('#' || number || '@' || left(member_head, 10), ' ' order by position, number), '')
		from verification_group_members where repo = $1 and head_sha = $2`, wRepo, head).Scan(&out); err != nil {
		r.t.Fatal(err)
	}
	return out
}

// The G1 case of the rerun checks: a merge group passes with the member heads it merges, a member
// that moves after its group passed fails that group, and the group that merges the new head waits
// for, and then takes, the member's decision at that new head alone.
func TestAMergeGroupPassesOnlyWithTheMemberHeadsItMerges(t *testing.T) {
	r := newWriterRig(t)
	r.pull(7, head1, issue1)
	r.pull(8, head2, issue2)
	r.reader.pass(issue1, 7, head1)
	r.reader.pass(issue2, 8, head2)
	r.drain()

	r.recordGroup(groupOne)
	r.readQueue(
		queued{Number: 7, Head: head1, Group: groupOne, Position: 1, State: "QUEUED"},
		queued{Number: 8, Head: head2, Group: groupOne, Position: 2, State: "QUEUED"},
	)
	r.drain()
	conclusion, title, _ := r.run(groupOne)
	if conclusion != "success" || title != "Every pull request of this merge group passes" {
		t.Fatalf("group one's run = %q %q, want success", conclusion, title)
	}
	var revision int64
	if err := r.db.Pool.QueryRow(r.t.Context(), `
		select v.decision_revision from check_run_verdicts v
		where v.repo = $1 and v.head_sha = $2 and v.check_name = 'Dispatch verification' and v.confirmed and v.app_id = $3`,
		wRepo, groupOne, wApp).Scan(&revision); err != nil {
		t.Fatalf("the journal holds no confirmed run at the group commit: %v", err)
	}
	if newest := r.count(`select max(revision)::integer from verification_group_decisions where repo = $1 and head_sha = $2`, wRepo, groupOne); int64(newest) != revision {
		t.Fatalf("the journal's run names decision %d, want the group's newest, %d", revision, newest)
	}

	r.moveHead(7, head3)
	r.clearMarks()
	r.drain()
	conclusion, title, summary := r.run(groupOne)
	if conclusion != "failure" || title != "#7 of this merge group does not pass" || !strings.Contains(summary, "#7 moved to 3333333333") {
		t.Fatalf("group one after #7 moved = %q %q\n%s\nwant a failure that names #7's move", conclusion, title, summary)
	}

	r.exec(`update merge_window_merge_groups set destroyed_at = now() where repo = $1 and head_sha = $2`, wRepo, groupOne)
	r.recordGroup(groupTwo)
	r.readQueue(
		queued{Number: 7, Head: head3, Group: groupTwo, Position: 1, State: "QUEUED"},
		queued{Number: 8, Head: head2, Group: groupTwo, Position: 2, State: "QUEUED"},
	)
	r.drain()
	if conclusion, _, _ := r.run(groupTwo); conclusion != "" {
		t.Fatalf("group two got a run %q before #7 was decided at its new head, want none", conclusion)
	}
	if got, want := r.members(groupOne), "#7@1111111111 #8@2222222222"; got != want {
		t.Fatalf("group one merges %q, want %q", got, want)
	}
	if got, want := r.members(groupTwo), "#7@3333333333 #8@2222222222"; got != want {
		t.Fatalf("group two merges %q, want %q", got, want)
	}
	if conclusion, _, _ := r.run(groupOne); conclusion != "failure" {
		t.Fatalf("group one's run after its end = %q, want the failure it had", conclusion)
	}

	r.reader.failCheck(issue1, 7, head3)
	r.owe(issue1)
	r.drain()
	conclusion, title, _ = r.run(groupTwo)
	if conclusion != "failure" || title != "#7 of this merge group does not pass" {
		t.Fatalf("group two while #7 fails at head3 = %q %q, want failure", conclusion, title)
	}

	r.reader.pass(issue1, 7, head3)
	r.owe(issue1)
	r.drain()
	if conclusion, _, _ := r.run(groupTwo); conclusion != "success" {
		t.Fatalf("group two once #7 passes at head3 = %q, want success", conclusion)
	}
}

// The G1 control of a substituted commit: a decision stored at the group commit or at the commit
// that merged the member on the protected branch is no decision of the member, and the member's
// acceptance at either commit, with its check result at its queued head, is no acceptance there.
// The group does not pass until the member passes at its queued head. A check result at another
// commit is the reader's to refuse, since this test's reader answers a check as given:
// TestAPassOrAnAcceptanceAtAGroupOrSquashCommitPassesNoHead in api/tests/checks records k1's pass
// and the acceptance, each alone, at the group commit and at the squash commit, and reads the member
// through the verification route.
func TestAResultAtAnotherCommitPassesNoMember(t *testing.T) {
	r := newWriterRig(t)
	r.pull(7, head1, issue1)
	r.clearMarks()
	for _, other := range []string{groupOne, mainHead} {
		r.exec(`insert into verification_decisions (repo, number, head_sha, issue_key, pass, legion_pr, counted, missing)
			values ($1, 7, $2, $3, true, false, '[]', '[]')`, wRepo, other, issue1)
	}
	r.recordGroup(groupOne)
	r.readQueue(queued{Number: 7, Head: head1, Group: groupOne, Position: 1, State: "QUEUED"})
	r.drain()
	if conclusion := r.conclusion(groupOne); conclusion != "" {
		t.Fatalf("a decision at the group commit or the merged commit gave the group a run %q, want none", conclusion)
	}
	for _, other := range []string{groupOne, mainHead} {
		r.reader.split(issue1, 7, head1, other)
		r.owe(issue1)
		r.drain()
		if conclusion := r.conclusion(groupOne); conclusion != "failure" {
			t.Fatalf("with #7's acceptance at %s and its check result at its queued head, the group's run = %q, want failure", short(other), conclusion)
		}
	}
	r.reader.pass(issue1, 7, head1)
	r.owe(issue1)
	r.drain()
	if conclusion := r.conclusion(groupOne); conclusion != "success" {
		t.Fatalf("group once #7 passes at its queued head = %q, want success", conclusion)
	}
}

// A destroyed group starts no write, and a group the queue has not listed writes nothing.
func TestADestroyedOrUnlistedGroupGetsNoRun(t *testing.T) {
	r := newWriterRig(t)
	r.pull(7, head1, issue1)
	r.reader.pass(issue1, 7, head1)
	r.drain()
	r.recordGroup(groupOne)
	r.drain()
	if conclusion, _, _ := r.run(groupOne); conclusion != "" {
		t.Fatalf("a group no queue read listed got a run %q, want none", conclusion)
	}
	r.exec(`update merge_window_merge_groups set destroyed_at = now() where repo = $1 and head_sha = $2`, wRepo, groupOne)
	r.readQueue(queued{Number: 7, Head: head1, Group: groupOne, Position: 1, State: "QUEUED"})
	r.drain()
	if conclusion, _, _ := r.run(groupOne); conclusion != "" {
		t.Fatalf("a destroyed group got a run %q, want none", conclusion)
	}
	if n := r.count(`select count(*) from verification_owed_groups`); n != 0 {
		t.Fatalf("%d group marks left, want none", n)
	}
}

// At boot the writer marks each live group, since a change that reached a group while no writer ran
// left no mark. A destroyed group gets no mark, and a group whose run already carries its decision
// is not handed to the publisher again.
func TestTheCatchUpMarksEachLiveGroup(t *testing.T) {
	r := newWriterRig(t)
	r.pull(7, head1, issue1)
	r.reader.pass(issue1, 7, head1)
	r.drain()
	r.recordGroup(groupOne)
	r.readQueue(queued{Number: 7, Head: head1, Group: groupOne, Position: 1, State: "QUEUED"})
	r.drain()
	if conclusion := r.conclusion(groupOne); conclusion != "success" {
		t.Fatalf("group one = %q, want success", conclusion)
	}
	r.recordGroup(groupTwo)
	r.recordGroup(groupThree)
	r.exec(`update merge_window_merge_groups set destroyed_at = now() where repo = $1 and head_sha = $2`, wRepo, groupThree)
	r.exec(`delete from verification_owed_groups`)
	marked := func(head string) bool {
		t.Helper()
		return r.count(`select count(*) from verification_owed_groups where head_sha = $1`, head) > 0
	}
	r.catchUp(r.writer)
	if !marked(groupOne) || !marked(groupTwo) || marked(groupThree) {
		t.Fatalf("the catch-up marked groups one %v, two %v and three %v, want one and two", marked(groupOne), marked(groupTwo), marked(groupThree))
	}
	before := len(r.publisher.handed())
	r.drain()
	for _, post := range r.publisher.handed()[before:] {
		if post.Head == groupOne {
			t.Fatalf("group one, whose run carries its decision, was handed again: %s %q", post.Conclusion, post.Title)
		}
	}
	if marked(groupOne) {
		t.Fatal("group one keeps its mark after the round")
	}
}

// A member whose pull request loses its only issue after its group passed fails that group: the
// writer decides the group again when it decides the issue that owned the member.
func TestAMemberThatLosesItsIssueFailsItsGroup(t *testing.T) {
	r := newWriterRig(t)
	r.pull(7, head1, issue1)
	r.reader.pass(issue1, 7, head1)
	r.drain()
	r.recordGroup(groupOne)
	r.readQueue(queued{Number: 7, Head: head1, Group: groupOne, Position: 1, State: "QUEUED"})
	r.drain()
	if conclusion := r.conclusion(groupOne); conclusion != "success" {
		t.Fatalf("group one = %q, want success", conclusion)
	}
	r.exec(`update pull_request_heads set issue_key = null where lower(repo) = lower($1) and number = 7`, wRepo)
	r.drain()
	conclusion, title, summary := r.run(groupOne)
	if conclusion != "failure" || title != "#7 of this merge group does not pass" || !strings.Contains(summary, "#7 has no issue") {
		t.Fatalf("group one after #7 lost its issue = %q %q\n%s\nwant a failure that says #7 has no issue", conclusion, title, summary)
	}
}

// The group commit's run names no issue of a private project and no detail of its missing items.
func TestAPrivateMembersIssueIsNotNamedOnTheGroupCommit(t *testing.T) {
	r := newWriterRig(t)
	r.pull(7, head1, hidden)
	r.reader.pass(hidden, 7, head1)
	r.drain()
	r.recordGroup(groupOne)
	r.readQueue(queued{Number: 7, Head: head1, Group: groupOne, Position: 1, State: "QUEUED"})
	r.drain()
	conclusion, title, summary := r.run(groupOne)
	if conclusion != "success" || strings.Contains(title+summary, hidden) || !strings.Contains(summary, "an issue of a private project") {
		t.Fatalf("group one = %q %q\n%s\nwant a success that names no private issue", conclusion, title, summary)
	}
	r.reader.failCheck(hidden, 7, head1)
	r.owe(hidden)
	r.drain()
	conclusion, title, summary = r.run(groupOne)
	if conclusion != "failure" || strings.Contains(title+summary, hidden) || strings.Contains(summary, "k1") {
		t.Fatalf("group one = %q %q\n%s\nwant a failure that names no private issue or detail", conclusion, title, summary)
	}
}

// A live group that the release before recorded with its queue read, with no binding and no mark,
// is bound from the stored read and decided once the writer catches up at boot.
func TestTheCatchUpBindsAGroupThatNoReadBound(t *testing.T) {
	r := newWriterRig(t)
	r.pull(7, head1, issue1)
	r.reader.pass(issue1, 7, head1)
	r.drain()
	r.recordGroup(groupOne)
	r.readQueue(queued{Number: 7, Head: head1, Group: groupOne, Position: 1, State: "QUEUED"})
	r.exec(`delete from verification_group_members`)
	r.exec(`delete from verification_owed_groups`)
	r.catchUp(r.writer)
	r.drain()
	if got, want := r.members(groupOne), "#7@1111111111"; got != want {
		t.Fatalf("group one merges %q after the catch-up, want %q", got, want)
	}
	if conclusion := r.conclusion(groupOne); conclusion != "success" {
		t.Fatalf("group one after the catch-up = %q, want success", conclusion)
	}
}

// The writer logs a run it posts at a group commit once, as a run that no pull request decides:
// with pr 0 and the revision of the group decision the run carries. A failed read of the journal
// after the post keeps the group's mark, and the retry, which hands the publisher nothing since the
// run is posted, logs the line. A round that finds the run unchanged logs nothing again.
func TestAGroupRunIsLoggedOnceAndAFailedReadKeepsItsMark(t *testing.T) {
	r := newWriterRig(t)
	r.pull(7, head1, issue1)
	r.reader.pass(issue1, 7, head1)
	r.drain()
	groupLines := func() []postedLine {
		t.Helper()
		var lines []postedLine
		for _, line := range r.postedLines() {
			if line.Head == groupOne {
				lines = append(lines, line)
			}
		}
		return lines
	}
	groupMarks := func() int {
		t.Helper()
		return r.count(`select count(*) from verification_owed_groups where head_sha = $1`, groupOne)
	}
	r.recordGroup(groupOne)
	r.readQueue(queued{Number: 7, Head: head1, Group: groupOne, Position: 1, State: "QUEUED"})
	r.writer.failLogReads(errors.New("the journal is unreadable"))
	r.round()
	run, ok := r.runs()[groupOne]
	if !ok || run.Conclusion != "success" {
		t.Fatalf("group one's run = %+v, want a posted success", run)
	}
	if lines := groupLines(); len(lines) != 0 {
		t.Fatalf("a round that could not read the journal logged %+v", lines)
	}
	if n := groupMarks(); n != 1 {
		t.Fatalf("group one has %d marks after a post whose line is not logged, want its mark kept", n)
	}
	handed := len(r.publisher.handed())
	r.clock.Advance(time.Hour)
	r.round()
	if now := len(r.publisher.handed()); now != handed {
		t.Fatalf("the retry handed the publisher %d posts more, want none: the run is posted", now-handed)
	}
	revision := int64(r.count(`select max(revision)::integer from verification_group_decisions where repo = $1 and head_sha = $2`, wRepo, groupOne))
	want := postedLine{Msg: postedMsg, Repository: wRepo, PR: 0, Head: groupOne, CheckRunID: run.ID, Conclusion: "success", Revision: revision}
	if lines := groupLines(); len(lines) != 1 || lines[0] != want {
		t.Fatalf("the retry logged %+v, want exactly %+v", lines, want)
	}
	if n := groupMarks(); n != 0 {
		t.Fatalf("the retry that logged the run left %d marks of group one", n)
	}
	r.exec(`select verification_owe_group($1, array[$2::text])`, wRepo, groupOne)
	r.drain()
	if lines := groupLines(); len(lines) != 1 {
		t.Fatalf("a round that found group one's run unchanged logged it again: %+v", lines)
	}
}

func (r *writerReader) failRead(issue string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err == nil {
		delete(r.fail, issue)
		return
	}
	r.fail[issue] = err
}

// A member whose issue is owed a new decision is undecided, so the group waits: the stored decision
// may no longer count. Here #7's check fails after it passed, and the read of its issue's evidence
// fails, so the issue keeps its mark while the window records the group.
func TestAGroupWaitsWhileAMembersIssueIsOwed(t *testing.T) {
	r := newWriterRig(t)
	r.pull(7, head1, issue1)
	r.reader.pass(issue1, 7, head1)
	r.drain()
	r.reader.failCheck(issue1, 7, head1)
	r.reader.failRead(issue1, errors.New("the evidence is unreadable"))
	r.owe(issue1)
	r.recordGroup(groupOne)
	r.readQueue(queued{Number: 7, Head: head1, Group: groupOne, Position: 1, State: "QUEUED"})
	r.round()
	if n := r.marks(issue1); n != 1 {
		t.Fatalf("setup: %s has %d marks after a failed read, want its mark kept", issue1, n)
	}
	if conclusion, title, _ := r.run(groupOne); conclusion != "" {
		t.Fatalf("group one got %q %q while #7's issue is owed a new decision, want no run", conclusion, title)
	}
	r.reader.failRead(issue1, nil)
	r.clock.Advance(time.Hour)
	r.drain()
	if conclusion, title, _ := r.run(groupOne); conclusion != "failure" || title != "#7 of this merge group does not pass" {
		t.Fatalf("group one after #7's issue was decided again = %q %q, want a failure that names #7", conclusion, title)
	}
}

// The queue can list a pull request that Dispatch stores no head for. That member is undecided, so
// the group waits, since a failure makes GitHub drop the entry. Once Dispatch stores the pull request
// at the listed head, the group is decided.
func TestAGroupWaitsForAMemberThatDispatchStoresNoHeadFor(t *testing.T) {
	r := newWriterRig(t)
	r.pull(7, head1, issue1)
	r.reader.pass(issue1, 7, head1)
	r.drain()
	r.recordGroup(groupOne)
	r.readQueue(
		queued{Number: 7, Head: head1, Group: groupOne, Position: 1, State: "QUEUED"},
		queued{Number: 9, Head: head2, Group: groupOne, Position: 2, State: "QUEUED"},
	)
	r.drain()
	if got, want := r.members(groupOne), "#7@1111111111 #9@2222222222"; got != want {
		t.Fatalf("setup: group one merges %q, want %q", got, want)
	}
	if conclusion, title, _ := r.run(groupOne); conclusion != "" {
		t.Fatalf("group one got %q %q while Dispatch stores no head for #9, want no run", conclusion, title)
	}
	r.pull(9, head2, issue2)
	r.reader.pass(issue2, 9, head2)
	r.drain()
	if conclusion, title, _ := r.run(groupOne); conclusion != "success" {
		t.Fatalf("group one after Dispatch stored #9 = %q %q, want success", conclusion, title)
	}
}

// At boot the writer marks each live group, so a group whose answer changed while no writer ran is
// decided again. Here #7 loses its issue, and the marks that change made are lost with the restart.
func TestTheCatchUpDecidesAgainAGroupWhoseMemberLostItsIssue(t *testing.T) {
	r := newWriterRig(t)
	r.pull(7, head1, issue1)
	r.reader.pass(issue1, 7, head1)
	r.drain()
	r.recordGroup(groupOne)
	r.readQueue(queued{Number: 7, Head: head1, Group: groupOne, Position: 1, State: "QUEUED"})
	r.drain()
	if conclusion := r.conclusion(groupOne); conclusion != "success" {
		t.Fatalf("setup: group one = %q, want success", conclusion)
	}
	r.exec(`update pull_request_heads set issue_key = null where lower(repo) = lower($1) and number = 7`, wRepo)
	r.exec(`delete from verification_owed`)
	r.exec(`delete from verification_owed_groups`)
	r.catchUp(r.writer)
	r.drain()
	if conclusion, title, summary := r.run(groupOne); conclusion != "failure" || !strings.Contains(summary, "#7 has no issue") {
		t.Fatalf("group one after the catch-up = %q %q\n%s\nwant a failure that says #7 has no issue", conclusion, title, summary)
	}
}

// A member passes only where the run at its queued head passes: every pull request that decides
// there must pass, as the pull request's own Dispatch verification requires (decidingPulls). Here
// #9 of another issue is open at #7's head and fails there.
func TestAGroupFailsWhereTheRunAtAMembersHeadFails(t *testing.T) {
	r := newWriterRig(t)
	r.pull(7, head1, issue1)
	r.pull(9, head1, issue2)
	r.reader.pass(issue1, 7, head1)
	r.reader.failCheck(issue2, 9, head1)
	r.drain()
	if conclusion := r.conclusion(head1); conclusion != "failure" {
		t.Fatalf("setup: the run at #7's head = %q, want failure", conclusion)
	}
	r.recordGroup(groupOne)
	r.readQueue(queued{Number: 7, Head: head1, Group: groupOne, Position: 1, State: "QUEUED"})
	r.drain()
	if conclusion, title, summary := r.run(groupOne); conclusion != "failure" || title != "#7 of this merge group does not pass" || !strings.Contains(summary, "#9") {
		t.Fatalf("group one = %q %q\n%s\nwant a failure of #7 that names #9", conclusion, title, summary)
	}
}

// Where the window records a live group at a commit, only the group's decision is written there: an
// open pull request whose head is the group commit gets no run of its own there.
func TestAPullRequestAtALiveGroupCommitLeavesTheGroupsRun(t *testing.T) {
	r := newWriterRig(t)
	r.pull(7, head1, issue1)
	r.reader.pass(issue1, 7, head1)
	r.drain()
	r.recordGroup(groupOne)
	r.readQueue(queued{Number: 7, Head: head1, Group: groupOne, Position: 1, State: "QUEUED"})
	r.drain()
	if conclusion := r.conclusion(groupOne); conclusion != "success" {
		t.Fatalf("setup: group one = %q, want success", conclusion)
	}
	r.pull(11, groupOne, issue3)
	r.reader.failCheck(issue3, 11, groupOne)
	r.owe(issue3)
	r.drain()
	if conclusion, title, _ := r.run(groupOne); conclusion != "success" || title != "Every pull request of this merge group passes" {
		t.Fatalf("group one's run = %q %q after #11 opened at the group commit, want the group's success", conclusion, title)
	}
}

// A group that waits on a member with no decision yet is decided again when the member loses its
// issue, and fails.
func TestAWaitingGroupIsDecidedAgainWhenAMemberLosesItsIssue(t *testing.T) {
	r := newWriterRig(t)
	r.pull(7, head1, issue1)
	r.reader.failRead(issue1, errors.New("the evidence is unreadable"))
	r.recordGroup(groupOne)
	r.readQueue(queued{Number: 7, Head: head1, Group: groupOne, Position: 1, State: "QUEUED"})
	r.round()
	if conclusion, _, _ := r.run(groupOne); conclusion != "" {
		t.Fatalf("setup: group one got %q while #7 is undecided, want no run", conclusion)
	}
	if n := r.count(`select count(*) from verification_owed_groups where head_sha = $1`, groupOne); n != 0 {
		t.Fatalf("setup: the waiting group keeps %d marks, want none", n)
	}
	r.reader.failRead(issue1, nil)
	r.exec(`update pull_request_heads set issue_key = null where lower(repo) = lower($1) and number = 7`, wRepo)
	r.drain()
	if conclusion, title, summary := r.run(groupOne); conclusion != "failure" || !strings.Contains(summary, "#7 has no issue") {
		t.Fatalf("group one after #7 lost its issue = %q %q\n%s\nwant a failure that says #7 has no issue", conclusion, title, summary)
	}
}

// A read of the merge queue and the head write it waits for, in two transactions open at once, bind
// the group whichever commits last, with a round of the writer between the two commits. The round
// finds the read and the old head, so the group stays unbound; the head write, which could not see
// the read, still asks for a binding, and the writer binds the group once it commits.
func TestAQueueReadAndAHeadWriteOpenAtOnceBindTheGroupAcrossARound(t *testing.T) {
	r := newWriterRig(t)
	r.pull(7, head1, issue1)
	r.reader.pass(issue1, 7, head2)
	r.drain()
	r.recordGroup(groupOne)
	ctx := t.Context()
	headWrite, err := r.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = headWrite.Rollback(context.Background()) }()
	if _, err := headWrite.Exec(ctx, `update pull_request_heads set head_sha = $2 where lower(repo) = lower($1) and number = 7`, wRepo, head2); err != nil {
		t.Fatal(err)
	}
	r.readQueue(queued{Number: 7, Head: head2, Group: groupOne, Position: 1, State: "QUEUED"})
	r.drain()
	if got := r.members(groupOne); got != "" {
		t.Fatalf("setup: group one merges %q while Dispatch stores #7 at its old head, want no binding", got)
	}
	if err := headWrite.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	r.drain()
	if got, want := r.members(groupOne), "#7@2222222222"; got != want {
		t.Fatalf("group one merges %q once the head write committed, want %q", got, want)
	}
	if conclusion := r.conclusion(groupOne); conclusion != "success" {
		t.Fatalf("group one once the head write committed = %q, want success", conclusion)
	}
}

// A pull request whose head is a live group commit is decided, and its decision is stored, since a
// group that merges a pull request at that commit judges it by every decision there. Its run is the
// group's, so the commit gets no run of its own.
func TestAPullRequestAtALiveGroupCommitKeepsItsDecision(t *testing.T) {
	r := newWriterRig(t)
	r.recordGroup(groupOne)
	r.pull(11, groupOne, issue3)
	r.reader.failCheck(issue3, 11, groupOne)
	r.owe(issue3)
	r.drain()
	if n := r.count(`select count(*) from verification_decisions
		where lower(repo) = lower($1) and number = 11 and head_sha = $2 and issue_key = $3 and not pass`, wRepo, groupOne, issue3); n != 1 {
		t.Fatalf("#11 at the live group commit has %d stored failures, want its decision stored", n)
	}
	if conclusion, title, _ := r.run(groupOne); conclusion != "" {
		t.Fatalf("the live group commit got #11's run %q %q, want none", conclusion, title)
	}
}

// A commit that the window records as a live group after the round read the live groups, and before
// the publisher posts, gets no run of its own: the group takes the commit, and the issue is owed
// again.
func TestAHeadThatBecomesALiveGroupCommitBeforeThePostGetsNoRunOfItsOwn(t *testing.T) {
	r := newWriterRig(t)
	r.pull(7, head1, issue1)
	r.reader.pass(issue1, 7, head1)
	r.clearMarks()
	r.owe(issue1)
	r.publisher.before = func(ctx context.Context, lease *pgxpool.Conn) {
		if _, err := lease.Exec(ctx, `insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ($1, $2, '', $3)
			on conflict (repo, head_sha) do nothing`, wRepo, head1, mainHead); err != nil {
			t.Error(err)
		}
	}
	r.round()
	if conclusion, title, _ := r.run(head1); conclusion != "" {
		t.Fatalf("#7's head got its own run %q %q after the window recorded a live group there, want none", conclusion, title)
	}
	if n := r.marks(issue1); n == 0 {
		t.Fatalf("%s has no mark after its post was superseded, want it owed again", issue1)
	}
}
