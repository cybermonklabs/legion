//go:build testhooks

package dependencies_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const recomputesNow = `set constraints all immediate`

func marks(marker string) graphWrite {
	return statement(`select set_config('dispatch.dependency_locks', $1, true)`, marker)
}

func (roles dependencyRoles) served(role string) {
	roles.t.Helper()
	apitest.SeedExec(roles.t, roles.rig.Database, "the priority of the "+role, `
		insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('issue', $1, 'advances', 'priority', 'p-01', now(), '{"kind":"user","id":"alice"}', 0)`, roles.key(role))
}

func (roles dependencyRoles) addsUnder(parent string) graphWrite {
	return statement(`insert into issues (key, project_key, number, title, status, created_by, rank, parent_key)
		values ($1 || '-99', $1, 99, 'New', 'todo', '{"kind":"user","id":"alice"}', 'Z2000', $2)`, roles.project, roles.key(parent))
}

func (roles dependencyRoles) movesUnder(role, parent string) graphWrite {
	return statement(`update issues set parent_key = $2 where key = $1`, roles.key(role), roles.key(parent))
}

func requireStoredRowsEqualTheWalk(t *testing.T, database *store.Store) {
	t.Helper()
	members, err := graphcensus.CensusPriorityMembers(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("take the census of priority_members: %v", err)
	}
	resolved, err := graphcensus.CensusIssueResolved(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("take the census of issue_resolved: %v", err)
	}
	for table, report := range map[string]interface {
		Equal() bool
		Write(io.Writer)
	}{"priority_members": members, "issue_resolved": resolved} {
		if !report.Equal() {
			var lines strings.Builder
			report.Write(&lines)
			t.Errorf("%s is not the walk over its sources:\n%s", table, lines.String())
		}
	}
}

