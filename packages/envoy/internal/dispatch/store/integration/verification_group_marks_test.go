package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const owedChannel = "dispatch_verification_owed"

const (
	wRepo      = "o/r"
	head1      = "1111111111111111111111111111111111111111"
	head2      = "2222222222222222222222222222222222222222"
	head3      = "3333333333333333333333333333333333333333"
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

type groupMarks struct {
	t  *testing.T
	db *store.Store
}

func newGroupMarks(t *testing.T) *groupMarks {
	t.Helper()
	t.Parallel()
	return &groupMarks{t: t, db: storetest.Open(t)}
}

func (g *groupMarks) exec(query string, args ...any) {
	g.t.Helper()
	if _, err := g.db.Pool.Exec(g.t.Context(), query, args...); err != nil {
		g.t.Fatalf("%s: %v", strings.Join(strings.Fields(query), " "), err)
	}
}

func (g *groupMarks) count(query string, args ...any) int {
	g.t.Helper()
	var n int
	if err := g.db.Pool.QueryRow(g.t.Context(), query, args...).Scan(&n); err != nil {
		g.t.Fatalf("%s: %v", strings.Join(strings.Fields(query), " "), err)
	}
	return n
}

func (g *groupMarks) recordGroup(head string) {
	g.t.Helper()
	g.exec(`insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ($1, $2, '', $3)
		on conflict (repo, head_sha) do update set received_at = now()`, wRepo, head, mainHead)
}

func (g *groupMarks) destroyGroup(head string) {
	g.t.Helper()
	g.exec(`update merge_window_merge_groups set destroyed_at = now() where repo = $1 and head_sha = $2`, wRepo, head)
}

func (g *groupMarks) readQueue(entries ...queued) {
	g.t.Helper()
	body, err := json.Marshal(entries)
	if err != nil {
		g.t.Fatal(err)
	}
	g.exec(`insert into merge_window_queues (repo, read_at, entries) values ($1, clock_timestamp(), $2::jsonb)
		on conflict (repo) do update set read_at = excluded.read_at, entries = excluded.entries`, wRepo, string(body))
}

func (g *groupMarks) moveHead(number int, head string) {
	g.t.Helper()
	tag, err := g.db.Pool.Exec(g.t.Context(), `update pull_request_heads set head_sha = $3 where lower(repo) = lower($1) and number = $2`,
		wRepo, number, head)
	if err != nil {
		g.t.Fatal(err)
	}
	if tag.RowsAffected() == 0 {
		g.exec(`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state)
			values ($1, $2, $3, 'feature', 'main', 'open')`, wRepo, number, head)
	}
}

func (g *groupMarks) members(head string) []string {
	g.t.Helper()
	rows, err := g.db.Pool.Query(g.t.Context(), `
		select '#' || number || '@' || member_head from verification_group_members
		where repo = $1 and head_sha = $2 order by position, number`, wRepo, head)
	if err != nil {
		g.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var member string
		if err := rows.Scan(&member); err != nil {
			g.t.Fatal(err)
		}
		out = append(out, member)
	}
	if err := rows.Err(); err != nil {
		g.t.Fatal(err)
	}
	return out
}

func (g *groupMarks) mark(head string) int64 {
	g.t.Helper()
	var mark int64
	err := g.db.Pool.QueryRow(g.t.Context(), `select coalesce(max(mark), 0) from verification_owed_groups where repo = $1 and head_sha = $2`,
		wRepo, head).Scan(&mark)
	if err != nil {
		g.t.Fatal(err)
	}
	return mark
}

func (g *groupMarks) clearMarks() { g.t.Helper(); g.exec(`delete from verification_owed_groups`) }

func (g *groupMarks) bind() {
	g.t.Helper()
	g.exec(`select verification_bind_stored_groups($1)`, wRepo)
}

func (g *groupMarks) bindsOwed() int {
	g.t.Helper()
	return g.count(`select count(*) from verification_owed_group_binds where lower(repo) = lower($1)`, wRepo)
}

func (g *groupMarks) clearBinds() { g.t.Helper(); g.exec(`delete from verification_owed_group_binds`) }

func member(number int, head string) string { return fmt.Sprintf("#%d@%s", number, head) }

func wantMembers(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("members = %v, want %v", got, want)
	}
}

