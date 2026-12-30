//go:build testhooks

package delivery_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func storedOrderFollowsARestoredProjectOnce(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	q := r.issues(t, "QUEUE", "m", "n")
	h := r.issues(t, "HIDE", "a")
	r.patch(t, apitest.AccessOwner, h[0], map[string]any{"needs_add": []string{q[1]}})
	testserver.RequirePublishedOrder(t, r.Handler, r.Database, "the link of a public issue", "QUEUE", 1, q[1], q[0])
	for _, want := range []access.Restoration{access.PrivacyRestored, access.PrivacyStands} {
		apitest.AccessWrite(t, r.Database, "restore HIDE", func(tx pgx.Tx) error {
			restored, err := access.RestorePrivate(t.Context(), tx, r.Deps.Events,
				access.LostPrivacy{Project: "HIDE", Revision: 1, State: "committed"}, nil)
			if err == nil && restored.Did != want {
				return fmt.Errorf("the repair did %d, want %d", restored.Did, want)
			}
			return err
		})
		r.publishOrders(t)
		testserver.RequirePublishedOrder(t, r.Handler, r.Database, "the repair of HIDE", "QUEUE", 2, q[0], q[1])
	}
}

func storedOrderRisesWithASwitchBeforePublication(t *testing.T) {
	t.Parallel()
	for _, plainSQL := range []bool{false, true} {
		for _, blocker := range []int{0, 1} {
			t.Run(fmt.Sprintf("plain SQL %t, blocker %d", plainSQL, blocker), func(t *testing.T) {
				t.Parallel()
				r := newStoredOrderRig(t)
				q := r.issues(t, "QUEUE", "m", "n")
				h := r.issues(t, "HIDE", "a")
				r.issues(t, "UNLINKED", "z")
				apitest.SeedExec(t, r.Database, "the link, before any order is announced",
					`insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, h[0], q[blocker])
				before := r.order(t, "QUEUE", apitest.AccessFull)
				unlinked := r.order(t, "UNLINKED", apitest.AccessFull)
				if plainSQL {
					apitest.SeedExec(t, r.Database, "make HIDE private with SQL", `update projects set visibility = 'private' where key = 'HIDE'`)
				} else {
					r.MakePrivate(t, "HIDE")
				}
				after := r.order(t, "QUEUE", apitest.AccessFull)
				if after.Revision != before.Revision+1 || !slices.Equal(after.Keys, q) {
					t.Fatalf("the committed switch left QUEUE at %+v, was %+v; want the keys %v at the next revision", after, before, q)
				}
				if published := apitest.RankOrderPublications(t, r.Database, "QUEUE"); len(published) != 0 {
					t.Fatalf("the paused publisher left %d order events, want none", len(published))
				}
				if got := r.order(t, "UNLINKED", apitest.AccessFull); got.Revision != unlinked.Revision {
					t.Errorf("the switch raised an unconnected project's revision from %d to %d", unlinked.Revision, got.Revision)
				}
				r.publishOrders(t)
				testserver.RequirePublishedOrder(t, r.Handler, r.Database, "the switch", "QUEUE", 1, q...)
				r.publishOrders(t)
				r.requireStoredOrder(t, "a second publisher pass", "QUEUE", 1, q...)
			})
		}
	}
}

func (r storedOrderRig) hiddenBesideQueue(t *testing.T) (queue []string, hidden string) {
	t.Helper()
	queue = r.issues(t, "QUEUE", "m", "n")
	hidden = r.issues(t, "HIDE", "a")[0]
	r.turnPrivate(t, "HIDE")
	apitest.SeedExec(t, r.Database, "a revision row for each project", `select delivery_rank_advance_project(key) from unnest(array['HIDE', 'QUEUE']) key`)
	return queue, hidden
}

const withoutTheIsolationGuard = `create or replace function delivery_rank_read_committed(p_function text) returns void language sql stable as $$ select $$`

func storedOrderRefusesASwitchUnderAFixedSnapshot(t *testing.T) {
	t.Parallel()
	for _, guarded := range []bool{true, false} {
		t.Run(fmt.Sprintf("guarded %t", guarded), func(t *testing.T) {
			t.Parallel()
			r := newStoredOrderRig(t)
			q, hidden := r.hiddenBesideQueue(t)
			if !guarded {
				apitest.SeedExec(t, r.Database, "take the isolation guard away", withoutTheIsolationGuard)
			}
			fixed, err := r.Database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = fixed.Rollback(context.WithoutCancel(t.Context())) }()
			var links int
			if err := fixed.QueryRow(t.Context(), `select count(*) from issue_links`).Scan(&links); err != nil || links != 0 {
				t.Fatalf("the snapshot holds %d links (%v), want none", links, err)
			}
			r.patch(t, apitest.AccessOwner, hidden, map[string]any{"needs_add": []string{q[1]}})
			before, head := r.order(t, "QUEUE", apitest.AccessFull), apitest.EventHead(t, r.Database)

			_, err = fixed.Exec(t.Context(), `update projects set visibility = 'public' where key = 'HIDE'`)
			if !guarded {
				if err == nil {
					err = fixed.Commit(t.Context())
				}
				after := r.order(t, "QUEUE", apitest.AccessFull)
				if err != nil || after.Revision != before.Revision || !slices.Equal(after.Keys, []string{q[1], q[0]}) {
					t.Errorf("control: the unguarded switch (%v) left QUEUE at %+v, was %+v; want the moved order [%s %s] at the old revision", err, after, before, q[1], q[0])
				}
				return
			}
			if !store.ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) {
				t.Errorf("the switch of HIDE: %v, want SQLSTATE %s", err, pgerrcode.ObjectNotInPrerequisiteState)
			}
			if err := fixed.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			r.publishOrders(t)
			var visibility string
			if err := r.Database.Pool.QueryRow(t.Context(), `select visibility from projects where key = 'HIDE'`).Scan(&visibility); err != nil {
				t.Fatal(err)
			}
			after := r.order(t, "QUEUE", apitest.AccessFull)
			if visibility != model.ProjectPrivate || after.Revision != before.Revision || !slices.Equal(after.Keys, q) || apitest.EventHead(t, r.Database) != head {
				t.Errorf("the refused switch left HIDE %s, QUEUE at %+v and event head %d; want private, the keys %v at revision %d and head %d",
					visibility, after, apitest.EventHead(t, r.Database), q, before.Revision, head)
			}
		})
	}
}

func storedOrderRefusesADeliveryUnderAFixedSnapshot(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	apitest.EnablePlannedBlockerDelivery(t, r.Database)
	q := r.issues(t, "QUEUE", "m")
	blocker := r.issues(t, "SIDE", "b")[0]
	r.patch(t, apitest.AccessOwner, q[0], map[string]any{"needs_add": []string{blocker}})
	r.publishOrders(t)
	plan := func(isolation pgx.TxIsoLevel, task string) error {
		return pgx.BeginTxFunc(t.Context(), r.Database.Pool, pgx.TxOptions{IsoLevel: isolation}, func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), `insert into workflow_task_slots (issue_key, task_key, task_id, merges) values ($1, 'default/' || $2::text, $2::text, true)`, blocker, task)
			return err
		})
	}
	planned := func() (count int) {
		if err := r.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_task_slots where issue_key = $1`, blocker).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	before, head := r.order(t, "QUEUE", apitest.AccessFull), apitest.EventHead(t, r.Database)
	if err := plan(pgx.RepeatableRead, "one"); !store.ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) {
		t.Errorf("the planned merge at %s: %v, want SQLSTATE %s", pgx.RepeatableRead, err, pgerrcode.ObjectNotInPrerequisiteState)
	}
	r.publishOrders(t)
	if after := r.order(t, "QUEUE", apitest.AccessFull); planned() != 0 || after.Revision != before.Revision || apitest.EventHead(t, r.Database) != head {
		t.Errorf("the refused delivery input left %d planned merges, QUEUE at %+v and event head %d; want none, revision %d and head %d",
			planned(), after, apitest.EventHead(t, r.Database), before.Revision, head)
	}
	if err := plan(pgx.ReadCommitted, "one"); err != nil {
		t.Fatal(err)
	}
	if after := r.order(t, "QUEUE", apitest.AccessFull); planned() != 1 || after.Revision != before.Revision+1 {
		t.Errorf("the same write at %s left %d planned merges and QUEUE at %+v, want one and revision %d", pgx.ReadCommitted, planned(), after, before.Revision+1)
	}
	apitest.SeedExec(t, r.Database, "take the isolation guard away", withoutTheIsolationGuard)
	if err := plan(pgx.RepeatableRead, "two"); err != nil || planned() != 2 {
		t.Errorf("control: without the guard the write at %s answers %v and leaves %d planned merges, want it committed", pgx.RepeatableRead, err, planned())
	}
}

func storedOrderFollowsAWriteThatASwitchWaitsFor(t *testing.T) {
	t.Parallel()
	type crossing struct {
		queue []string
		write func() error
	}
	link := func(t *testing.T, r storedOrderRig) crossing {
		q, hidden := r.hiddenBesideQueue(t)
		return crossing{q, func() error {
			response := r.Send(t, http.MethodPatch, "/api/v1/issues/"+hidden, map[string]any{"needs_add": []string{q[1]}}, apitest.AccessOwner)
			if response.Code != http.StatusOK {
				return fmt.Errorf("link %s to %s: %d %s", hidden, q[1], response.Code, response.Body.String())
			}
			return nil
		}}
	}
	delivery := func(t *testing.T, r storedOrderRig) crossing {
		apitest.EnablePlannedBlockerDelivery(t, r.Database)
		q, blocker := r.tieOnABlocker(t, "HIDE")
		r.recordMerge(t, blocker)
		r.turnPrivate(t, "HIDE")
		return crossing{q, func() error { return r.finalizeMerge(t.Context(), blocker) }}
	}
	for _, test := range []struct {
		name          string
		seed          func(*testing.T, storedOrderRig) crossing
		to            string
		order         [2]int
		raised, event int
	}{
		{"an issue write, the project shown", link, model.ProjectPublic, [2]int{1, 0}, 1, 1},
		{"an issue write, the project hidden", link, model.ProjectPrivate, [2]int{0, 1}, 2, 2},
		{"a delivery, the project shown", delivery, model.ProjectPublic, [2]int{1, 0}, 1, 1},
		{"a delivery, the project hidden", delivery, model.ProjectPrivate, [2]int{1, 0}, 2, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			r := newStoredOrderRig(t)
			crossed := test.seed(t, r)
			if test.to == model.ProjectPrivate {
				r.turnPublic(t, "HIDE")
			}
			before, published := r.order(t, "QUEUE", apitest.AccessFull), len(apitest.RankOrderPublications(t, r.Database, "QUEUE"))
			gate := r.gate(t)
			if tag, err := gate.Exec(t.Context(), `select 1 from delivery_rank_project_revisions where project_key = 'HIDE' for update`); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("hold HIDE's revision: %d rows, %v", tag.RowsAffected(), err)
			}
			written, switched := make(chan error, 1), make(chan error, 1)
			go func() { written <- crossed.write() }()
			apitest.WaitForDatabaseLocks(t, gate, 1)
			go func() {
				_, err := r.Database.Pool.Exec(context.WithoutCancel(t.Context()), `update projects set visibility = $1 where key = 'HIDE'`, test.to)
				switched <- err
			}()
			apitest.WaitForDatabaseLocks(t, gate, 2)
			if err := gate.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			for what, done := range map[string]chan error{"the write": written, "the switch of HIDE": switched} {
				if err := testwait.Receive(t, what, done); err != nil {
					t.Fatalf("%s: %v", what, err)
				}
			}
			want := []string{crossed.queue[test.order[0]], crossed.queue[test.order[1]]}
			if after := r.order(t, "QUEUE", apitest.AccessFull); after.Revision != before.Revision+int64(test.raised) || !slices.Equal(after.Keys, want) {
				t.Errorf("the crossing left QUEUE at %+v, was %+v; want the keys %v at revision %d", after, before, want, before.Revision+int64(test.raised))
			}
			r.publishOrders(t)
			r.requireStoredOrder(t, "the crossing", "QUEUE", published+test.event, want...)
		})
	}
}

func storedOrderRisesPastASwitchDuringAWrite(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	q := r.issues(t, "QUEUE", "m", "n")
	h := r.issues(t, "HIDE", "b")
	open := r.issues(t, "OPEN", "a")
	r.patch(t, apitest.AccessOwner, h[0], map[string]any{"needs_add": []string{q[1]}})
	r.patch(t, apitest.AccessOwner, open[0], map[string]any{"needs_add": []string{q[0]}})
	r.patch(t, apitest.AccessOwner, open[0], map[string]any{"status": "done"})
	r.turnPrivate(t, "HIDE")
	before := r.order(t, "QUEUE", apitest.AccessOwner)
	apitest.SeedExec(t, r.Database, "a stop at the write of the issue's status", `create function stop_at_status() returns trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock(1, 1); return new; end $$`)
	apitest.SeedExec(t, r.Database, "the stop's trigger", `create trigger stop_at_status before update on issues for each row
		when (old.key = 'OPEN-1' and new.status is distinct from old.status) execute function stop_at_status()`)
	gate := r.gate(t)
	if _, err := gate.Exec(t.Context(), `select pg_advisory_xact_lock(1, 1)`); err != nil {
		t.Fatal(err)
	}

	written := r.send(t, open[0], map[string]any{"status": "todo"})
	apitest.WaitForDatabaseLocks(t, gate, 1)
	apitest.RequireTaken(t, "make HIDE public", r.Send(t, http.MethodPut, "/api/v2/projects/HIDE/access",
		map[string]any{"visibility": model.ProjectPublic}, apitest.AccessOwner), http.StatusOK)
	between := r.order(t, "QUEUE", apitest.AccessOwner)
	if err := gate.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the write", written); err != nil {
		t.Fatal(err)
	}
	after := r.order(t, "QUEUE", apitest.AccessOwner)
	if !slices.Equal(before.Keys, q) || !slices.Equal(between.Keys, []string{q[1], q[0]}) || !slices.Equal(after.Keys, q) {
		t.Fatalf("QUEUE's order went from %+v over %+v to %+v, want the switch to move it and the write to move it back", before, between, after)
	}
	if between.Revision != before.Revision+1 || after.Revision != between.Revision+1 {
		t.Errorf("QUEUE's order went from %+v over %+v to %+v, want a revision of its own for each", before, between, after)
	}
	r.publishOrders(t)
	published := apitest.RankOrderPublications(t, r.Database, "QUEUE")
	if newest := published[len(published)-1].Payload; newest.RankRevision != after.Revision || !slices.Equal(newest.RankOrder.Keys, q) {
		t.Errorf("the newest event of QUEUE holds %+v, want the keys %v at revision %d", newest, q, after.Revision)
	}
}

