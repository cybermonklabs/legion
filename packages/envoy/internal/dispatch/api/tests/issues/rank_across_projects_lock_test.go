//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func testCrossRankRestarts(t *testing.T) {
	t.Run("two-runs", func(t *testing.T) {
		r := testserver.NewCrossRankRig(t, nil)
		a := r.Issue("AA", "M", 1)
		x, y := r.Issue("PP", "M", 2), r.Issue("QQ", "M", 3)
		z := r.Issue("RR", "M", 4)
		holder := r.HoldOwners(a, x, y, z)
		ctx, cancel := crossRankContext(t)
		defer cancel()
		moveX := r.Send(ctx, "equal X", http.MethodPatch, "/api/v1/issues/"+x, apitest.CrossRankPlace(a, y))
		moveY := r.Send(ctx, "equal Y", http.MethodPatch, "/api/v1/issues/"+y, apitest.CrossRankPlace(a, x))
		r.AwaitBehind(holder, "equal X", moveX)
		r.AwaitBehind(holder, "equal Y", moveY)
		if err := holder.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		answers := []*httptest.ResponseRecorder{testwait.Receive(t, "equal X", moveX), testwait.Receive(t, "equal Y", moveY)}
		for _, answer := range answers {
			if answer.Code != http.StatusOK {
				t.Fatalf("a move of the two runs: %d %s", answer.Code, answer.Body)
			}
		}
		keys := apitest.CrossRankKeys(r.Snapshot().Cards)
		if slices.Index(keys, a) != 0 || slices.Index(keys, z) != 3 {
			t.Fatalf("the two runs' order: %v; want %s first and %s last", keys, a, z)
		}
	})
	t.Run("new-run-member", func(t *testing.T) {
		r := testserver.NewCrossRankRig(t, nil)
		a, b := r.Issue("AA", "M", 1), r.Issue("BB", "M", 2)
		c := r.Issue("CC", "M", 4)
		moved := r.Issue("PP", "z", 5)
		holder := r.HoldOwners(c)
		ctx, cancel := crossRankContext(t)
		defer cancel()
		answer := r.Send(ctx, "joining run", http.MethodPatch, "/api/v1/issues/"+moved, apitest.CrossRankPlace(a, b))
		r.AwaitBehind(holder, "joining run", answer)
		joined := r.Issue("DD", "M", 3)
		before := r.Snapshot()
		joinedOwner := r.HoldOwners(joined)
		if err := holder.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		r.AwaitBehind(joinedOwner, "joining run", answer)
		rowWrite := testwait.Context(t)
		if _, err := joinedOwner.Exec(rowWrite, `update issues set title = title where key = $1`, joined); err != nil {
			t.Fatalf("a write of %s under its owner lock: %v; the move wrote its row without that lock", joined, err)
		}
		if err := joinedOwner.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		requireCrossRank(t, "joining run", answer, http.StatusOK)
		r.Between(moved, a, b, true)
		r.KeepsOthers(before, moved)
		r.Between(joined, b, c, true)
	})
}

func testCrossRankWaitsForCreate(t *testing.T) {
	trace := apitest.NewCrossRankTrace(func(s apitest.CrossRankStatement) bool {
		return s.Request == "Q create" && strings.Contains(s.SQL, "order by rank desc limit 1")
	})
	defer trace.Release()
	r := testserver.NewCrossRankRig(t, trace)
	a, q1, moved := r.Issue("AA", "M", 1), r.Issue("QQ", "M", 2), r.Issue("PP", "z", 3)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	create := r.Send(ctx, "Q create", http.MethodPost, "/api/v1/issues", map[string]any{"project": "QQ", "title": "New in Q", "force": true})
	testwait.Receive(t, "the create to read Q's last rank", trace.Arrived)
	move := r.Send(ctx, "equal move", http.MethodPatch, "/api/v1/issues/"+moved, apitest.CrossRankPlace(a, q1))
	r.RankKeyWaiter("QQ", "equal move", move)
	select {
	case response := <-move:
		t.Fatalf("the move finished without waiting for Q's rank key: %d %s", response.Code, response.Body)
	default:
	}
	trace.Release()
	created := apitest.CreatedIssue(t, "Q create", requireCrossRank(t, "Q create", create, http.StatusCreated))
	requireCrossRank(t, "equal move", move, http.StatusOK)
	r.Between(moved, a, q1, true)
	var shared int
	var last string
	if err := r.Db.Pool.QueryRow(context.Background(), `select count(*) - count(distinct rank),
		(select key from issues where project_key = 'QQ' order by rank desc limit 1) from issues where project_key = 'QQ'`).Scan(&shared, &last); err != nil {
		t.Fatal(err)
	}
	if shared != 0 || last != created.Key {
		t.Fatalf("Q holds %d shared ranks and %s last, want none and %s", shared, last, created.Key)
	}
}

