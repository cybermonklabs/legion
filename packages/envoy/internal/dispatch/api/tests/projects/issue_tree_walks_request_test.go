//go:build testhooks

package projects_test

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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
	hiddenTop := rig.Issue(t, private, "The root", map[string]any{"priority": 1})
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
	closing := under(public, "It closes above a hidden one", "")
	openBelow := under(private, "Open below it", closing)
	closedTop := under(private, "Closed, and the only one under the rule", "")
	closedMiddle := under(public, "Closed below that", closedTop)
	closedLow := under(public, "Closed at the end", closedMiddle)
	for _, key := range []string{closedLow, closedMiddle, closedTop} {
		apitest.RequireTaken(t, "close "+key, rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"status": "done"}), http.StatusOK)
	}
	urgent := rig.Issue(t, private, "First of all", map[string]any{"priority": 0})
	underUrgent := rig.Issue(t, public, "It has a priority of its own", map[string]any{"parent": urgent, "priority": 2})
	takesUrgent := under(public, "It takes the priority from above", urgent)
	besideMiddle := under(public, "Beside the one under the root", hiddenTop)
	planNeeds := under(public, "A plan needs it", "")
	hiddenPlan := under(private, "It has that plan", "")
	waitsForPlan := under(public, "It waits for the one with the plan", "", hiddenPlan)
	inTransactionOf(t, t.Context(), rig.Database.Pool, func(tx pgx.Tx) {
		_, _, err := workflowstore.PutPlan(t.Context(), tx, workflowstore.PlanWrite{
			ID: uuid.NewString(), Issue: hiddenPlan, Generation: new(int64(1)), Source: new(workflowstore.PlanSourceDefault),
			Tasks: []workflowstore.PlanTask{{
				ID: "work", Role: "implementer", Needs: &[]string{"dispatch://" + planNeeds},
				QualifiedNeeds: []workflowstore.TaskNeed{{Reference: "dispatch://" + planNeeds, Issue: planNeeds}},
			}},
		}, model.Actor{Kind: "session", ID: "legion-daemon:" + private}, time.Now())
		if err == nil {
			err = tx.Commit(t.Context())
		}
		if err != nil {
			t.Fatalf("store the plan of %s: %v", hiddenPlan, err)
		}
	})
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
			if err != nil || !slices.Equal(above.Every(), every) {
				t.Errorf("%s: the issues above %s are %v (%v), want %v", who, key, above.Every(), err, every)
			}
			want := slices.DeleteFunc(slices.Clone(every), func(key string) bool { return !seen(key) })
			if got := above.Seen(core.IssueKeySeen(ctx)); !slices.Equal(got, want) {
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
		waiting, err := issuekit.IssuesWaitingOn(ctx, q, []string{lastBlocker})
		if err != nil || !slices.Equal(waiting, []string{hiddenBlocker}) {
			t.Errorf("%s: %v wait for %s (%v), want %s", who, waiting, lastBlocker, err, hiddenBlocker)
		}
		delivered := func(issue string) workflowstore.DependencyNode {
			return workflowstore.DependencyNode{Issue: issue, Milestone: workflowstore.IssueDelivery}
		}
		waits, err := workflowstore.NewDependencyGraph(q, nil).Path(ctx, []workflowstore.DependencyNode{delivered(child)}, delivered(lastBlocker), core.ParentDepthCap)
		if err != nil || len(waits) == 0 {
			t.Errorf("%s: %s waits for %s through a blocker that not everybody sees: %v (%v), want a path", who, child, lastBlocker, waits, err)
		}
		waits, err = workflowstore.NewDependencyGraph(q, nil).Path(ctx, []workflowstore.DependencyNode{delivered(waitsForPlan)}, delivered(planNeeds), core.ParentDepthCap)
		if err != nil || len(waits) == 0 {
			t.Errorf("%s: %s waits for %s through the plan of an issue that not everybody sees: %v (%v), want a path", who, waitsForPlan, planNeeds, waits, err)
		}
	}
	decide := func(t *testing.T, ctx context.Context, q core.Queryer, who string, seen func(key string) bool) {
		t.Helper()
		done := "done"
		for _, judged := range []struct {
			what  string
			step  core.IssueWriteStep
			holds string
			names []string
		}{
			{"the close of " + closing, core.IssueWriteStep{Key: closing, Project: public, StatusBefore: "todo", StatusAfter: &done}, public, []string{openBelow}},
			{"the move of " + lastBlocker + " under " + closedMiddle, core.IssueWriteStep{Key: lastBlocker, Project: public, StatusBefore: "todo", Reparent: true, ParentAfter: &closedMiddle}, private, []string{closedMiddle}},
		} {
			conflict, err := issuekit.ParentStatusConflictOf(ctx, q, issuekit.IssueWritePlan{Steps: []core.IssueWriteStep{judged.step}},
				func(project string) bool { return project == judged.holds }, core.ProjectTie{})
			if err != nil || conflict == nil {
				t.Errorf("%s: %s is answered %v (%v), want a conflict", who, judged.what, conflict, err)
				continue
			}
			var got []string
			for _, issue := range conflict.Issues {
				got = append(got, issue.Key)
			}
			if want := slices.DeleteFunc(judged.names, func(key string) bool { return !seen(key) }); !slices.Equal(got, want) {
				t.Errorf("%s: the conflict of %s names %v, want %v", who, judged.what, got, want)
			}
		}
		writer := core.IssueWriter{Actor: model.Actor{Kind: "session", ID: "a-session"}, Credential: &model.Credential{}}
		_, asChild := issuekit.RefuseNewChildP0WithoutScope(ctx, q, writer, public, takesUrgent)
		for what, err := range map[string]error{
			"to clear the priority of " + underUrgent: issuekit.RefuseP0BeforeSettlement(ctx, q, writer, underUrgent, core.P0Write{NamesPriority: true}),
			"a new issue under " + takesUrgent:        asChild,
		} {
			var refused *apicode.Refused
			if !errors.As(err, &refused) || refused.Code != apicode.OAuthScopeRequired || !seen(urgent) && strings.Contains(err.Error(), urgent) {
				t.Errorf("%s: %s is answered %v, want %v, and %s named only for who sees it", who, what, err, apicode.OAuthScopeRequired, urgent)
			}
		}
		loaded, err := issuekit.LoadIssuesOfDerivedEventsForTest(ctx, q, descendants)
		for _, key := range descendants {
			issue := loaded[key]
			if err != nil || issue.Key != key || issue.ResolvedPriority == nil || *issue.ResolvedPriority != 1 || issue.PriorityFrom == nil || *issue.PriorityFrom != hiddenTop {
				t.Errorf("%s: an event of %s holds %+v (%v), want its priority 1 from %s", who, key, issue, err, hiddenTop)
			}
		}
		targets := map[string]pmdoc.BlockTarget{besideMiddle: {Issue: besideMiddle}, lastBlocker: {Issue: lastBlocker}}
		err = refs.MarkTargetsInTreeForTest(ctx, q, []string{middle, hiddenTop}, []string{besideMiddle, lastBlocker}, targets)
		if err != nil || !targets[besideMiddle].InIssueTree || targets[lastBlocker].InIssueTree {
			t.Errorf("%s: a plan of %s may need a task of %s alone, which shares its root: %+v (%v)", who, middle, besideMiddle, targets, err)
		}
	}
	circles := func(t *testing.T, ctx context.Context, tx pgx.Tx, who string) {
		t.Helper()
		refused := func(what string, err error, want string) {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %s is answered %v, want a refusal with %q", who, what, err, want)
				return
			}
			for _, key := range []string{hiddenBlocker, hiddenTop, middle, hiddenParent, below, hiddenBelow, belowHidden} {
				if regexp.MustCompile(`\b` + regexp.QuoteMeta(key) + `\b`).MatchString(err.Error()) {
					t.Errorf("%s: %s is refused with %q, which names %s: nobody named that issue", who, what, err, key)
				}
			}
		}
		refused("a blocker that waits for the issue through another one", issuekit.AssertBlockersLeaveNoWaitPath(ctx, tx, nil, lastBlocker, []string{child}),
			lastBlocker+" would wait on itself through blocked_by and parent links")
		refused("a plan whose task waits for the plan's own issue through another one", issuekit.AssertPlanDependencyGraph(ctx, tx, nil, &workflowstore.Plan{
			Issue: lastBlocker,
			Tasks: []workflowstore.PlanTask{{ID: "one", Role: "implementer", Needs: &[]string{}, Attesters: &[]workflowstore.PlanAttester{}, ChildIssue: child}},
		}), child+" → another issue's dependency → ")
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
	reopens := func(t *testing.T, ctx context.Context, tx pgx.Tx, who string) {
		t.Helper()
		if above, err := issuekit.LockPatchOwnersAndParentForTest(ctx, tx, closedLow, true, false); err != nil || !slices.Equal(above, []string{closedMiddle, closedTop}) {
			t.Errorf("%s: to reopen %s locks %v above it (%v), want %s and %s", who, closedLow, above, err, closedMiddle, closedTop)
		}
		stopped, err := issuekit.StopFanoutRecipients(ctx, tx, child)
		if want := slices.Sorted(slices.Values(descendants)); err != nil || !slices.Equal(stopped, want) {
			t.Errorf("%s: the stop of %s reaches %v (%v), want %v", who, child, stopped, err, want)
		}
	}
	every := core.WithHeldViewer(t.Context(), *model.ServerViewer)
	var wantLocks []string
	inTransactionOf(t, every, rig.Database.Pool, func(tx pgx.Tx) {
		var event []string
		var err error
		if wantLocks, event, err = held(every, tx); err != nil || len(wantLocks) < 3 || !slices.Equal(event, ancestors[child]) {
			t.Fatalf("as the tables' owner: the locks %v and the event's ancestors %v (%v), want the locks of two trees and %v", wantLocks, event, err, ancestors[child])
		}
	})

	storetest.HideFromRequests(t, rig.Database, "workflow_tuples", `to_id = '`+hiddenPlan+`'`)
	limit := func() { testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", public) }
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		for _, reader := range readers {
			if reader.limited && !state.Policies {
				continue
			}
			who := "while " + state.Name + ", " + reader.name
			viewer := model.Viewer{Sees: reader.sees, Person: reader.person, Open: !reader.limited, Restricted: reader.limited, AnyPrivate: true}
			ctx := store.WithViewer(core.WithHeldViewer(t.Context(), viewer), store.Viewer{Sees: reader.sees, Person: reader.person, Open: !reader.limited})
			seen := func(key string) bool {
				return slices.ContainsFunc(reader.sees, func(project string) bool { return strings.HasPrefix(key, project+"-") })
			}
			state.RequireRole(t, "the walks of "+reader.name, func() {
				ctx := roles.Load().Watch(ctx, "the walks of "+reader.name)
				requests := rig.Served.Deps.Requests.Pool
				walk(t, ctx, requests, who+", on the pool", seen)
				decide(t, ctx, requests, who+", on the pool", seen)
				inTransactionOf(t, ctx, requests, func(tx pgx.Tx) {
					walk(t, ctx, tx, who+", in a transaction", seen)
					decide(t, ctx, tx, who+", in a transaction", seen)
					circles(t, ctx, tx, who)
					locks, event, err := held(ctx, tx)
					if err != nil || !slices.Equal(locks, wantLocks) || !slices.Equal(event, ancestors[child]) {
						t.Errorf("%s: a write of %s takes the locks %v and stores the ancestors %v (%v), want %v and %v", who, child, locks, event, err, wantLocks, ancestors[child])
					}
					reopens(t, ctx, tx, who)
				})
			})
		}
	})
	apitest.RequireTaken(t, "the move of "+below+", whose route declares the walk of the tree",
		rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+below, map[string]any{"parent": middle}), http.StatusOK)
}

func inTransactionOf(t *testing.T, ctx context.Context, pool *store.Pool, do func(pgx.Tx)) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	do(tx)
}
