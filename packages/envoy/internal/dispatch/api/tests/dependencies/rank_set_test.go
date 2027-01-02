//go:build testhooks

package dependencies_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func holdProject(t *testing.T, database *store.Store, project string) holder {
	t.Helper()
	return hold(t, database, func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.ProjectOwner(project))
	})
}

func (roles dependencyRoles) makesWait(role string) func(far string) {
	return func(far string) { linking(roles.t, roles.rig.Database)(roles.key(role), far) }
}

func linkWhileItWaits(t *testing.T, rig *dependencyRig, project string, link func(far string), added []string, begin func() *writing) *httptest.ResponseRecorder {
	t.Helper()
	holder := holdProject(t, rig.Database, project)
	write := begin()
	for i, name := range added {
		write.waitsBehind(t, rig.Database, holder)
		far := planting("ahead", "behind")(t, rig, name)
		link(far.key("behind"))
		released := holder
		if i < len(added)-1 {
			holder = holdProject(t, rig.Database, name)
		}
		released.release(t)
	}
	return write.answers(t)
}

func movesEachProjectSet(t *testing.T, rig *dependencyRig, project string, link func(far string), begin func(*staleReads) *writing) *httptest.ResponseRecorder {
	t.Helper()
	changes := make([]func(), 2)
	for i := range changes {
		changes[i] = func() { link(planting("ahead", "behind")(t, rig, fmt.Sprintf("%s%c", project, 'A'+i)).key("behind")) }
	}
	stale := newStaleReads(t, len(changes), func(sql string) bool { return strings.Contains(sql, "with recursive seeds(key, gate") },
		func(sql string) bool { return strings.Contains(sql, "public.owner_lock(") })
	return stale.during(t, begin(stale), changes...)
}

func rankOrderEventsOf(t *testing.T, database *store.Store, project string) [][]string {
	t.Helper()
	testserver.PublishRankOrders(t, database)
	rows, err := database.Pool.Query(t.Context(), `select payload->'rank_order'->'keys' from events
		where project_key = $1 and type = 'project.updated' and payload->'changed' ? 'rank_order' order by id`, project)
	if err != nil {
		t.Fatal(err)
	}
	orders, err := pgx.CollectRows(rows, pgx.RowTo[[]string])
	if err != nil {
		t.Fatal(err)
	}
	return orders
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestAPriorityWriteBesideANewLinkLosesNoRankRevision(t *testing.T) {
	rig := newDependencyRig(t)
	seed := planting("issue", "blocker", "unranked").then(func(roles dependencyRoles) {
		roles.waits("issue", "blocker")
		roles.set("issue root", `rank = 'M' || regexp_replace(key, '[^0-9]', '', 'g')`)
	})
	for i, write := range []struct {
		name            string
		request         func(dependencyRoles) *http.Request
		blocker, passed string
	}{
		{"an own priority with a higher board rank", requesting(http.MethodPatch, "v2", "issue", "", func(roles dependencyRoles) map[string]any {
			return map[string]any{"priority": 1, "rank": map[string]string{"before": roles.key("issue root")}}
		}), "blocker", "-1"},
		{"a create", creating("v2", func(roles dependencyRoles) map[string]any {
			return map[string]any{"needs": []string{roles.key("unranked")}, "priority": 1, "parent": roles.key("issue root")}
		}), "unranked", "-3"},
	} {
		t.Run(write.name, func(t *testing.T) {
			roles := seed(t, rig, fmt.Sprintf("RANKED%d", i))
			begin := func() *writing { return start(t, rig.Handler, write.request(roles), nil) }
			far := "FAR" + roles.project
			if answer := linkWhileItWaits(t, rig, roles.project, roles.makesWait(write.blocker), []string{far}, begin); answer.Code/100 != 2 {
				t.Fatalf("the write answered %d %s", answer.Code, answer.Body)
			}
			up, passed := far+"-4", far+write.passed
			if orders := rankOrderEventsOf(t, rig.Database, far); len(orders) != 1 || !slices.Contains(orders[0], up) || slices.Index(orders[0], up) > slices.Index(orders[0], passed) {
				t.Errorf("%s published the orders %v, want one with the issue that the write ranks up, %s, before %s", far, orders, up, passed)
			}
		})
		t.Run(write.name+" whose projects change at each attempt", func(t *testing.T) {
			roles := seed(t, rig, fmt.Sprintf("RANKED%d", i+10))
			request := repeated(t, write.request(roles))
			events := projectEvents(t, roles)
			wantConflict(t, movesEachProjectSet(t, rig, roles.project, roles.makesWait(write.blocker),
				func(stale *staleReads) *writing { return start(t, rig.Handler, request(), stale.beforeLocks) }))
			if now := projectEvents(t, roles); now != events {
				t.Errorf("the refused write left %d events, want %d", now, events)
			}
			if answer := rig.Serve(request()); answer.Code/100 != 2 || projectEvents(t, roles) == events {
				t.Errorf("the same request again answered %d %s and left %d events", answer.Code, answer.Body, projectEvents(t, roles))
			}
		})
	}
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestARankBesideComponentsWaitsForItsTreeWithNoRankLock(t *testing.T) {
	rig := newDependencyRig(t)
	roles := planting("issue", "other").then(func(roles dependencyRoles) {
		for _, role := range []string{"issue root", "issue", "other root", "other"} {
			roles.set(role, `rank = 'M' || number || '5'`)
		}
	})(t, rig, "RANKED")
	tree := holdTree(t, rig.Database, roles.key("issue root"))
	write := start(t, rig.Handler, patching("v2", "issue", map[string]any{
		"rank": map[string]string{"before": roles.key("other root")}, "components": map[string]any{"mode": "none", "reason": "It changes no component."},
	})(roles), nil)
	write.waitsBehind(t, rig.Database, tree)
	var free bool
	if err := tree.tx.QueryRow(t.Context(), `select pg_try_advisory_xact_lock(hashtext('issue-rank:' || $1))`, roles.project).Scan(&free); err != nil {
		t.Fatal(err)
	}
	if !free {
		t.Error("the write holds its project's rank lock while it waits for its issue tree")
	}
	tree.release(t)
	apitest.WantStatus(t, "the write", write.answers(t), http.StatusOK)
}
