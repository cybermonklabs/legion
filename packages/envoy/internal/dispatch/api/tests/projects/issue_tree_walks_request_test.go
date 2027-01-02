//go:build testhooks

package projects_test

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/treelocks"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// TestTheWalksOfTheIssueTreeGoThroughIssuesThatTheirReaderDoesNotSee walks issue trees on the request pool, on the pool
// itself and in a transaction, in each state of row security. The trees and the blockers go through projects that some of the
// readers don't see. Whoever asks, the locks, the stored event and the decisions come from the whole tree, and what a reader
// may be told holds only the issues that they see.
func TestTheWalksOfTheIssueTreeGoThroughIssuesThatTheirReaderDoesNotSee(t *testing.T) {
	t.Parallel()
	const limited, carol, carols = "dave@example.com", "carol@example.com", "CAROL"
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	rig.CreateProject(t, carols)
	under := func(project, title, parent string, blockers ...string) string {
		fields := map[string]any{"blocked_by": append([]string{}, blockers...)}
		if parent != "" {
			fields["parent"] = parent
		}
		return rig.Issue(t, project, title, fields)
	}
	const public, private = apitest.BrokerTestProject, apitest.PrivateTestProject
	lastBlocker := under(public, "Blocks the blocker", "")
	hiddenBlocker := under(private, "Blocks the child", "", lastBlocker)
	hiddenTop := under(private, "The root", "")
	middle := under(public, "Under the root", hiddenTop)
	hiddenParent := under(private, "The parent", middle)
	child := under(public, "The child", hiddenParent, hiddenBlocker)
	below := under(public, "Under the child", child)
	hiddenBelow := under(private, "Beside it", child)
	belowHidden := under(public, "Under a hidden one", hiddenBelow)
	aliceTop := under(private, "Alice's root", "")
	carolMiddle := under(carols, "Carol's under it", aliceTop)
	aliceLow := under(private, "Alice's under that", carolMiddle)
	carolLow := under(carols, "Carol's at the end", aliceLow)
	deep := under(public, "The root of a deep tree", "")
	for range core.ParentDepthCap - 1 {
		deep = under(private, "One link further down", deep)
	}
	deepest := under(public, "The last one that may stand there", deep)
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, carol, "full", "")
	testserver.MakeProjectPrivateFor(t, rig.Database, rig.Deps, carols, carol)
	testserver.AwaitBackgroundWrites(t, rig.Served)

	readers := []struct {
		name, person string
		sees         []string
		limited      bool
	}{
		{"the owner of a private project", apitest.BrokerTestPerson, []string{public, private}, false},
		{"the owner of another private project", carol, []string{public, carols}, false},
		{"a full member on no list", "erin@example.com", []string{public}, false},
		{"a limited member", limited, []string{public}, true},
	}
	ancestors := map[string][]string{
		child:    {hiddenParent, middle, hiddenTop},
		carolLow: {aliceLow, carolMiddle, aliceTop},
	}
	descendants := []string{below, hiddenBelow, belowHidden}

	walk := func(t *testing.T, ctx context.Context, q core.Queryer, who string, seen func(key string) bool) {
		t.Helper()
		for key, every := range ancestors {
			above, err := refs.IssueAncestors(ctx, q, key)
			if err != nil || !slices.Equal(above.ForLocks(), every) || !slices.Equal(above.ForEvent(), every) {
				t.Errorf("%s: the locks and the event of %s take %v and %v (%v), want %v", who, key, above.ForLocks(), above.ForEvent(), err, every)
			}
			want := slices.DeleteFunc(slices.Clone(every), func(key string) bool { return !seen(key) })
			if got := above.Seen(seen); !slices.Equal(got, want) {
				t.Errorf("%s is told the ancestors %v of %s, want %v", who, got, key, want)
			}
		}
		for name, read := range map[string]func(context.Context, store.Queryer, string) ([]refs.IssueDescendant, error){
			"the issues below": refs.IssueDescendantRows, "the issues that take its priority": refs.IssueInheritingDescendantRows,
		} {
			rows, err := read(ctx, q, child)
			var got []string
			for _, row := range rows {
				got = append(got, row.Key)
			}
			slices.Sort(got)
			if want := slices.Sorted(slices.Values(descendants)); err != nil || !slices.Equal(got, want) {
				t.Errorf("%s: %s %s are %v (%v), want %v", who, name, child, got, err, want)
			}
		}
		err := issuekit.ValidateIssueParent(ctx, q, middle, core.ProjectTie{}, below)
		path := slices.DeleteFunc([]string{middle, below, child, hiddenParent, middle}, func(key string) bool { return !seen(key) })
		if want := "would create a cycle: " + strings.Join(path, " → "); err == nil || err.Error() != want {
			t.Errorf("%s puts %s under %s: %v, want %q", who, middle, below, err, want)
		}
		if err := issuekit.ValidateIssueParent(ctx, q, lastBlocker, core.ProjectTie{}, deepest); err == nil || !strings.HasPrefix(err.Error(), "moving "+lastBlocker+" under "+deepest+" would put") {
			t.Errorf("%s puts %s under %s, %d links below its root: %v, want it refused as too deep", who, lastBlocker, deepest, core.ParentDepthCap, err)
		}
		delivered := func(issue string) workflowstore.DependencyNode {
			return workflowstore.DependencyNode{Issue: issue, Milestone: workflowstore.IssueDelivery}
		}
		waits, err := workflowstore.NewDependencyGraph(q, nil).Path(ctx, []workflowstore.DependencyNode{delivered(child)}, delivered(lastBlocker), core.ParentDepthCap)
		if err != nil || len(waits) == 0 {
			t.Errorf("%s: %s waits for %s through a blocker that not everybody sees: %v (%v), want a path", who, child, lastBlocker, waits, err)
		}
	}
	held := func(ctx context.Context, tx pgx.Tx) (locks []string, payload []string, err error) {
		if _, err = treelocks.Lock(ctx, tx, treelocks.Write{Exclusive: []string{child}, Shared: []string{carolLow}}); err != nil {
			return nil, nil, err
		}
		event, err := issuekit.NewIssueEventPayload(ctx, tx, model.Issue{Key: child, Parent: &hiddenParent}, model.ReferenceChanges{}, nil)
		if err != nil {
			return nil, nil, err
		}
		rows, err := tx.Query(ctx, `select format('%s/%s/%s/%s', classid, objid, objsubid, mode) from pg_locks
			where locktype = 'advisory' and pid = pg_backend_pid() order by 1`)
		if err != nil {
			return nil, nil, err
		}
		locks, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return locks, event.Ancestors, err
	}
	inTransaction := func(ctx context.Context, pool *store.Pool, do func(pgx.Tx)) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		do(tx)
	}
	every := core.WithHeldViewer(t.Context(), *model.ServerViewer)
	var wantLocks []string
	inTransaction(every, rig.Database.Pool, func(tx pgx.Tx) {
		var event []string
		var err error
		if wantLocks, event, err = held(every, tx); err != nil || len(wantLocks) < 3 || !slices.Equal(event, ancestors[child]) {
			t.Fatalf("as the tables' owner: the locks %v and the event's ancestors %v (%v), want the locks of two trees and %v", wantLocks, event, err, ancestors[child])
		}
	})

	limit := func() { testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", public) }
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		for _, reader := range readers {
			if reader.limited && !state.Policies {
				continue
			}
			who := "while " + state.Name + ", " + reader.name
			viewer := model.Viewer{Sees: reader.sees, Person: reader.person, Open: !reader.limited, Restricted: reader.limited}
			ctx := store.WithViewer(core.WithHeldViewer(t.Context(), viewer), store.Viewer{Sees: reader.sees, Person: reader.person, Open: !reader.limited})
			seen := core.IssueKeySeen(ctx)
			state.RequireRole(t, "the walks of "+reader.name, func() {
				ctx := roles.Load().Watch(ctx, "the walks of "+reader.name)
				requests := rig.Served.Deps.Requests.Pool
				walk(t, ctx, requests, who+", on the pool", seen)
				inTransaction(ctx, requests, func(tx pgx.Tx) {
					walk(t, ctx, tx, who+", in a transaction", seen)
					locks, event, err := held(ctx, tx)
					if err != nil || !slices.Equal(locks, wantLocks) || !slices.Equal(event, ancestors[child]) {
						t.Errorf("%s: a write of %s takes the locks %v and stores the ancestors %v (%v), want %v and %v", who, child, locks, event, err, wantLocks, ancestors[child])
					}
				})
			})
		}
	})
}