// A read of the merge queue asks the writer to bind its groups and marks each live group owed. The
// writer binds each recorded group the read lists to the entries up to the group's last one, at the
// heads it lists. A group that the window records later is marked, and binds from the last stored
// read where that read lists it.
func TestAQueueReadBindsEachRecordedGroupToTheEntriesUpToItsLastOne(t *testing.T) {
	g := newGroupMarks(t)
	g.recordGroup(groupOne)
	g.readQueue(
		queued{Number: 7, Head: head1, Group: groupOne, Position: 1, State: "QUEUED"},
		queued{Number: 8, Head: head2, Group: groupOne, Position: 2, State: "QUEUED"},
		queued{Number: 9, Head: head3, Group: groupTwo, Position: 3, State: "QUEUED"},
	)
	if g.bindsOwed() == 0 {
		t.Fatal("the queue read asked for no binding")
	}
	g.bind()
	wantMembers(t, g.members(groupOne), member(7, head1), member(8, head2))
	wantMembers(t, g.members(groupTwo))
	if g.mark(groupOne) == 0 {
		t.Fatal("the queue read left the live group unmarked")
	}
	if g.mark(groupTwo) != 0 {
		t.Fatal("a group the window does not record was marked")
	}

	g.recordGroup(groupTwo)
	g.bind()
	wantMembers(t, g.members(groupTwo), member(7, head1), member(8, head2), member(9, head3))
	if g.mark(groupTwo) == 0 {
		t.Fatal("the recorded group was left unmarked")
	}
}

// A group's members are fixed at the first read that binds it: a later read that lists another head
// for a member changes nothing bound, and it marks the group again with a new mark.
func TestALaterQueueReadKeepsTheHeadsAGroupWasBoundAt(t *testing.T) {
	g := newGroupMarks(t)
	g.recordGroup(groupOne)
	g.readQueue(queued{Number: 7, Head: head1, Group: groupOne, Position: 1, State: "QUEUED"})
	g.bind()
	first := g.mark(groupOne)
	g.readQueue(queued{Number: 7, Head: head2, Group: groupOne, Position: 1, State: "QUEUED"})
	g.bind()
	wantMembers(t, g.members(groupOne), member(7, head1))
	if again := g.mark(groupOne); again == 0 || again == first {
		t.Fatalf("mark after a changed read = %d, want a new mark after %d", again, first)
	}
}

// A read equal to the last one stored marks nothing, so a reconcile pass that finds the queue as it
// was does not decide every group again.
func TestAQueueReadEqualToTheLastOneMarksNothing(t *testing.T) {
	g := newGroupMarks(t)
	g.recordGroup(groupOne)
	entries := []queued{{Number: 7, Head: head1, Group: groupOne, Position: 1, State: "QUEUED"}}
	g.readQueue(entries...)
	g.clearMarks()
	g.clearBinds()
	g.readQueue(entries...)
	if g.mark(groupOne) != 0 || g.bindsOwed() != 0 {
		t.Fatal("an unchanged queue read marked the group or asked for a binding")
	}
	g.readQueue(queued{Number: 7, Head: head1, Group: groupOne, Position: 1, State: "AWAITING_CHECKS"})
	if g.mark(groupOne) == 0 {
		t.Fatal("a changed queue read left the group unmarked")
	}
}

// A group stays unbound while an entry up to its last one names no pull request or head, and a
// later read that names them binds it.
func TestAGroupStaysUnboundWhileAnEntryBeforeItNamesNoHead(t *testing.T) {
	g := newGroupMarks(t)
	g.recordGroup(groupOne)
	g.readQueue(
		queued{Number: 7, Group: groupOne, Position: 1, State: "QUEUED"},
		queued{Number: 8, Head: head2, Group: groupOne, Position: 2, State: "QUEUED"},
	)
	g.bind()
	wantMembers(t, g.members(groupOne))
	g.readQueue(
		queued{Head: head1, Group: groupOne, Position: 1, State: "QUEUED"},
		queued{Number: 8, Head: head2, Group: groupOne, Position: 2, State: "QUEUED"},
	)
	g.bind()
	wantMembers(t, g.members(groupOne))
	g.readQueue(
		queued{Number: 7, Head: head1, Group: groupOne, Position: 1, State: "QUEUED"},
		queued{Number: 8, Head: head2, Group: groupOne, Position: 2, State: "QUEUED"},
	)
	g.bind()
	wantMembers(t, g.members(groupOne), member(7, head1), member(8, head2))
}

