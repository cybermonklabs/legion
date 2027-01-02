//go:build testhooks

package projects_test

import (
	"context"
	"errors"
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
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func testCrossRankProcessOfThisOrder(t *testing.T) {
	r := testserver.NewCrossRankRig(t, nil)
	a, b, moved := r.Issue("AA", "M", 1), r.Issue("BB", "M", 2), r.Issue("PP", "z", 3)
	var peer string
	if err := r.Db.Pool.QueryRow(context.Background(), `insert into server_processes
		(instance, commit, dashboard_build, signing_keys, owner_lock_protocol, heartbeat_at)
		values (gen_random_uuid(), 'this-build', '', '{}', $1, now() + interval '1 hour') returning instance::text`, store.OwnerLockProtocol).Scan(&peer); err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, r.Db, "the peer's rank lock order", `insert into server_process_rank_lock_order (instance, rank_lock_order) values ($1::uuid, $2)`,
		peer, processes.RankLockOrder)
	before := r.Snapshot()
	r.Move(moved, a, b)
	r.Between(moved, a, b, true)
	r.KeepsOthers(before, moved)
}

func testCrossRankRenumberVersusRankWrite(t *testing.T, write string) {
	reads := 0
	trace := apitest.NewCrossRankTrace(func(s apitest.CrossRankStatement) bool {
		if s.Request == "renumber" && strings.Contains(s.SQL, "where key <> $1 and rank > $2::text") {
			reads++
			return reads == 2
		}
		return false
	})
	defer trace.Release()
	r := testserver.NewCrossRankRig(t, trace)
	a, b := r.Issue("AA", "M", 1), r.Issue("BB", "M", 2)
	r.Issue("AA", "N", 3)
	moved := r.Issue("PP", "z", 4)
	parent, last := r.Issue("ZZ", "L", 5), r.Issue("ZZ", "z", 6)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	move := r.Send(ctx, "renumber", http.MethodPatch, "/api/v1/issues/"+moved, apitest.CrossRankPlace(a, b))
	testwait.Receive(t, "the renumbering move's last read of the board", trace.Arrived)
	method, target, body, status := http.MethodPatch, "/api/v1/issues/"+last, map[string]any{"rank": map[string]string{}}, http.StatusOK
	if write == "create" {
		method, target, body, status = http.MethodPost, "/api/v1/issues",
			map[string]any{"project": "ZZ", "title": "Child of " + parent, "parent": parent, "force": true}, http.StatusCreated
	}
	answer := r.Send(ctx, write, method, target, body)
	r.AwaitBlockedBy(write, "renumber", answer)
	before := r.Snapshot()
	trace.Release()
	requireCrossRank(t, "renumber", move, http.StatusOK)
	written := apitest.DecodeBody[model.Issue](t, requireCrossRank(t, write, answer, status))
	r.Between(moved, a, b, false)
	now := apitest.CrossRankKeys(r.Snapshot().Cards)
	if stationary, want := apitest.CrossRankKeys(r.Snapshot().Cards, moved, written.Key), apitest.CrossRankKeys(before.Cards, moved, written.Key); !slices.Equal(stationary, want) {
		t.Fatalf("the issues neither write moved stand %v, want %v as before them", stationary, want)
	}
	if slices.Index(now, parent) > slices.Index(now, written.Key) {
		t.Fatalf("%s stands before %s, the last issue of its project before it: %v", written.Key, parent, now)
	}
}