func membersLock(t *testing.T, database *store.Store, backend uint32) (modes []string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(mode order by mode), '{}') from pg_locks
		where pid = $1 and granted and locktype = 'advisory' and objid = 0 and objsubid = 2
			and classid = hashtext('dispatch-priority-members')::oid`, backend).Scan(&modes); err != nil {
		t.Fatal(err)
	}
	return modes
}

func stopRecomputes(t *testing.T, database *store.Store) {
	t.Helper()
	apitest.SeedExec(t, database, "the stop of a recompute", `
		create function stop_recompute() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock_shared(hashtext('stop-recompute'), hashtext(new.issue_key));
			return null;
		end $$;
		create trigger stop_recompute after insert on priority_members for each row execute function stop_recompute();`)
}

func holdRecompute(t *testing.T, database *store.Store, issue string) holder {
	t.Helper()
	return hold(t, database, statement(`select pg_advisory_xact_lock(hashtext('stop-recompute'), hashtext($1))`, issue))
}

func stopCommits(t *testing.T, database *store.Store) {
	t.Helper()
	apitest.SeedExec(t, database, "the stop of a commit whose other triggers ran", `
		create table ending_commits (issue_key text);
		create function note_commit() returns trigger language plpgsql security definer as $$
		begin
			insert into ending_commits values (new.issue_key);
			return null;
		end $$;
		create function stop_commit() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock_shared(hashtext('stop-commit'), hashtext(new.issue_key));
			return null;
		end $$;
		create constraint trigger note_commit after insert on events deferrable initially deferred
			for each row when (new.issue_key is not null) execute function note_commit();
		create constraint trigger stop_commit after insert on ending_commits deferrable initially deferred
			for each row execute function stop_commit();`)
}

func holdCommit(t *testing.T, database *store.Store, issue string) holder {
	t.Helper()
	return hold(t, database, statement(`select pg_advisory_xact_lock(hashtext('stop-commit'), hashtext($1))`, issue))
}

func commitOnTheMarkAlone(t *testing.T, database *store.Store) {
	t.Helper()
	apitest.SeedExec(t, database, "commits that try no tree lock", `
		create or replace function dependency_trees_hold(p_issue_keys text[], p_former_root text default null) returns void language sql as 'select'`)
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestACreateUnderAParentCommitsWhileAReparentInAnotherTreeIsHeldInItsRecompute(t *testing.T) {
	rig := newDependencyRig(t)
	stopRecomputes(t, rig.Database)
	here, there := planting("parent")(t, rig, "HERE"), planting("moved", "above")(t, rig, "THERE")
	here.served("parent root")
	there.served("above root")
	held := holdRecompute(t, rig.Database, there.key("moved"))
	move := start(t, rig.Handler, reparenting("moved", "above")(there), nil)
	move.waitsBehind(t, rig.Database, held)
	if modes := membersLock(t, rig.Database, move.backend.Load()); !slices.Equal(modes, []string{"ShareLock"}) {
		t.Errorf("the reparent holds the key of priority_members as %v, want it shared", modes)
	}
	for _, create := range []struct {
		name    string
		request *http.Request
	}{
		{"a create under a parent", creating("v1", func(roles dependencyRoles) map[string]any { return map[string]any{"parent": roles.key("parent")} })(here)},
		{"a create without a parent", creating("v1", func(dependencyRoles) map[string]any { return map[string]any{} })(planting()(t, rig, "ALONE"))},
	} {
		apitest.WantStatus(t, create.name, start(t, rig.Handler, create.request, nil).answers(t), http.StatusCreated)
	}
	move.waitsBehind(t, rig.Database, held)
	held.release(t)
	apitest.WantStatus(t, "the reparent", move.answers(t), http.StatusOK)
	requireStoredRowsEqualTheWalk(t, rig.Database)
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestAMarkedRecomputeStoresNoRowOfATreeItDoesNotHold(t *testing.T) {
	rig := newDependencyRig(t)
	for i, row := range []struct {
		name           string
		stands, misses func(dependencyRoles) graphWrite
	}{
		{"a create whose parent is now in another tree", func(roles dependencyRoles) graphWrite {
			return inOrder(marks("tree"), exclusive(roles.key("left root")).take, exclusive(roles.key("joined root")).take, roles.movesUnder("left", "joined root"))
		}, func(roles dependencyRoles) graphWrite {
			return inOrder(marks("created"), shared(roles.key("other root")).take, roles.addsUnder("below"))
		}},
		{"a write of advances that holds no tree", createUnderBelow, func(roles dependencyRoles) graphWrite {
			return inOrder(marks("tree"), advances(roles.key("below")))
		}},
		{"a move that holds only the tree that it joins", createUnderBelow, func(roles dependencyRoles) graphWrite {
			return inOrder(marks("tree"), exclusive(roles.key("joined root")).take, roles.movesUnder("left", "joined root"))
		}},
		{"a move of a root that holds only the tree that it joins", createUnderBelow, func(roles dependencyRoles) graphWrite {
			return inOrder(marks("tree"), exclusive(roles.key("joined root")).take, roles.movesUnder("left root", "joined root"))
		}},
		{"a write of a priority of its own that holds no tree", createUnderBelow, func(roles dependencyRoles) graphWrite {
			return inOrder(marks("tree"), statement(`update issues set priority = 1 where key = $1`, roles.key("below")))
		}},
		{"a write of a repository that holds no tree", createUnderBelow, func(roles dependencyRoles) graphWrite {
			return inOrder(marks("tree"), statement(`update issues set repo = 'example/widget' where key = $1`, roles.key("below")))
		}},
		{"a write of components that holds no tree", createUnderBelow, func(roles dependencyRoles) graphWrite {
			return inOrder(marks("tree"), statement(`insert into issue_components (issue_key, mode, project_key) values ($1, 'explicit', $2)`, roles.key("below"), roles.project))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			roles := planting("left", "joined", "other")(t, rig, fmt.Sprintf("MISS%d", i+1))
			roles.t = t
			roles.plant("below", "left")
			roles.served("left root")
			stands, misses := hold(t, rig.Database, row.stands(roles)), hold(t, rig.Database, row.misses(roles))
			if _, err := stands.tx.Exec(t.Context(), recomputesNow); err != nil {
				t.Fatalf("the write that holds its trees: %v", err)
			}
			if _, err := misses.tx.Exec(t.Context(), recomputesNow); !store.ReadSQLState(err).Is(pgerrcode.SerializationFailure) {
				t.Errorf("the write that misses a tree answered %v, want a serialization failure", err)
				if err == nil {
					_ = misses.tx.Commit(t.Context())
				}
			} else {
				misses.release(t)
			}
			if err := stands.tx.Commit(t.Context()); err != nil {
				t.Fatalf("commit the write that holds its trees: %v", err)
			}
			requireStoredRowsEqualTheWalk(t, rig.Database)
		})
	}
}

func createUnderBelow(roles dependencyRoles) graphWrite {
	return inOrder(marks("created"), shared(roles.key("left root")).take, roles.addsUnder("below"))
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestAMarkedRecomputePassesWhileAnotherWriteWaitsForItsTree(t *testing.T) {
	rig := newDependencyRig(t)
	for i, row := range []struct {
		name  string
		write func(dependencyRoles) graphWrite
	}{
		{"a create", createUnderBelow},
		{"a create with a blocker", func(roles dependencyRoles) graphWrite {
			return inOrder(marks("created"), exclusive(roles.key("left root")).take, roles.addsUnder("below"))
		}},
		{"a write of advances", func(roles dependencyRoles) graphWrite {
			return inOrder(marks("tree"), exclusive(roles.key("left root")).take, advances(roles.key("below")))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			roles := planting("left")(t, rig, fmt.Sprintf("WAITED%d", i+1))
			roles.t = t
			roles.plant("below", "left")
			write := hold(t, rig.Database, row.write(roles))
			waiter := hold(t, rig.Database, statement(`select 1`))
			waited := make(chan error, 1)
			go func() {
				waited <- exclusive(roles.key("left root")).take(context.WithoutCancel(t.Context()), waiter.tx)
			}()
			awaitBehind(t, rig.Database, waiter.backend, write.backend)
			if _, err := write.tx.Exec(t.Context(), recomputesNow); err != nil {
				t.Errorf("the recompute while another write waits for the tree: %v", err)
			}
			if err := write.tx.Commit(t.Context()); err != nil {
				t.Errorf("commit: %v", err)
			}
			if err := testwait.Receive(t, "the other write to get the tree", waited); err != nil {
				t.Error(err)
			}
			waiter.release(t)
			requireStoredRowsEqualTheWalk(t, rig.Database)
		})
	}
}

func awaitBehind(t *testing.T, database *store.Store, waiter, by uint32) {
	t.Helper()
	testwait.Eventually(t, "one transaction to wait for the other", func() bool {
		var waits bool
		if err := database.Pool.QueryRow(t.Context(), `select $1::int = any(pg_blocking_pids($2::int))`, by, waiter).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits
	})
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestAnUnmarkedRecomputeTakesTheKeyExclusiveAndWaitsForAMarkedOne(t *testing.T) {
	rig := newDependencyRig(t)
	roles := planting("marked", "above", "unmarked", "beside")(t, rig, "MODES")
	marked := hold(t, rig.Database, inOrder(marks("tree"), exclusive(roles.key("marked root")).take, exclusive(roles.key("above root")).take,
		roles.movesUnder("marked", "above"), statement(recomputesNow)))
	if modes := membersLock(t, rig.Database, marked.backend); !slices.Equal(modes, []string{"ShareLock"}) {
		t.Errorf("the marked write holds the key as %v, want it shared", modes)
	}
	unmarked := hold(t, rig.Database, roles.movesUnder("unmarked", "beside"))
	recomputed := make(chan error, 1)
	go func() {
		_, err := unmarked.tx.Exec(context.WithoutCancel(t.Context()), recomputesNow)
		recomputed <- err
	}()
	awaitBehind(t, rig.Database, unmarked.backend, marked.backend)
	if err := marked.tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the unmarked recompute", recomputed); err != nil {
		t.Fatal(err)
	}
	if modes := membersLock(t, rig.Database, unmarked.backend); !slices.Equal(modes, []string{"ExclusiveLock"}) {
		t.Errorf("the unmarked write holds the key as %v, want it exclusive", modes)
	}
	if err := unmarked.tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireStoredRowsEqualTheWalk(t, rig.Database)
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestEachMarkedWriteHoldsThePriorityMembersKeyShared(t *testing.T) {
	rig := newDependencyRig(t)
	apitest.SeedExec(t, rig.Database, "what each recompute holds", `
		create table recomputes (marker text, modes text);
		create function note_recompute() returns trigger language plpgsql as $$
		begin
			insert into recomputes select current_setting('dispatch.dependency_locks', true), string_agg(mode, ' ' order by mode) from pg_locks
			where pid = pg_backend_pid() and granted and locktype = 'advisory' and objid = 0 and objsubid = 2
				and classid = hashtext('dispatch-priority-members')::oid;
			return null;
		end $$;
		create trigger note_recompute after insert on priority_members for each statement execute function note_recompute();
		create trigger note_recompute after insert on issue_resolved for each statement execute function note_recompute();`)
	priority := apitest.CreateTestPriority(t, rig.Handler, map[string]any{"title": "A stated priority"}, "alice").ID
	patch := func(body map[string]any) func(dependencyRoles) *http.Request { return patching("v1", "issue", body) }
	for i, row := range []struct {
		name, marker string
		request      func(dependencyRoles) *http.Request
	}{
		{"a reparent", "tree", reparenting("issue", "above")},
		{"a write of advances", "tree", patch(map[string]any{"advances": []string{priority}})},
		{"a write of its own priority", "tree", patch(map[string]any{"priority": 1})},
		{"a state write that unlinks a child", "tree", putting("issue root", map[string]any{"state": "done", "unlink_children": true})},
		{"a write of the repository", "tree", patch(map[string]any{"repo": "example/widget"})},
		{"a write of the components", "tree", patch(map[string]any{"components": map[string]any{"mode": "none", "reason": "It changes no component."}})},
		{"a create under a parent", "created", creating("v1", func(roles dependencyRoles) map[string]any { return map[string]any{"parent": roles.key("issue")} })},
		{"a create with a blocker", "created", creating("v1", func(roles dependencyRoles) map[string]any {
			return map[string]any{"parent": roles.key("issue"), "blocked_by": []string{roles.key("above")}}
		})},
		{"a create that states a priority", "created", creating("v1", func(dependencyRoles) map[string]any { return map[string]any{"advances": []string{priority}} })},
		{"a create alone", "created", creating("v1", func(dependencyRoles) map[string]any { return map[string]any{} })},
	} {
		t.Run(row.name, func(t *testing.T) {
			roles := planting("issue", "above")(t, rig, fmt.Sprintf("MARK%d", i+1))
			roles.t = t
			apitest.SeedExec(t, rig.Database, "forget the recomputes of the fixture", `truncate recomputes`)
			if answer := rig.Serve(row.request(roles)); answer.Code/100 != 2 {
				t.Fatalf("answered %d %s", answer.Code, answer.Body)
			}
			var held []string
			if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(distinct concat_ws(' ', marker, modes)), '{}') from recomputes`).Scan(&held); err != nil {
				t.Fatal(err)
			}
			if want := []string{row.marker + " ShareLock"}; !slices.Equal(held, want) {
				t.Errorf("its recomputes ran under %v, want %v", held, want)
			}
		})
	}
	requireStoredRowsEqualTheWalk(t, rig.Database)
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestTwoWritesOfOneTreeLeaveTheStoredRowsEqualToTheWalk(t *testing.T) {
	rig := newDependencyRig(t)
	create := creating("v1", func(roles dependencyRoles) map[string]any { return map[string]any{"parent": roles.key("issue")} })
	root := func(body map[string]any) func(dependencyRoles) *http.Request {
		return patching("v1", "issue root", body)
	}
	priority := apitest.CreateTestPriority(t, rig.Handler, map[string]any{"title": "A priority of a root"}, "alice").ID
	project := 0
	for _, pair := range []struct {
		name       string
		one, other func(dependencyRoles) *http.Request
	}{
		{"advances and a move into the tree", root(map[string]any{"advances": []string{priority}}), reparenting("moved", "issue")},
		{"advances and a create in the tree", root(map[string]any{"advances": []string{priority}}), create},
		{"the repository and a create in the tree", root(map[string]any{"repo": "example/widget"}), create},
		{"components and a move into the tree", root(map[string]any{"components": map[string]any{"mode": "none", "reason": "It changes no component."}}), reparenting("moved", "issue")},
	} {
		for _, order := range []struct {
			name          string
			first, second func(dependencyRoles) *http.Request
		}{{pair.name, pair.one, pair.other}, {pair.name + ", the other first", pair.other, pair.one}} {
			project++
			t.Run(order.name, func(t *testing.T) {
				roles := planting("issue", "moved")(t, rig, fmt.Sprintf("PAIR%d", project))
				roles.t = t
				roles.plant("below", "moved")
				first := start(t, rig.Handler, order.first(roles), appendsEvent)
				first.arrives(t)
				second := startSettled(t, rig, order.second(roles))
				if len(second.answer) != 0 {
					t.Error("the second write answered while the first was open")
				}
				for _, write := range []*writing{first, second} {
					if answer := write.answers(t); answer.Code/100 != 2 {
						t.Errorf("answered %d %s", answer.Code, answer.Body)
					}
				}
				requireStoredRowsEqualTheWalk(t, rig.Database)
			})
		}
	}
}