// testCrossRankBesideAnEarlierCreate runs a write of this build beside a create of an earlier release,
// such as legion-envoy-v59.3.0 (aa4eb952): that create takes its project's
// owner lock and then waits for the project's board rank key. A write of this build that waits for the
// project's owner lock must hold no rank key while it waits, or the two wait on each other until
// PostgreSQL ends one of them with 40P01 and its request answers 500.
func testCrossRankBesideAnEarlierCreate(t *testing.T) {
	t.Run("create", func(t *testing.T) {
		r := testserver.NewCrossRankRig(t, nil)
		r.Issue("QQ", "M", 1)
		earlier := r.HoldProjectOwners("QQ")
		ctx, cancel := crossRankContext(t)
		defer cancel()
		create := r.Send(ctx, "create", http.MethodPost, "/api/v1/issues", map[string]any{"project": "QQ", "title": "New in Q", "force": true})
		r.AwaitBehind(earlier, "create", create)
		requireEarlierCreateTakesRankKey(t, earlier, "QQ")
		apitest.CreatedIssue(t, "create", requireCrossRank(t, "create", create, http.StatusCreated))
	})
	t.Run("move", func(t *testing.T) {
		r := testserver.NewCrossRankRig(t, nil)
		a, b, moved := r.Issue("TT", "A", 1), r.Issue("TT", "M", 2), r.Issue("TT", "z", 3)
		earlier := r.HoldProjectOwners("TT")
		ctx, cancel := crossRankContext(t)
		defer cancel()
		move := r.Send(ctx, "move", http.MethodPatch, "/api/v1/issues/"+moved, apitest.CrossRankPlace(a, b))
		r.AwaitBehind(earlier, "move", move)
		requireEarlierCreateTakesRankKey(t, earlier, "TT")
		requireCrossRank(t, "move", move, http.StatusOK)
		r.Between(moved, a, b, false)
		requireBackOffs(t, r, "move", 1)
	})
	t.Run("equal move", func(t *testing.T) {
		r := testserver.NewCrossRankRig(t, nil)
		a, b, moved := r.Issue("AA", "M", 1), r.Issue("BB", "M", 2), r.Issue("PP", "z", 3)
		earlier := r.HoldProjectOwners("PP")
		ctx, cancel := crossRankContext(t)
		defer cancel()
		move := r.Send(ctx, "equal move", http.MethodPatch, "/api/v1/issues/"+moved, apitest.CrossRankPlace(a, b))
		r.AwaitBehind(earlier, "equal move", move)
		requireEarlierCreateTakesRankKey(t, earlier, "PP")
		requireCrossRank(t, "equal move", move, http.StatusOK)
		r.Between(moved, a, b, true)
		requireBackOffs(t, r, "equal move", 1)
	})
}