// Queue order is GitHub's position where the read has one, whatever the order of the stored array.
func TestAGroupsMembersFollowTheQueuePositions(t *testing.T) {
	g := newGroupMarks(t)
	g.recordGroup(groupOne)
	g.readQueue(
		queued{Number: 9, Head: head3, Position: 3, State: "QUEUED"},
		queued{Number: 8, Head: head2, Group: groupOne, Position: 2, State: "QUEUED"},
		queued{Number: 7, Head: head1, Position: 1, State: "QUEUED"},
	)
	g.bind()
	wantMembers(t, g.members(groupOne), member(7, head1), member(8, head2))
}

// Where an entry of the read has no position, the read's own order is the queue's order: an
// entry before the group's last one stays a member, wherever its position would sort.
func TestAQueueReadWithAMissingPositionKeepsTheReadsOrder(t *testing.T) {
	g := newGroupMarks(t)
	g.recordGroup(groupOne)
	g.readQueue(
		queued{Number: 7, Head: head1, State: "QUEUED"},
		queued{Number: 8, Head: head2, Group: groupOne, Position: 2, State: "QUEUED"},
	)
	g.bind()
	wantMembers(t, g.members(groupOne), member(7, head1), member(8, head2))
}

// A read binds a member only at the head Dispatch stores for its pull request: a read that lists
// another head, as one can while GitHub has not yet dropped a pushed pull request from its queue,
// binds nothing. Once Dispatch stores the listed head, the head write asks for a binding, and the
// group binds from the stored read with no new read. A pull request Dispatch stores no head for
// binds at the listed head. A write of a pull request that keeps its head asks for no binding.
func TestAGroupBindsAMemberOnlyAtTheHeadDispatchStores(t *testing.T) {
	g := newGroupMarks(t)
	g.moveHead(7, head1)
	g.recordGroup(groupOne)
	g.readQueue(
		queued{Number: 7, Head: head2, Group: groupOne, Position: 1, State: "QUEUED"},
		queued{Number: 8, Head: head3, Group: groupOne, Position: 2, State: "QUEUED"},
	)
	g.bind()
	wantMembers(t, g.members(groupOne))
	g.clearBinds()
	g.exec(`update pull_request_heads set state = 'closed' where lower(repo) = lower($1) and number = 7`, wRepo)
	if n := g.bindsOwed(); n != 0 {
		t.Fatalf("a write that kept #7's head asked for %d bindings, want none", n)
	}
	g.moveHead(7, head2)
	if g.bindsOwed() == 0 {
		t.Fatal("#7's new head asked for no binding")
	}
	g.bind()
	wantMembers(t, g.members(groupOne), member(7, head2), member(8, head3))
}

// A destroyed group gets no new mark, and the writer ends the marks it had; a group the window's
// retention deletes takes its members and decisions with it.
func TestADestroyedGroupGetsNoMarkAndADeletedOneTakesItsRows(t *testing.T) {
	g := newGroupMarks(t)
	g.recordGroup(groupOne)
	g.recordGroup(groupTwo)
	g.readQueue(
		queued{Number: 7, Head: head1, Group: groupOne, Position: 1, State: "QUEUED"},
		queued{Number: 8, Head: head2, Group: groupTwo, Position: 2, State: "QUEUED"},
	)
	g.bind()
	g.clearMarks()
	g.destroyGroup(groupOne)
	if g.mark(groupOne) != 0 {
		t.Fatal("the destroyed group got a mark")
	}
	g.readQueue(queued{Number: 8, Head: head2, Group: groupTwo, Position: 1, State: "QUEUED"})
	if g.mark(groupOne) != 0 {
		t.Fatal("a queue read marked a destroyed group")
	}
	g.moveHead(7, head3)
	if g.mark(groupOne) != 0 {
		t.Fatal("a member's new head marked a destroyed group")
	}
	g.exec(`insert into verification_group_decisions (repo, head_sha, pass, members, missing) values ($1, $2, true, '[]', '[]')`, wRepo, groupOne)
	g.exec(`delete from merge_window_merge_groups where repo = $1 and head_sha = $2`, wRepo, groupOne)
	for _, table := range []string{"verification_group_members", "verification_group_decisions"} {
		if n := g.count(`select count(*) from `+table+` where repo = $1 and head_sha = $2`, wRepo, groupOne); n != 0 {
			t.Fatalf("%s keeps %d rows of the deleted group", table, n)
		}
	}
	wantMembers(t, g.members(groupTwo), member(7, head1), member(8, head2))
}