func testCrossRankCreateBeforeALaterIssueOfItsRank(t *testing.T) {
	trace := apitest.NewCrossRankTrace(func(s apitest.CrossRankStatement) bool {
		return s.Request == "child" && strings.Contains(s.SQL, "with ordinality as named(key, position)")
	})
	defer trace.Release()
	r := testserver.NewCrossRankRig(t, trace)
	const one = "0000000000000000001"
	anchor := r.Issue("TEST", one, 1)
	r.Issue("TEST", one+"00", 2)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	child := map[string]any{"project": "TEST", "title": "Child of TEST-3", "parent": "TEST-3", "force": true}
	first := r.Send(ctx, "child", http.MethodPost, "/api/v1/issues", child)
	testwait.Receive(t, "the child's create, before it reads its parent", trace.Arrived)
	made := apitest.DispatchRequest(t, r.H, http.MethodPost, "/api/v1/issues", map[string]any{"project": "TEST", "title": "Made after the child's create began", "force": true}, "alice")
	if made.Code != http.StatusCreated {
		t.Fatalf("create the parent: %d %s", made.Code, made.Body)
	}
	if parent := apitest.DecodeBody[model.Issue](t, made); parent.Key != "TEST-3" {
		t.Fatalf("the parent is %s, want TEST-3", parent.Key)
	}
	if moved := apitest.DispatchRequest(t, r.H, http.MethodPatch, "/api/v1/issues/TEST-3", map[string]any{"rank": map[string]string{"after": anchor}}, "alice"); moved.Code != http.StatusOK {
		t.Fatalf("move TEST-3 after %s: %d %s", anchor, moved.Code, moved.Body)
	}
	trace.Release()
	created := requireCrossRank(t, "child", first, http.StatusCreated)
	if tries := crossRankTries(trace); tries != 2 {
		t.Fatalf("the child's create ran its rank's check %d times, want 2: the first try met TEST-3 and the server ran it again", tries)
	}
	key := apitest.DecodeBody[model.Issue](t, created).Key
	if order := apitest.CrossRankKeys(r.Snapshot().Cards); slices.Index(order, key) < slices.Index(order, "TEST-3") {
		t.Fatalf("the child %s stands before its parent TEST-3: %v", key, order)
	}
}

func testCrossRankCreateAfterEveryTry(t *testing.T) {
	for _, project := range []string{"TEST", "ZZ"} {
		t.Run(project, func(t *testing.T) { testCrossRankCreateAfterEveryTryIn(t, project) })
	}
}

func testCrossRankCreateAfterEveryTryIn(t *testing.T, project string) {
	trace := apitest.NewCrossRankTrace(nil)
	r := testserver.NewCrossRankRig(t, trace)
	const one = "0000000000000000001"
	parent := r.Issue("TEST", one, 1)
	r.Issue("TEST", one+"0", 2)
	later := r.Issue(project, "9", 3)
	var failed error
	trace.Each = func(s apitest.CrossRankStatement) {
		if s.Request != "child" || !strings.Contains(s.SQL, "created_at >= now()") || failed != nil {
			return
		}
		_, failed = r.Db.Pool.Exec(context.Background(), `update issues set rank = $2, created_at = clock_timestamp() where key = $1`, later, one)
	}
	before := r.Snapshot()
	ctx, cancel := crossRankContext(t)
	defer cancel()
	child := map[string]any{"project": "TEST", "title": "Child of " + parent, "parent": parent, "force": true}
	if project != "TEST" {
		created := requireCrossRank(t, "child", r.Send(ctx, "child", http.MethodPost, "/api/v1/issues", child), http.StatusCreated)
		if tries := crossRankTries(trace); tries != 1 || failed != nil {
			t.Fatalf("the child's create ran its rank's check %d times (%v), want once: %s of another project does not hold it back", tries, failed, later)
		}
		key := apitest.DecodeBody[model.Issue](t, created).Key
		if order := apitest.CrossRankKeys(r.Snapshot().Cards); slices.Index(order, key) < slices.Index(order, parent) || slices.Index(order, key) > slices.Index(order, later) {
			t.Fatalf("the child %s stands outside its parent %s and %s, made after it: %v", key, parent, later, order)
		}
		return
	}
	refused := requireCrossRank(t, "child", r.Send(ctx, "child", http.MethodPost, "/api/v1/issues", child), http.StatusConflict)
	if failed != nil {
		t.Fatalf("make %s anew at the rank of %s: %v", later, parent, failed)
	}
	if code, _ := testserver.RefusalOf(t, refused); code != "RANK_CONTENDED" {
		t.Fatalf("the child's create: %d %s, want 409 RANK_CONTENDED", refused.Code, refused.Body)
	}
	if tries := crossRankTries(trace); tries != issuekit.CreateRankAttempts {
		t.Fatalf("the child's create ran its rank's check %d times, want %d", tries, issuekit.CreateRankAttempts)
	}
	if got, want := apitest.CrossRankKeys(r.Snapshot().Cards, later), apitest.CrossRankKeys(before.Cards, later); !slices.Equal(got, want) {
		t.Fatalf("the refused create changed the board: got %v, want %v", got, want)
	}
}