func storedOrderLeavesAHiddenWriteToItsSwitch(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	q := r.issues(t, "QUEUE", "m", "n")
	h := r.issues(t, "HIDE", "a")
	r.patch(t, apitest.AccessOwner, h[0], map[string]any{"needs_add": []string{q[1]}})
	r.patch(t, apitest.AccessOwner, h[0], map[string]any{"status": "done"})
	before, published := r.order(t, "QUEUE", apitest.AccessOwner), len(apitest.RankOrderPublications(t, r.Database, "QUEUE"))
	if err := r.storeStatus(t.Context(), r.Database.Pool, model.Actor{Kind: "user", ID: apitest.AccessOwner}, h[0], "todo", func() {
		apitest.SeedExec(t, r.Database, "HIDE turns private during its own write", `update projects set visibility = 'private' where key = 'HIDE'`)
	}); err != nil {
		t.Fatal(err)
	}
	after := r.order(t, "QUEUE", apitest.AccessOwner)
	if after.Revision != before.Revision+1 || !slices.Equal(after.Keys, q) {
		t.Errorf("the switch and the hidden write left QUEUE at %+v, was %+v; want the switch's one revision more", after, before)
	}
	if got := len(apitest.RankOrderPublications(t, r.Database, "QUEUE")); got != published {
		t.Errorf("the hidden write left QUEUE with %d order events, want the %d before it", got, published)
	}
}