// A member's new head marks each live group that holds it, and so does a pull request that comes to
// a member's queued head, since it decides the run there too. A pull request that moves between
// commits no member is queued at marks none. A change of a member's state, one of the facts that
// decide which issue owns it and whether it decides at its head, marks its groups.
func TestAMembersNewHeadMarksTheLiveGroupsThatHoldIt(t *testing.T) {
	g := newGroupMarks(t)
	g.moveHead(7, head1)
	g.moveHead(9, mainHead)
	g.recordGroup(groupOne)
	g.recordGroup(groupTwo)
	g.readQueue(
		queued{Number: 7, Head: head1, Group: groupOne, Position: 1, State: "QUEUED"},
		queued{Number: 8, Head: head2, Group: groupTwo, Position: 2, State: "QUEUED"},
	)
	g.bind()
	g.clearMarks()
	g.moveHead(9, head3)
	if g.mark(groupOne) != 0 || g.mark(groupTwo) != 0 {
		t.Fatal("a pull request outside every group marked a group")
	}
	g.moveHead(9, head1)
	if g.mark(groupOne) == 0 || g.mark(groupTwo) == 0 {
		t.Fatalf("#9 at #7's queued head marked groups one %d and two %d, want both", g.mark(groupOne), g.mark(groupTwo))
	}
	g.clearMarks()
	g.moveHead(8, head2)
	if g.mark(groupOne) != 0 || g.mark(groupTwo) == 0 {
		t.Fatalf("a first head row of #8 marked groups one %d and two %d, want two alone", g.mark(groupOne), g.mark(groupTwo))
	}
	g.clearMarks()
	g.moveHead(7, head1)
	if g.mark(groupOne) != 0 {
		t.Fatal("an unchanged head marked the group")
	}
	g.moveHead(7, head3)
	if g.mark(groupOne) == 0 || g.mark(groupTwo) == 0 {
		t.Fatalf("#7's new head marked groups one %d and two %d, want both", g.mark(groupOne), g.mark(groupTwo))
	}
	g.clearMarks()
	g.exec(`update pull_request_heads set state = 'closed' where lower(repo) = lower($1) and number = 8`, wRepo)
	if g.mark(groupOne) != 0 || g.mark(groupTwo) == 0 {
		t.Fatalf("#8's close marked groups one %d and two %d, want two alone", g.mark(groupOne), g.mark(groupTwo))
	}
}

// A new decision at the head a group merges a member at marks each live group that holds a member
// queued there, the member's own decision or another pull request's that decides there too. A
// decision at another commit and a decision at a destroyed group's member head mark none.
func TestAMembersDecisionAtTheMergedHeadMarksTheGroup(t *testing.T) {
	g := newGroupMarks(t)
	decide := func(number int, head string) {
		t.Helper()
		g.exec(`insert into verification_decisions (repo, number, head_sha, issue_key, pass, legion_pr, counted, missing)
			values ($1, $2, $3, 'PROJ-1', true, true, '[]', '[]')`, wRepo, number, head)
	}
	g.recordGroup(groupOne)
	g.recordGroup(groupTwo)
	g.readQueue(
		queued{Number: 7, Head: head1, Group: groupOne, Position: 1, State: "QUEUED"},
		queued{Number: 8, Head: head2, Group: groupTwo, Position: 2, State: "QUEUED"},
	)
	g.bind()
	g.clearMarks()
	decide(7, mainHead)
	decide(9, head3)
	decide(7, groupOne)
	if g.mark(groupOne) != 0 || g.mark(groupTwo) != 0 {
		t.Fatalf("decisions at other commits marked groups one %d and two %d, want none", g.mark(groupOne), g.mark(groupTwo))
	}
	decide(8, head2)
	if g.mark(groupOne) != 0 || g.mark(groupTwo) == 0 {
		t.Fatalf("#8's decision at its merged head marked groups one %d and two %d, want two alone", g.mark(groupOne), g.mark(groupTwo))
	}
	g.clearMarks()
	decide(7, head1)
	if g.mark(groupOne) == 0 || g.mark(groupTwo) == 0 {
		t.Fatalf("#7's decision at its merged head marked groups one %d and two %d, want both", g.mark(groupOne), g.mark(groupTwo))
	}
	g.clearMarks()
	decide(9, head1)
	if g.mark(groupOne) == 0 || g.mark(groupTwo) == 0 {
		t.Fatalf("#9's decision at #7's merged head marked groups one %d and two %d, want both", g.mark(groupOne), g.mark(groupTwo))
	}
	g.clearMarks()
	g.destroyGroup(groupOne)
	decide(7, head1)
	if g.mark(groupOne) != 0 {
		t.Fatal("a member's decision marked a destroyed group")
	}
}