func testCrossRankCreatedAtIsTheCreatesStart(t *testing.T) {
	trace := apitest.NewCrossRankTrace(nil)
	r := testserver.NewCrossRankRig(t, trace)
	const one = "0000000000000000001"
	parent := r.Issue("TEST", one, 1)
	r.Issue("TEST", one+"0", 2)
	var began time.Time
	var failed error
	trace.Each = func(s apitest.CrossRankStatement) {
		if s.Request != "child" || !strings.Contains(s.SQL, "created_at >= now()") || !began.IsZero() || failed != nil {
			return
		}
		failed = r.Db.Pool.QueryRow(context.Background(), `select xact_start from pg_stat_activity where pid = $1`, int64(s.PID)).Scan(&began)
	}
	ctx, cancel := crossRankContext(t)
	defer cancel()
	child := map[string]any{"project": "TEST", "title": "Child of " + parent, "parent": parent, "force": true}
	created := requireCrossRank(t, "child", r.Send(ctx, "child", http.MethodPost, "/api/v1/issues", child), http.StatusCreated)
	if failed != nil || began.IsZero() {
		t.Fatalf("read the start of the child's create transaction at its made-later check: %v (the check ran: %t)", failed, !began.IsZero())
	}
	key := apitest.DecodeBody[model.Issue](t, created).Key
	var createdAt time.Time
	if err := r.Db.Pool.QueryRow(context.Background(), `select created_at from issues where key = $1`, key).Scan(&createdAt); err != nil {
		t.Fatal(err)
	}
	if !createdAt.Equal(began) {
		t.Fatalf("%s has created_at %s, want %s, the start of the transaction that created it: the made-later check of boardrank.NewIssueRank reads created_at >= now(), so the insert must leave created_at to its default, now()",
			key, createdAt.Format(time.RFC3339Nano), began.Format(time.RFC3339Nano))
	}
}

func testCrossRankChildrenAtOnce(t *testing.T) {
	r := testserver.NewCrossRankRig(t, nil)
	const one = "0000000000000000001"
	parent := r.Issue("TEST", one, 1)
	next := r.Issue("TEST", one+"0", 2)
	r.Issue("ZZ", one, 3)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	answers := make([]<-chan *httptest.ResponseRecorder, 24)
	for i := range answers {
		answers[i] = r.Send(ctx, fmt.Sprintf("child %d", i), http.MethodPost, "/api/v1/issues",
			map[string]any{"project": "TEST", "title": fmt.Sprintf("Child %d of %s", i, parent), "parent": parent, "force": true})
	}
	children := make([]string, len(answers))
	for i, answer := range answers {
		children[i] = apitest.DecodeBody[model.Issue](t, requireCrossRank(t, fmt.Sprintf("child %d", i), answer, http.StatusCreated)).Key
	}
	order := apitest.CrossRankKeys(r.Snapshot().Cards)
	for _, child := range children {
		if at := slices.Index(order, child); at < slices.Index(order, parent) || at > slices.Index(order, next) {
			t.Fatalf("child %s stands outside %s and %s: %v", child, parent, next, order)
		}
	}
	if got := order[slices.Index(order, parent) : slices.Index(order, next)+1]; len(got) != len(children)+3 {
		t.Fatalf("between %s and %s stand %v, want the %d children and the ZZ issue of the parent's rank", parent, next, got, len(children))
	}
}

func testCrossRankRenumberWaits(t *testing.T) {
	for _, release := range []bool{true, false} {
		t.Run(fmt.Sprintf("released %t", release), func(t *testing.T) { testCrossRankRenumberWaitsFor(t, release) })
	}
}