func storedOrderLeavesAnotherWritersMoveToIt(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	q := r.issues(t, "QUEUE", "m", "n")
	h := r.issues(t, "HIDE", "a")
	open := r.issues(t, "OPEN", "b")
	r.turnPrivate(t, "HIDE")
	r.patch(t, apitest.AccessOwner, h[0], map[string]any{"needs_add": []string{q[1]}})
	r.patch(t, apitest.AccessOwner, open[0], map[string]any{"needs_add": []string{q[1]}})
	r.requireStoredOrder(t, "the public lift", "QUEUE", 1, q[1], q[0])

	before := r.order(t, "QUEUE", apitest.AccessOwner).Revision
	if err := r.storeStatus(t.Context(), r.Database.Pool, model.Actor{Kind: "user", ID: apitest.AccessOwner}, h[0], "in_progress", func() {
		apitest.SeedExec(t, r.Database, "OPEN turns private during the hidden write", `update projects set visibility = 'private' where key = 'OPEN'`)
	}); err != nil {
		t.Fatal(err)
	}
	if published := apitest.RankOrderPublications(t, r.Database, "QUEUE"); len(published) != 1 {
		t.Errorf("the hidden write left QUEUE with %d order events, want the 1 before it", len(published))
	}
	if after := r.order(t, "QUEUE", apitest.AccessOwner).Revision; after != before+1 {
		t.Errorf("the switch and the hidden write moved QUEUE's revision from %d to %d, want the switch's one more", before, after)
	}
	r.publishOrders(t)
	r.requireStoredOrder(t, "the switch of OPEN", "QUEUE", 2, q...)
}