func deadlocks(t *testing.T, database *store.Store) (count int) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `select pg_stat_force_next_flush()`); err != nil {
			return err
		}
		return tx.QueryRow(t.Context(), `select deadlocks from pg_stat_database where datname = current_database()`).Scan(&count)
	}); err != nil {
		t.Fatal(err)
	}
	return count
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestAMarkedRecomputeRefusesAStatusOrEventWriterBeforeCopyingItsFields(t *testing.T) {
	apitest.ExpectConflict(t)
	rig := newDependencyRig(t)
	stopCommits(t, rig.Database)
	status := patching("v1", "below", map[string]any{"status": "in_progress"})
	comment := requesting(http.MethodPost, "v1", "below", "/comments", func(dependencyRoles) map[string]any { return map[string]any{"body": "An event."} })
	priority := apitest.CreateTestPriority(t, rig.Handler, map[string]any{"title": "A stated priority"}, "alice").ID
	for i, row := range []struct {
		name          string
		apart         bool
		field, marked func(dependencyRoles) *http.Request
	}{
		{"a status in another project beside a reparent", true, status, reparenting("issue", "above")},
		{"an event in another project beside a reparent", true, comment, reparenting("issue", "above")},
		{"an event beside a reparent", false, comment, reparenting("issue", "above")},
		{"a status beside a write of advances", false, status, patching("v1", "issue", map[string]any{"advances": []string{priority}})},
	} {
		t.Run(row.name, func(t *testing.T) {
			roles := planting("issue", "above")(t, rig, fmt.Sprintf("FIELD%d", i+1))
			roles.t = t
			roles.plant("between", "issue")
			roles.served("above root")
			below := roles
			if row.apart {
				below = planting()(t, rig, fmt.Sprintf("BELOW%d", i+1))
				below.t = t
				below.issues["between"] = roles.key("between")
			}
			below.plant("below", "between")
			graph, events, ended := rig.graph(t), projectEvents(t, roles), deadlocks(t, rig.Database)
			held := holdCommit(t, rig.Database, below.key("below"))
			field := start(t, rig.Handler, row.field(below), nil)
			field.waitsBehind(t, rig.Database, held)
			refused := start(t, rig.Handler, row.marked(roles), nil).answers(t)
			if rig.graph(t) != graph || projectEvents(t, roles) != events {
				t.Error("the refused write left a change")
			}
			held.release(t)
			if answer := field.answers(t); answer.Code/100 != 2 {
				t.Errorf("the writer of the field answered %d %s", answer.Code, answer.Body)
			}
			requireStoredRowsEqualTheWalk(t, rig.Database)
			wantConflict(t, refused)
			apitest.WantStatus(t, "the same write sent again", rig.Serve(row.marked(roles)), http.StatusOK)
			if now := deadlocks(t, rig.Database); now != ended {
				t.Errorf("PostgreSQL ended %d writes as a deadlock", now-ended)
			}
			requireStoredRowsEqualTheWalk(t, rig.Database)
		})
	}
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestAStatusChangesSecondUnlinkWithARealTargetWriterKeepsItsRecoveryPoint(t *testing.T) {
	apitest.ExpectConflict(t)
	rig := newDependencyRig(t)
	for i, sent := range []struct{ name, key string }{{"without a key", ""}, {"with a key", uuid.NewString()}} {
		t.Run(sent.name, func(t *testing.T) {
			roles := planting("issue")(t, rig, fmt.Sprintf("UNLINK%d", i+1))
			roles.t = t
			roles.plant("first", "issue")
			roles.plant("second", "issue")
			roles.plant("target", "second")
			roles.served("issue")
			send := func() *httptest.ResponseRecorder {
				request := requesting(http.MethodPost, "v1", "issue", "/status-change", func(dependencyRoles) map[string]any {
					return map[string]any{"status": "done", "unlink_children": true}
				})(roles)
				if sent.key != "" {
					keyed(request, sent.key)
				}
				return rig.Serve(request)
			}
			requireUnlinked := func(role string, want bool) {
				t.Helper()
				if got := apitest.CountRows(t, rig.Database, `select count(*) from issues where key = $1 and parent_key is null`, roles.key(role)) == 1; got != want {
					t.Errorf("the %s child is unlinked = %t, want %t", role, got, want)
				}
			}

			ended := deadlocks(t, rig.Database)
			writer := hold(t, rig.Database, statement(`select from issues where key = $1 for no key update`, roles.key("target")))
			answer := send()
			wantConflict(t, answer)
			if refusal := apitest.DecodeBody[core.StatusChangeRefusalForTest](t, answer); len(refusal.Changed) != 1 || refusal.Changed[0].Key != roles.key("first") {
				t.Errorf("the refusal is %+v, want one that lists the change of %s, which stands", refusal, roles.key("first"))
			}
			requireUnlinked("first", true)
			requireUnlinked("second", false)
			requireStatusOf(t, roles, "issue", "todo")
			events := eventsOf(t, rig.Database, roles.key("first"))

			writer.release(t)
			apitest.WantStatus(t, "the same request again", send(), http.StatusOK)
			requireUnlinked("second", true)
			requireStatusOf(t, roles, "issue", "done")
			if again := eventsOf(t, rig.Database, roles.key("first")); again != events {
				t.Errorf("the same request again wrote %d events of the first child, want none", again-events)
			}
			if now := deadlocks(t, rig.Database); now != ended {
				t.Errorf("PostgreSQL ended %d writes as a deadlock", now-ended)
			}
			requireStoredRowsEqualTheWalk(t, rig.Database)
		})
	}
}
