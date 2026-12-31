//go:build testhooks

package dependencies_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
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

func (roles dependencyRoles) waitedOn(role string) func(far string) {
	return func(far string) { linking(roles.t, roles.rig.Database)(far, roles.key(role)) }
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

func movesEachProjectSet(t *testing.T, rig *dependencyRig, project string, link func(far string), begin func() *writing) *httptest.ResponseRecorder {
	t.Helper()
	return linkWhileItWaits(t, rig, project, link, []string{project + "A", project + "B"}, begin)
}

func rankOrderEventsOf(t *testing.T, database *store.Store, project string) [][]string {
	t.Helper()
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
		name    string
		request func(dependencyRoles) *http.Request
		link    func(dependencyRoles) func(far string)
		ranked  func(roles dependencyRoles, far string) (project, up, down string)
		retries bool
	}{
		{"an own priority with a higher board rank", requesting(http.MethodPatch, "v2", "issue", "", func(roles dependencyRoles) map[string]any {
			return map[string]any{"priority": 1, "rank": map[string]string{"before": roles.key("issue root")}}
		}), func(roles dependencyRoles) func(string) { return roles.makesWait("blocker") }, func(_ dependencyRoles, far string) (string, string, string) {
			return far, far + "-4", far + "-1"
		}, true},
		{"an own priority", requesting(http.MethodPatch, "v2", "issue", "", func(dependencyRoles) map[string]any {
			return map[string]any{"priority": 1}
		}), func(roles dependencyRoles) func(string) { return roles.makesWait("blocker") }, nil, false},
		{"a create", creating("v2", func(roles dependencyRoles) map[string]any {
			return map[string]any{"needs": []string{roles.key("unranked")}, "priority": 1, "parent": roles.key("issue root")}
		}), func(roles dependencyRoles) func(string) { return roles.waitedOn("unranked") }, func(roles dependencyRoles, _ string) (string, string, string) {
			return roles.project, roles.key("unranked"), roles.key("unranked root")
		}, false},
	} {
		wantRankedOnce := func(t *testing.T, roles dependencyRoles, far string) {
			t.Helper()
			project, up, down := write.ranked(roles, far)
			orders := rankOrderEventsOf(t, rig.Database, project)
			if len(orders) != 1 || !slices.Contains(orders[0], up) || slices.Index(orders[0], up) > slices.Index(orders[0], down) {
				t.Errorf("%s published the orders %v, want one with the issue that the write ranks up, %s, before %s", project, orders, up, down)
			}
		}
		t.Run(write.name, func(t *testing.T) {
			roles := seed(t, rig, fmt.Sprintf("RANKED%d", i))
			begin := func() *writing { return start(t, rig.Handler, write.request(roles), nil) }
			far := "FAR" + roles.project
			answer := linkWhileItWaits(t, rig, roles.project, write.link(roles), []string{far}, begin)
			if answer.Code/100 != 2 {
				t.Fatalf("the write answered %d %s", answer.Code, answer.Body)
			}
			if write.ranked == nil {
				if orders := rankOrderEventsOf(t, rig.Database, far); len(orders) != 0 {
					t.Errorf("%s published the orders %v, want none: a priority orders no project", far, orders)
				}
				return
			}
			wantRankedOnce(t, roles, far)
		})
		t.Run(write.name+" whose projects change at each attempt", func(t *testing.T) {
			roles := seed(t, rig, fmt.Sprintf("RANKED%d", i+10))
			request := repeated(t, write.request(roles))
			events := projectEvents(t, roles)
			before := eventsOf(t, rig.Database, roles.key("issue"))
			answer := movesEachProjectSet(t, rig, roles.project, write.link(roles),
				func() *writing { return start(t, rig.Handler, request(), nil) })
			if write.retries {
				apitest.WantStatus(t, "the write", answer, http.StatusOK)
				wantRankedOnce(t, roles, roles.project+"A")
				wantRankedOnce(t, roles, roles.project+"B")
				if now := eventsOf(t, rig.Database, roles.key("issue")); now != before+1 {
					t.Errorf("the write that started over left %d events of its issue, want 1", now-before)
				}
				return
			}
			wantConflict(t, answer)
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