func storedOrderFollowsALinkThatCommitsWhileAWriteWaits(t *testing.T) {
	t.Parallel()
	const reached, middle = "AAA", "MIDDLE"
	for _, contended := range []bool{false, true} {
		t.Run(fmt.Sprintf("beside a writer that takes the reached project first %t", contended), func(t *testing.T) {
			t.Parallel()
			r := newStoredOrderRig(t)
			var first bool
			if err := r.Database.Pool.QueryRow(t.Context(), `select hashtext($1) < hashtext($2) and $1 < $2`,
				store.ProjectOwner(reached).LockKey(), store.ProjectOwner(middle).LockKey()).Scan(&first); err != nil || !first {
				t.Fatalf("%s is locked before %s, by owner and by revision: %t, %v", reached, middle, first, err)
			}
			a := r.issues(t, reached, "m", "n")
			between := r.issues(t, middle, "y")
			open := r.issues(t, "OPEN", "a", "z")
			r.patch(t, apitest.AccessOwner, open[1], map[string]any{"needs_add": between})
			r.publishOrders(t)
			before, published := r.order(t, reached, apitest.AccessOwner), len(apitest.RankOrderPublications(t, r.Database, reached))
			gate, other := r.gate(t), r.gate(t)
			if err := store.LockOwner(t.Context(), gate, store.ProjectOwner(middle)); err != nil {
				t.Fatal(err)
			}

			linked := r.send(t, between[0], map[string]any{"needs_add": a[1:]})
			apitest.WaitForDatabaseLocks(t, gate, 1)
			ranked := r.send(t, open[1], map[string]any{"rank": map[string]string{"before": open[0]}})
			apitest.WaitForDatabaseLocks(t, gate, 2)
			locked := make(chan error, 1)
			if contended {
				go func() {
					locked <- store.LockOwner(context.WithoutCancel(t.Context()), other, store.ProjectOwner(reached))
				}()
				apitest.WaitForDatabaseLocks(t, gate, 3)
			}
			if err := gate.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the link", linked); err != nil {
				t.Fatal(err)
			}
			if contended {
				if err := testwait.Receive(t, "the other writer's first project", locked); err != nil {
					t.Fatal(err)
				}
				apitest.WaitForDatabaseLocks(t, other, 1)
				if err := store.LockOwner(t.Context(), other, store.ProjectOwner(middle)); err != nil {
					t.Fatalf("the other writer takes %s after %s: %v", middle, reached, err)
				}
				if err := other.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if err := testwait.Receive(t, "the rank move", ranked); err != nil {
				t.Fatal(err)
			}
			after, want := r.order(t, reached, apitest.AccessOwner), []string{a[1], a[0]}
			if !slices.Equal(before.Keys, a) || !slices.Equal(after.Keys, want) || after.Revision != before.Revision+1 {
				t.Errorf("the rank move left %s at %+v, was %+v; want the keys %v at the next revision", reached, after, before, want)
			}
			r.publishOrders(t)
			r.requireStoredOrder(t, "the rank move", reached, published+1, want...)
		})
	}
}