// Each mark wakes the writer on its channel.
func TestAGroupMarkWakesTheWriter(t *testing.T) {
	g := newGroupMarks(t)
	ctx, cancel := context.WithTimeout(g.t.Context(), 30*time.Second)
	defer cancel()
	conn, err := g.db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `listen `+owedChannel); err != nil {
		t.Fatal(err)
	}
	g.recordGroup(groupThree)
	wait, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	note, err := conn.Conn().WaitForNotification(wait)
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("the group's mark sent no notification")
	}
	if err != nil {
		t.Fatal(err)
	}
	if note.Channel != owedChannel {
		t.Fatalf("notification on %q, want %q", note.Channel, owedChannel)
	}
}

// A read of the merge queue and Dispatch storing the head it lists, in two transactions open at
// once, bind the group. Here the writer binds once the read commits and finds the old head, and the
// head write, which cannot see the read, still asks for a binding, so the writer binds the group
// from both committed rows.
func TestAQueueReadAndAHeadWriteOpenAtOnceBindTheGroup(t *testing.T) {
	g := newGroupMarks(t)
	ctx := t.Context()
	g.moveHead(7, head1)
	g.recordGroup(groupOne)
	headWrite, err := g.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = headWrite.Rollback(context.Background()) }()
	if _, err := headWrite.Exec(ctx, `update pull_request_heads set head_sha = $3 where lower(repo) = lower($1) and number = $2`, wRepo, 7, head2); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal([]queued{{Number: 7, Head: head2, Group: groupOne, Position: 1, State: "QUEUED"}})
	if err != nil {
		t.Fatal(err)
	}
	queueRead, err := g.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = queueRead.Rollback(context.Background()) }()
	if _, err := queueRead.Exec(ctx, `insert into merge_window_queues (repo, read_at, entries) values ($1, clock_timestamp(), $2::jsonb)
		on conflict (repo) do update set read_at = excluded.read_at, entries = excluded.entries`, wRepo, string(body)); err != nil {
		t.Fatal(err)
	}
	if err := queueRead.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	g.bind()
	wantMembers(t, g.members(groupOne))
	g.clearBinds()
	g.clearMarks()
	if err := headWrite.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if g.bindsOwed() == 0 {
		t.Fatal("the head write asked for no binding")
	}
	g.bind()
	wantMembers(t, g.members(groupOne), member(7, head2))
}