func testCrossRankRenumberWaitsFor(t *testing.T, release bool) {
	trace := apitest.NewCrossRankTrace(nil)
	r := testserver.NewCrossRankRig(t, trace)
	a, b, moved := r.Issue("AA", "M", 1), r.Issue("BB", "M", 2), r.Issue("PP", "z", 3)
	r.Issue("QQ", "a", 4)
	holder := r.Begin()
	if err := boardrank.LockRankWrite(context.Background(), holder); err != nil {
		t.Fatal(err)
	}
	before := r.Snapshot()
	ctx, cancel := crossRankContext(t)
	defer cancel()
	move := r.Send(ctx, "move", http.MethodPatch, "/api/v1/issues/"+moved, apitest.CrossRankPlace(a, b))
	testwait.Until(t, "the move to try the renumber key", func() (struct{}, bool) {
		for _, s := range trace.Of("move") {
			if strings.Contains(s.SQL, "issue-rank-renumber") && strings.Contains(s.SQL, "pg_try_advisory_xact_lock") {
				return struct{}{}, true
			}
		}
		return struct{}{}, false
	})
	created := requireCrossRank(t, "a create of another project while the move waits", r.Send(ctx, "create",
		http.MethodPost, "/api/v1/issues", map[string]any{"project": "QQ", "title": "Made while a move waits", "force": true}), http.StatusCreated)
	made := apitest.DecodeBody[model.Issue](t, created).Key
	if !release {
		refused := requireCrossRank(t, "move", move, http.StatusConflict)
		if code, _ := testserver.RefusalOf(t, refused); code != "RANK_CONTENDED" {
			t.Fatalf("a move kept from the renumber key: %d %s, want 409 RANK_CONTENDED", refused.Code, refused.Body)
		}
		if got, want := apitest.CrossRankKeys(r.Snapshot().Cards, made), apitest.CrossRankKeys(before.Cards); !slices.Equal(got, want) {
			t.Fatalf("the refused move changed the board: got %v, want %v", got, want)
		}
		return
	}
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireCrossRank(t, "move", move, http.StatusOK)
	r.Between(moved, a, b, true)
}

func testCrossRankNoRoom(t *testing.T) {
	r := testserver.NewCrossRankRig(t, nil)
	a, b, moved := r.Issue("AA", "x1", 1), r.Issue("BB", "x10", 2), r.Issue("PP", "z", 3)
	above := r.Issue("CC", "x100", 4)
	r.Issue("DD", "y", 5)
	before := r.Snapshot()
	r.Move(moved, a, b)
	r.Between(moved, a, b, true)
	r.KeepsOthers(before, moved)
	r.Events(before, moved)
	for _, card := range r.Snapshot().Cards {
		if (card.Key == b && card.Rank == "x10") || (card.Key == above && card.Rank == "x100") {
			t.Fatalf("%s kept its rank %s; the move needed the room of both ranks above %s", card.Key, card.Rank, a)
		}
	}
	if moves, issues := testserver.CrossRankRenumbered(r); moves != 1 || issues != 2 {
		t.Fatalf("%s holds %d moves of %d issues, want 1 move that gave 2 issues new ranks", issuekit.BoardRenumberIssues, moves, issues)
	}
}

func testCrossRankRenumberWindow(t *testing.T) {
	for _, row := range []struct {
		name     string
		hold     func(r *apitest.CrossRankRig, moved string) pgx.Tx
		renumber bool
		release  bool
	}{
		{name: "the owner lock of its issue", hold: crossRankHoldIssueOwner},
		{name: "the owner lock of its project, waited for before the renumber key", hold: crossRankHoldProjectOwner},
		{name: "the row of its issue", hold: crossRankHoldIssueRow},
		{name: "the board rank key of its project, waited for alone", hold: crossRankHoldRankKey},
		{name: "the priority members' lock that its commit's deferred triggers take", hold: crossRankHoldPriorityMembers, renumber: true},
		{name: "the owner lock of its project, given up inside the window", hold: crossRankHoldProjectOwner, release: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			testCrossRankRenumberWindowFor(t, row.hold, row.renumber, row.release)
		})
	}
}