// testCrossRankWritesFinishUnderContention sends creates and board moves of two projects at once to one
// build. A create that finds its project's board rank key held, and a move that holds a rank key and
// finds an owner lock of a project whose order it publishes held, lets go of everything, waits for that
// lock alone and starts again. Each write of the wave must answer within bound of the wave's start. The
// limit on one write's back-offs, the number of other writes in the wave (29), is a ceiling measured on
// this wave and not a proof: a write that backed off can take the lock again before a write that waits,
// so one write can lose to the same other write more than once. Waves at the change that added this
// test reached 18, always a move between equal neighbours, which tries the key of each of its projects.
func testCrossRankWritesFinishUnderContention(t *testing.T) {
	const creates, bound = 24, 60 * time.Second
	r := testserver.NewCrossRankRig(t, nil)
	ordinal := 0
	issue := func(project, rank string) string {
		ordinal++
		return r.Issue(project, rank, ordinal)
	}
	// Each move has neighbours of its own that are next to each other on the board and that no other
	// write of the wave moves, and the creates land after the projects' last cards, so a move meets the
	// others only on their locks.
	type move struct {
		moved, after, before string
		equal                bool
	}
	moves := []move{
		{moved: issue("AA", "U"), after: issue("BB", "B"), before: issue("BB", "D")},
		{moved: issue("BB", "V"), after: issue("AA", "F"), before: issue("AA", "H")},
		{moved: issue("AA", "W"), after: issue("BB", "J"), before: issue("BB", "L")},
		{moved: issue("BB", "X"), after: issue("AA", "N"), before: issue("AA", "P")},
		{moved: issue("BB", "Y"), after: issue("AA", "R"), before: issue("BB", "R"), equal: true},
		{moved: issue("AA", "Z"), after: issue("AA", "T"), before: issue("BB", "T"), equal: true},
	}
	issue("AA", "x")
	issue("BB", "y")
	type write struct {
		name   string
		status int
		answer <-chan *httptest.ResponseRecorder
	}
	ctx, cancel := context.WithTimeout(testwait.Context(t), bound)
	defer cancel()
	start := time.Now()
	var writes []write
	for index := range creates {
		project := []string{"AA", "BB"}[index%2]
		name := fmt.Sprintf("create %d in %s", index, project)
		writes = append(writes, write{name, http.StatusCreated, r.Send(ctx, name, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": project, "title": "Wave " + name, "force": true})})
	}
	for index, m := range moves {
		name := fmt.Sprintf("move %d of %s", index, m.moved)
		writes = append(writes, write{name, http.StatusOK, r.Send(ctx, name, http.MethodPatch, "/api/v1/issues/"+m.moved,
			apitest.CrossRankPlace(m.after, m.before))})
	}
	for _, w := range writes {
		select {
		case answer := <-w.answer:
			if answer.Code != w.status {
				t.Errorf("%s: %d %s, want %d", w.name, answer.Code, answer.Body, w.status)
			}
		case <-ctx.Done():
			t.Fatalf("%s did not answer within %s of the wave's start", w.name, bound)
		}
	}
	t.Logf("the wave of %d writes answered in %s", len(writes), time.Since(start).Round(time.Millisecond))
	most := 0
	for _, w := range writes {
		backOffs, ok := crossRankBackOffs(r.Trace.Of(w.name))
		if !ok {
			t.Errorf("%s: its statements hold no try of a lock, so its back-offs are UNKNOWN", w.name)
			continue
		}
		t.Logf("%s started again %d times", w.name, backOffs)
		most = max(most, backOffs)
		if backOffs > len(writes)-1 {
			t.Errorf("%s started again %d times, more than the %d other writes of the wave", w.name, backOffs, len(writes)-1)
		}
	}
	t.Logf("the most back-offs of one write: %d", most)
	for _, m := range moves {
		r.Between(m.moved, m.after, m.before, m.equal)
	}
}

// crossRankBackOffs counts the times a write started again after it found a lock it tried held. Each
// attempt of a create tries its project's board rank key once; each attempt of a move between unequal
// neighbours tries the owner locks of the projects whose order it publishes; each attempt of a move
// between equal neighbours tries its rank keys, and then those owners where it got the keys. ok is false
// where the statements hold no try at all, which counts nothing.
func crossRankBackOffs(statements []apitest.CrossRankStatement) (backOffs int, ok bool) {
	rankTries, ownerTries := 0, 0
	for _, s := range statements {
		switch {
		case strings.Contains(s.SQL, "pg_try_advisory_xact_lock"):
			rankTries++
		case strings.Contains(s.SQL, "owner_lock('try'"):
			ownerTries++
		}
	}
	attempts := max(rankTries, ownerTries)
	return max(attempts-1, 0), attempts > 0
}

// requireBackOffs fails unless the request name started again want times after a lock it tried was held.
func requireBackOffs(t *testing.T, r *apitest.CrossRankRig, name string, want int) {
	t.Helper()
	backOffs, ok := crossRankBackOffs(r.Trace.Of(name))
	if !ok || backOffs != want {
		t.Errorf("%s started again %d times (a try seen: %t), want %d", name, backOffs, ok, want)
	}
}

// requireEarlierCreateTakesRankKey takes project's board rank key in earlier, which holds the project's
// owner lock, as the earlier release's create does next, and commits.
func requireEarlierCreateTakesRankKey(t *testing.T, earlier pgx.Tx, project string) {
	t.Helper()
	if _, err := earlier.Exec(testwait.Context(t), `select pg_advisory_xact_lock(hashtext('issue-rank:' || $1))`, project); err != nil {
		t.Fatalf("the earlier release's create in %s took its owner lock and could not take the board rank key next: %v", project, err)
	}
	if err := earlier.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func testCrossRankCollidingKeys(t *testing.T) {
	r := testserver.NewCrossRankRig(t, nil)
	var pair []string
	if err := r.Db.Pool.QueryRow(context.Background(), `select array_agg(p order by p collate "C") from (
		select p from (select 'K' || n as p from generate_series(1, 400000) as n) names
		where hashtext('issue-rank:' || p) = (
			select hashtext('issue-rank:' || ('K' || n)) from generate_series(1, 400000) as n
			group by 1 having count(*) > 1 limit 1)
		limit 2) found`).Scan(&pair); err != nil || len(pair) != 2 {
		t.Fatalf("find two project names of one rank key: %v %v", pair, err)
	}
	p, tt := pair[0], pair[1]
	if r.RankKey(p) != r.RankKey(tt) {
		t.Fatalf("%s and %s give keys %d and %d", p, tt, r.RankKey(p), r.RankKey(tt))
	}
	var rr string
	if err := r.Db.Pool.QueryRow(context.Background(), `select p from (select 'K' || n as p from generate_series(1, 400000) as n) names
		where p collate "C" > $1::text collate "C" and p collate "C" < $2::text collate "C"
			and hashtext('issue-rank:' || p) <> hashtext('issue-rank:' || $1)
		order by p collate "C" limit 1`, p, tt).Scan(&rr); err != nil {
		t.Fatalf("find a project name between %s and %s: %v", p, tt, err)
	}
	if !(p < rr && rr < tt) || r.RankKey(rr) == r.RankKey(p) {
		t.Fatalf("R %s is not between %s and %s by name with a key of its own", rr, p, tt)
	}
	a, r1 := r.Issue("AA", "M", 1), r.Issue(rr, "M", 2)
	c, r2 := r.Issue("BB", "N", 3), r.Issue(rr, "N", 4)
	movedP, movedT := r.Issue(p, "y", 5), r.Issue(tt, "z", 6)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	holder := r.HoldOwners(a, c)
	first := r.Send(ctx, "keys P R", http.MethodPatch, "/api/v1/issues/"+movedP, apitest.CrossRankPlace(a, r1))
	second := r.Send(ctx, "keys R T", http.MethodPatch, "/api/v1/issues/"+movedT, apitest.CrossRankPlace(c, r2))
	r.AwaitBehind(holder, "keys P R", first)
	r.AwaitBehind(holder, "keys R T", second)
	if err := holder.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireCrossRank(t, "keys P R", first, http.StatusOK)
	requireCrossRank(t, "keys R T", second, http.StatusOK)
	r.Between(movedP, a, r1, true)
	r.Between(movedT, c, r2, true)
}

func testCrossRankContention(t *testing.T) {
	t.Run("four-collisions", func(t *testing.T) {
		r := testserver.NewCrossRankRig(t, nil)
		a, b, moved := r.Issue("AA", "M", 1), r.Issue("BB", "M", 2), r.Issue("PP", "z", 3)
		r.Issue("TAIL", "zz", 4)
		before := r.Snapshot()
		holder := r.HoldRankKey("BB")
		ctx, cancel := crossRankContext(t)
		defer cancel()
		answer := r.Send(ctx, "four collisions", http.MethodPatch, "/api/v1/issues/"+moved, apitest.CrossRankPlace(a, b))
		for collision := 1; collision <= 4; collision++ {
			r.RankKeyWaiter("BB", "four collisions", answer)
			owners, err := r.Db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { _ = owners.Rollback(context.Background()) })
			if err := store.LockOwners(ctx, owners, store.IssueOwner(a), store.IssueOwner(b), store.IssueOwner(moved)); err != nil {
				t.Fatalf("collision %d: the owners stay held during the rank wait: %v", collision, err)
			}
			_ = owners.Rollback(context.Background())
			if collision == 4 {
				break
			}
			next, err := r.Db.Pool.Begin(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { _ = next.Rollback(context.Background()) })
			queued := make(chan error, 1)
			go func() {
				_, err := next.Exec(context.Background(), `select pg_advisory_xact_lock(hashtext('issue-rank:' || $1))`, "BB")
				queued <- err
			}()
			nextPID := next.Conn().PgConn().PID()
			testwait.Eventually(t, "the next blocker to queue behind the held key", func() bool {
				queued, err := storetest.QueuedBehind(context.Background(), holder, nextPID)
				if err != nil {
					t.Fatal(err)
				}
				return queued
			})
			if err := holder.Commit(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the next blocker to take the key", queued); err != nil {
				t.Fatal(err)
			}
			holder = next
		}
		if err := holder.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		requireCrossRank(t, "four collisions", answer, http.StatusOK)
		r.Between(moved, a, b, true)
		r.KeepsOthers(before, moved)
		r.Events(before, moved)
	})
	t.Run("cancel-separate-wait", func(t *testing.T) {
		r := testserver.NewCrossRankRig(t, nil)
		a, b, moved := r.Issue("AA", "M", 1), r.Issue("BB", "M", 2), r.Issue("PP", "z", 3)
		untouched := r.Written()
		r.HoldRankKey("BB")
		ctx, cancel := context.WithCancel(testwait.Context(t))
		answer := r.Send(ctx, "cancelled wait", http.MethodPatch, "/api/v1/issues/"+moved, apitest.CrossRankPlace(a, b))
		waiter := r.RankKeyWaiter("BB", "cancelled wait", answer)
		cancel()
		testwait.Receive(t, "the cancelled move to return", answer)
		testwait.Eventually(t, "the cancelled wait's backend to hold and wait for no lock", func() bool {
			var locks int
			err := r.Db.Pool.QueryRow(context.Background(), `select count(*) from pg_locks where pid = $1 and locktype = 'advisory'`, waiter).Scan(&locks)
			return err == nil && locks == 0
		})
		if now := r.Written(); now != untouched {
			t.Fatal("the cancelled move changed issues or events")
		}
	})
}

func testCrossRankEqualVersusOrdinary(t *testing.T) {
	trace := apitest.NewCrossRankTrace(func(s apitest.CrossRankStatement) bool {
		return s.Request == "same-project move" && strings.Contains(s.SQL, "pg_advisory_xact_lock(hashtext('issue-rank:'")
	})
	defer trace.Release()
	r := testserver.NewCrossRankRig(t, trace)
	a, q1 := r.Issue("AA", "M", 1), r.Issue("QQ", "M", 2)
	q2, q3 := r.Issue("QQ", "R", 3), r.Issue("QQ", "W", 4)
	moved := r.Issue("PP", "z", 5)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	ordinary := r.Send(ctx, "same-project move", http.MethodPatch, "/api/v1/issues/"+q3, apitest.CrossRankPlace(q1, q2))
	testwait.Receive(t, "the same-project move to take Q's rank lock", trace.Arrived)
	equal := r.Send(ctx, "equal move", http.MethodPatch, "/api/v1/issues/"+moved, apitest.CrossRankPlace(a, q1))
	r.RankKeyWaiter("QQ", "equal move", equal)
	trace.Release()
	requireCrossRank(t, "same-project move", ordinary, http.StatusOK)
	requireCrossRank(t, "equal move", equal, http.StatusOK)
	r.Between(moved, a, q1, true)
	r.Between(q3, q1, q2, false)
}

func testCrossRankLoneNeighbourVersusEqualRun(t *testing.T) {
	trace := apitest.NewCrossRankTrace(func(s apitest.CrossRankStatement) bool {
		return s.Request == "equal move" && strings.Contains(s.SQL, "as w(key, rank)")
	})
	defer trace.Release()
	r := testserver.NewCrossRankRig(t, trace)
	a, b := r.Issue("AA", "M", 1), r.Issue("BB", "M", 2)
	c, d := r.Issue("CC", "M", 3), r.Issue("DD", "N", 5)
	equalMoved, loneMoved := r.Issue("PP", "z", 6), r.Issue("RR", "y", 7)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	equal := r.Send(ctx, "equal move", http.MethodPatch, "/api/v1/issues/"+equalMoved, apitest.CrossRankPlace(a, b))
	testwait.Receive(t, "the equal move to write its run", trace.Arrived)
	holder := trace.TxBackend("equal move")
	lone := r.Send(ctx, "lone move", http.MethodPatch, "/api/v1/issues/"+loneMoved, apitest.CrossRankPlace("", d))
	testwait.Until(t, "the move before "+d+" to wait for the equal move", func() (uint32, bool) {
		select {
		case early := <-lone:
			t.Fatalf("the move before %s answered %d %s while the equal move held %s, the issue on its neighbour's other side", d, early.Code, early.Body, c)
		default:
		}
		pid := trace.TxBackend("lone move")
		var blocked bool
		if err := r.Db.Pool.QueryRow(context.Background(), `select $1::int = any(pg_blocking_pids($2::int))`, holder, pid).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return pid, pid != 0 && blocked
	})
	trace.Release()
	requireCrossRank(t, "equal move", equal, http.StatusOK)
	requireCrossRank(t, "lone move", lone, http.StatusOK)
	r.Between(equalMoved, a, b, true)
	r.Between(loneMoved, c, d, true)
}

func testCrossRankEqualVersusDependencyWrite(t *testing.T, field string) {
	trace := apitest.NewCrossRankTrace(func(s apitest.CrossRankStatement) bool {
		return s.Request == "create under a parent" && len(s.Args) != 0 && s.Args[0] == advisorystore.DependencyTreeLockNamespace
	})
	defer trace.Release()
	r := testserver.NewCrossRankRig(t, trace)
	a, b := r.Issue("AA", "M", 1), r.Issue("BB", "M", 2)
	moved := r.Issue("PP", "z", 4)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	create := r.Send(ctx, "create under a parent", http.MethodPost, "/api/v1/issues", map[string]any{"project": "PP", "title": "Child of the moved issue", "parent": moved, "force": true})
	parked := testwait.Receive(t, "the create to take the tree of its parent", trace.Arrived)
	body := apitest.CrossRankPlace(a, b)
	if field == "parent" {
		body["parent"] = a
	} else {
		body["priority"] = 2
	}
	move := r.Send(ctx, "combined move", http.MethodPatch, "/api/v1/issues/"+moved, body)
	testwait.Eventually(t, "the combined move to wait for a lock of the create", func() bool {
		select {
		case early := <-move:
			t.Fatalf("the combined move answered %d %s before it waited for a lock of the create", early.Code, early.Body)
		default:
		}
		pid := r.Trace.TxBackend("combined move")
		if pid == 0 {
			return false
		}
		waiting, err := storetest.QueuedBehindBackend(context.Background(), r.Db, parked.PID, pid)
		if err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	trace.Release()
	child := apitest.CreatedIssue(t, "create under a parent", requireCrossRank(t, "create under a parent", create, http.StatusCreated))
	response := requireCrossRank(t, "combined move", move, http.StatusOK)
	r.Between(moved, a, b, true)
	if child.Parent == nil || *child.Parent != moved {
		t.Fatalf("the create's parent: %v, want %s", child.Parent, moved)
	}
	issue := apitest.DecodeBody[model.Issue](t, response)
	if field == "parent" && (issue.Parent == nil || *issue.Parent != a) {
		t.Fatalf("the combined move's parent: %v, want %s", issue.Parent, a)
	}
	if field == "priority" && (issue.Priority == nil || *issue.Priority != 2) {
		t.Fatalf("the combined move's priority: %v, want 2", issue.Priority)
	}
}

func testCrossRankNamesIssueCreatedMeanwhile(t *testing.T) {
	for _, naming := range []struct {
		field, code string
		value       func(unborn string) any
	}{
		{"parent", "PARENT_INPUT", func(unborn string) any { return unborn }},
		{"blocked_by", "BLOCKED_BY_INPUT", func(unborn string) any { return []string{unborn} }},
		{"needs_add", "BLOCKED_BY_INPUT", func(unborn string) any { return []string{unborn} }},
	} {
		t.Run(naming.field, func(t *testing.T) {
			r := testserver.NewCrossRankRig(t, nil)
			a, b, moved := r.Issue("AA", "M", 1), r.Issue("BB", "M", 2), r.Issue("PP", "z", 3)
			unborn := apitest.NextIssueKey(t, r.Db, "PP")
			holder := r.HoldRankKey("BB")
			ctx, cancel := crossRankContext(t)
			defer cancel()
			body := apitest.CrossRankPlace(a, b)
			body[naming.field] = naming.value(unborn)
			move := r.Send(ctx, "equal move", http.MethodPatch, "/api/v1/issues/"+moved, body)
			r.RankKeyWaiter("BB", "equal move", move)
			if created := r.Issue("PP", "zz", 4); created != unborn {
				t.Fatalf("PP's next issue is %s, want %s", created, unborn)
			}
			if err := holder.Commit(context.Background()); err != nil {
				t.Fatal(err)
			}
			apitest.RequireRefusedNaming(t, "the equal move", testwait.Receive(t, "equal move to finish", move), http.StatusBadRequest, naming.code, unborn)
		})
	}
}

// testCrossRankCreateBesideMoveAndReadMark: a board move holds its
// project's rank key while it waits for the moved issue's owner lock, which a read mark holds; the read
// mark then waits for the project's owner lock. A create that waited for the rank key while it held the
// project's owner lock would close that ring of three, and PostgreSQL would end one of them with 40P01.
func testCrossRankCreateBesideMoveAndReadMark(t *testing.T) {
	r := testserver.NewCrossRankRig(t, nil)
	a, b, moved := r.Issue("TT", "A", 1), r.Issue("TT", "M", 2), r.Issue("TT", "z", 3)
	mark := r.HoldOwners(moved)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	move := r.Send(ctx, "move", http.MethodPatch, "/api/v1/issues/"+moved, apitest.CrossRankPlace(a, b))
	r.AwaitBehind(mark, "move", move)
	create := r.Send(ctx, "create", http.MethodPost, "/api/v1/issues", map[string]any{"project": "TT", "title": "New in T", "force": true})
	r.RankKeyWaiter("TT", "create", create)
	if err := store.LockOwners(testwait.Context(t), mark, store.ProjectOwner("TT")); err != nil {
		t.Fatalf("the read mark took %s's owner lock and could not take its project's next: %v", moved, err)
	}
	if err := mark.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireCrossRank(t, "move", move, http.StatusOK)
	apitest.CreatedIssue(t, "create", requireCrossRank(t, "create", create, http.StatusCreated))
	r.Between(moved, a, b, false)
}