// verification_owe_group marks its groups in commit order, so two transactions that mark the same
// groups take their rows in one order. The window stores group two first, and the call reads the
// table by a scan, which reads the rows in the order they were stored.
func TestAGroupMarkTakesItsGroupsInCommitOrder(t *testing.T) {
	g := newGroupMarks(t)
	g.recordGroup(groupTwo)
	g.recordGroup(groupOne)
	g.clearMarks()
	ctx := t.Context()
	tx, err := g.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	for _, statement := range []string{
		`discard plans`, `set local enable_indexscan = off`, `set local enable_indexonlyscan = off`, `set local enable_bitmapscan = off`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(ctx, `select verification_owe_group($1, array[$2, $3]::text[])`, wRepo, groupTwo, groupOne); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if one, two := g.mark(groupOne), g.mark(groupTwo); one == 0 || two == 0 || one > two {
		t.Fatalf("marks: group one %d, group two %d, want group one marked first", one, two)
	}
}

// Two transactions that mark one group at once each add a mark of their own, so neither waits for the
// other's: a transaction that marks groups never waits on a mark, whatever order it marks them in.
func TestTwoTransactionsMarkOneGroupWithoutWaiting(t *testing.T) {
	g := newGroupMarks(t)
	g.recordGroup(groupOne)
	ctx := t.Context()
	first, err := g.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(context.Background()) }()
	if _, err := first.Exec(ctx, `select verification_owe_group($1, array[$2]::text[])`, wRepo, groupOne); err != nil {
		t.Fatal(err)
	}
	second, err := g.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Rollback(context.Background()) }()
	if _, err := second.Exec(ctx, `set local lock_timeout = '2s'`); err != nil {
		t.Fatal(err)
	}
	if _, err := second.Exec(ctx, `select verification_owe_group($1, array[$2]::text[])`, wRepo, groupOne); err != nil {
		t.Fatalf("the second transaction waited for the first one's mark: %v", err)
	}
	for _, tx := range []interface{ Commit(context.Context) error }{first, second} {
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if n := g.count(`select count(*) from verification_owed_groups where head_sha = $1`, groupOne); n != 3 {
		t.Fatalf("group one holds %d marks, want the recording's and one of each transaction", n)
	}
}

// An issue link can make its issue own the pull request it names, so a link that names a member
// marks the member's groups when it comes, when it goes and when it names another issue, and so does
// a link that names a pull request open at a member's queued head. A link that names a pull request
// no group holds marks none.
func TestAnIssueLinkThatNamesAMemberMarksItsGroups(t *testing.T) {
	g := newGroupMarks(t)
	g.exec(`insert into projects (key, name, default_assignee) values ('PROJ', 'Project', 'alice')`)
	for _, key := range []string{"PROJ-1", "PROJ-2"} {
		g.exec(`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1, 'PROJ', (select count(*) + 1 from issues where project_key = 'PROJ'), $1, 'todo', '{"kind":"system","id":"test"}', $1)`, key)
	}
	g.moveHead(7, head1)
	g.moveHead(8, head2)
	g.moveHead(9, head1)
	g.recordGroup(groupOne)
	g.recordGroup(groupTwo)
	g.readQueue(
		queued{Number: 8, Head: head2, Group: groupTwo, Position: 1, State: "QUEUED"},
		queued{Number: 7, Head: head1, Group: groupOne, Position: 2, State: "QUEUED"},
	)
	g.bind()
	wantMembers(t, g.members(groupOne), member(8, head2), member(7, head1))
	link := func(query, pull string) {
		t.Helper()
		g.clearMarks()
		g.exec(query, "https://github.com/"+wRepo+"/pull/"+pull)
	}
	link(`insert into issue_external_links (issue_key, url, kind) values ('PROJ-1', $1, 'github')`, "10")
	if g.mark(groupOne) != 0 || g.mark(groupTwo) != 0 {
		t.Fatalf("a link to #10, which no group holds, marked groups one %d and two %d, want none", g.mark(groupOne), g.mark(groupTwo))
	}
	link(`insert into issue_external_links (issue_key, url, kind) values ('PROJ-1', $1, 'github')`, "8")
	if g.mark(groupOne) == 0 || g.mark(groupTwo) == 0 {
		t.Fatalf("a link to #8 marked groups one %d and two %d, want both", g.mark(groupOne), g.mark(groupTwo))
	}
	link(`update issue_external_links set issue_key = 'PROJ-2' where url = $1`, "8")
	if g.mark(groupOne) == 0 || g.mark(groupTwo) == 0 {
		t.Fatalf("a link to #8 that names another issue marked groups one %d and two %d, want both", g.mark(groupOne), g.mark(groupTwo))
	}
	link(`delete from issue_external_links where url = $1`, "8")
	if g.mark(groupOne) == 0 || g.mark(groupTwo) == 0 {
		t.Fatalf("removing the link to #8 marked groups one %d and two %d, want both", g.mark(groupOne), g.mark(groupTwo))
	}
	link(`insert into issue_external_links (issue_key, url, kind) values ('PROJ-1', $1, 'github')`, "9")
	if g.mark(groupOne) == 0 || g.mark(groupTwo) != 0 {
		t.Fatalf("a link to #9, open at #7's queued head, marked groups one %d and two %d, want one alone", g.mark(groupOne), g.mark(groupTwo))
	}
}