func testCrossRankRenumberWindowFor(t *testing.T, hold func(*apitest.CrossRankRig, string) pgx.Tx, renumber, release bool) {
	r := testserver.NewCrossRankRig(t, nil)
	a, b, moved := r.Issue("AA", "M", 1), r.Issue("BB", "M", 2), r.Issue("PP", "z", 3)
	before := r.Snapshot()
	holder := hold(r, moved)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	sent := time.Now()
	move := r.Send(ctx, "move", http.MethodPatch, "/api/v1/issues/"+moved, apitest.CrossRankPlace(a, b))
	pid := r.AwaitBehind(holder, "move", move)
	if renumber && !r.HoldsKeyAlone(pid, r.RenumberKey()) {
		t.Fatal("the move waits behind the held lock without the renumber key; it must hold that key alone while it waits")
	}
	if release {
		if err := holder.Rollback(context.Background()); err != nil {
			t.Fatal(err)
		}
		requireCrossRank(t, "move", move, http.StatusOK)
		r.Between(moved, a, b, true)
		if moves, issues := testserver.CrossRankRenumbered(r); moves != 1 || issues != 1 {
			t.Fatalf("%s holds %d moves of %d issues, want 1 move, once however long it waited, that gave %s a new rank", issuekit.BoardRenumberIssues, moves, issues, b)
		}
		return
	}
	refused := requireCrossRank(t, "move", move, http.StatusConflict)
	if elapsed := time.Since(sent); elapsed > issuekit.RenumberRetryWindow+crossRankWindowSlack {
		t.Fatalf("the move answered %s after it was sent, past its window of %s", elapsed, issuekit.RenumberRetryWindow)
	}
	if code, _ := testserver.RefusalOf(t, refused); code != "RANK_CONTENDED" {
		t.Fatalf("a move kept waiting past its window: %d %s, want 409 RANK_CONTENDED", refused.Code, refused.Body)
	}
	if after := r.Snapshot(); !slices.Equal(after.Cards, before.Cards) || after.Cursor != before.Cursor {
		t.Fatalf("the refused move changed the board or wrote an event: got %v (event %d), want %v (event %d)", after.Cards, after.Cursor, before.Cards, before.Cursor)
	}
	if moves, _ := testserver.CrossRankRenumbered(r); moves != 0 {
		t.Fatalf("%s holds %d moves after the only move was refused, want none", issuekit.BoardRenumberIssues, moves)
	}
	testwait.Until(t, "the refused move to give up its locks while the holder keeps its own", func() (struct{}, bool) {
		tx, err := r.Db.Pool.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		err = boardrank.TryRenumber(context.Background(), tx)
		if err != nil && !errors.Is(err, boardrank.ErrRenumberHeld) {
			t.Fatal(err)
		}
		return struct{}{}, err == nil
	})
}

const crossRankWindowSlack = 2 * time.Second

func crossRankHoldIssueOwner(r *apitest.CrossRankRig, moved string) pgx.Tx {
	return r.HoldOwners(moved)
}

func crossRankHoldProjectOwner(r *apitest.CrossRankRig, moved string) pgx.Tx {
	r.T.Helper()
	tx := r.Begin()
	if err := store.LockOwners(context.Background(), tx, store.ProjectOwner(strings.SplitN(moved, "-", 2)[0])); err != nil {
		r.T.Fatal(err)
	}
	return tx
}

func crossRankHoldRankKey(r *apitest.CrossRankRig, moved string) pgx.Tx {
	return r.HoldRankKey(strings.SplitN(moved, "-", 2)[0])
}

func crossRankHoldPriorityMembers(r *apitest.CrossRankRig, _ string) pgx.Tx {
	r.T.Helper()
	tx := r.Begin()
	if _, err := tx.Exec(context.Background(), `select pg_advisory_xact_lock(hashtext('dispatch-priority-members'), 0)`); err != nil {
		r.T.Fatal(err)
	}
	return tx
}

func crossRankHoldIssueRow(r *apitest.CrossRankRig, moved string) pgx.Tx {
	r.T.Helper()
	tx := r.Begin()
	if _, err := tx.Exec(context.Background(), `select from issues where key = $1 for update`, moved); err != nil {
		r.T.Fatal(err)
	}
	return tx
}

func testCrossRankPlainMovePastWindow(t *testing.T) {
	r := testserver.NewCrossRankRig(t, nil)
	a, b, moved := r.Issue("AA", "A", 1), r.Issue("BB", "M", 2), r.Issue("PP", "z", 3)
	holder := r.HoldOwners(moved)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	sent := time.Now()
	move := r.Send(ctx, "move", http.MethodPatch, "/api/v1/issues/"+moved, apitest.CrossRankPlace(a, b))
	r.AwaitBehind(holder, "move", move)
	past := time.NewTimer(time.Until(sent.Add(issuekit.RenumberRetryWindow + time.Second)))
	defer past.Stop()
	select {
	case early := <-move:
		t.Fatalf("a move that gives no other issue a new rank answered %d %s while the holder kept its issue's owner lock", early.Code, early.Body)
	case <-past.C:
	}
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireCrossRank(t, "move", move, http.StatusOK)
	r.Between(moved, a, b, true)
	if moves, _ := testserver.CrossRankRenumbered(r); moves != 0 {
		t.Fatalf("%s holds %d moves after a move that gave no other issue a new rank, want none", issuekit.BoardRenumberIssues, moves)
	}
}

func crossRankTries(trace *apitest.CrossRankTrace) int {
	tries := 0
	for _, s := range trace.Of("child") {
		if strings.Contains(s.SQL, "created_at >= now()") {
			tries++
		}
	}
	return tries
}
