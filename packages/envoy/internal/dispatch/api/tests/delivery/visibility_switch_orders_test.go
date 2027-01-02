//go:build testhooks

package delivery_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	switchedProject = "SWH"
	waitingProject  = "WTG"
	unlinkedProject = "APT"
)

var switchLinks = []struct{ project, name, linkSwitchedToOther string }{
	{waitingProject, "its issue waits on one of the switched project",
		`insert into issue_links (issue_key, kind, target_key) values ($2, 'blocked_by', $1)`},
	{"BLK", "its issue blocks one of the switched project",
		`insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`},
	{"CHD", "its issue is under one of the switched project", `update issues set parent_key = $1 where key = $2`},
	{"PRT", "its issue has a child in the switched project", `update issues set parent_key = $2 where key = $1`},
}

type visibilitySwitchRig struct {
	handler  http.Handler
	database *store.Store
	deps     core.Deps
	served   *api.ServerForTest
	switched []string
	linked   map[string]string
}

func newVisibilitySwitchRig(t *testing.T) *visibilitySwitchRig {
	t.Helper()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	rig := &visibilitySwitchRig{handler: handler, database: database, deps: deps, served: served, linked: map[string]string{},
		switched: apitest.RankOrderIssues(t, handler, database, switchedProject, "m", "n", "o", "p")}
	apitest.RankOrderIssues(t, handler, database, unlinkedProject, "m")
	for _, link := range switchLinks {
		rig.linked[link.project] = apitest.RankOrderIssues(t, handler, database, link.project, "m")[0]
	}
	apitest.SeedExec(t, database, "each issue to do", `update issues set status = 'todo'`)
	rig.publish(t)
	return rig
}

func (rig *visibilitySwitchRig) link(t *testing.T, tx pgx.Tx) {
	t.Helper()
	for i, link := range switchLinks {
		if _, err := tx.Exec(t.Context(), link.linkSwitchedToOther, rig.switched[i], rig.linked[link.project]); err != nil {
			t.Fatalf("link %s so that %s: %v", link.project, link.name, err)
		}
	}
}

func (rig *visibilitySwitchRig) linkAll(t *testing.T) {
	t.Helper()
	tx := rig.open(t)
	defer tx.Rollback(context.WithoutCancel(t.Context()))
	rig.link(t, tx)
	rig.commit(t, tx)
	rig.publish(t)
}

func (rig *visibilitySwitchRig) open(t *testing.T) pgx.Tx {
	t.Helper()
	tx, err := rig.database.Pool.Begin(store.WithSystemWork(t.Context()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `set local lock_timeout = '5s'`); err != nil {
		t.Fatal(err)
	}
	return tx
}

func (rig *visibilitySwitchRig) commit(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func (rig *visibilitySwitchRig) hide(t *testing.T, tx pgx.Tx, project string) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), `update projects set visibility = 'private' where key = $1`, project); err != nil {
		t.Fatalf("make %s private: %v", project, err)
	}
}

func (rig *visibilitySwitchRig) publish(t *testing.T) {
	t.Helper()
	if err := api.ServerPublishRankOrdersForTest(rig.served, t.Context()); err != nil {
		t.Fatalf("publish what the wakes ask for: %v", err)
	}
	var left int
	if err := rig.database.Pool.QueryRow(store.WithSystemWork(t.Context()),
		`select count(*) from delivery_rank_order_wakes`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("the publisher of the orders left %d wakes", left)
	}
}

type toldOrder struct {
	Revision int64
	Ordered  bool
	Notify   bool
	Said     string
}

func (rig *visibilitySwitchRig) told(t *testing.T, project string) []toldOrder {
	t.Helper()
	rows, err := rig.database.Pool.Query(store.WithSystemWork(t.Context()), `
		select (payload->>'rank_revision')::bigint, coalesce(jsonb_typeof(payload->'rank_order') = 'object', false), notify,
			actor::text || payload::text
		from events where project_key = $1 and type = 'project.updated' and payload->'changed' = '["rank_order"]'::jsonb
		order by seq`, project)
	if err != nil {
		t.Fatalf("read what %s was told of its order: %v", project, err)
	}
	told, err := pgx.CollectRows(rows, pgx.RowToStructByPos[toldOrder])
	if err != nil {
		t.Fatalf("read what %s was told of its order: %v", project, err)
	}
	return told
}

func (rig *visibilitySwitchRig) revision(t *testing.T, project string) int64 {
	t.Helper()
	var revision int64
	if err := rig.database.Pool.QueryRow(store.WithSystemWork(t.Context()), `select coalesce(
		(select revision from delivery_rank_project_revisions where project_key = $1), 0)`, project).Scan(&revision); err != nil {
		t.Fatalf("read the revision of %s: %v", project, err)
	}
	return revision
}

type orderCount struct {
	told     int
	revision int64
}

func (rig *visibilitySwitchRig) counted(t *testing.T, projects ...string) map[string]orderCount {
	t.Helper()
	counted := make(map[string]orderCount, len(projects))
	for _, project := range projects {
		counted[project] = orderCount{told: len(rig.told(t, project)), revision: rig.revision(t, project)}
	}
	return counted
}

func linkedProjects() []string {
	var projects []string
	for _, link := range switchLinks {
		projects = append(projects, link.project)
	}
	return projects
}

func (rig *visibilitySwitchRig) requireToldOnce(t *testing.T, what, project string, before orderCount) {
	t.Helper()
	told := rig.told(t, project)
	if len(told) != before.told+1 {
		t.Errorf("after %s, %s was told of its order %d times, want once", what, project, len(told)-before.told)
		return
	}
	newest := told[len(told)-1]
	if newest.Revision <= before.revision || newest.Revision != rig.revision(t, project) {
		t.Errorf("after %s, %s was told revision %d after %d, want its new one", what, project, newest.Revision, before.revision)
	}
	if newest.Notify || newest.Ordered {
		t.Errorf("after %s, %s was told %+v, want a quiet event with no order", what, project, newest)
	}
	if strings.Contains(newest.Said, switchedProject) {
		t.Errorf("after %s, %s was told of the switched project: %s", what, project, newest.Said)
	}
}

func (rig *visibilitySwitchRig) requireNotTold(t *testing.T, what string, before map[string]orderCount) {
	t.Helper()
	for project, count := range before {
		if got := rig.counted(t, project)[project]; got != count {
			t.Errorf("%s moved %s from %+v to %+v, want it untouched", what, project, count, got)
		}
	}
}

func TestASwitchOfAProjectsVisibilityTellsEachLinkedProject(t *testing.T) {
	t.Parallel()
	rig := newVisibilitySwitchRig(t)
	rig.linkAll(t)
	for _, step := range []struct {
		what  string
		write func()
	}{
		{"the switch to private", func() { testserver.MakeProjectPrivateFor(t, rig.database, rig.deps, switchedProject, "alice") }},
		{"the switch to public", func() {
			apitest.AccessWrite(t, rig.database, "make "+switchedProject+" public", func(tx pgx.Tx) error {
				_, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, switchedProject, model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
				return err
			})
		}},
	} {
		before, unlinked := rig.counted(t, linkedProjects()...), rig.counted(t, unlinkedProject)
		step.write()
		rig.publish(t)
		for _, link := range switchLinks {
			rig.requireToldOnce(t, step.what+", where "+link.name, link.project, before[link.project])
		}
		rig.requireNotTold(t, step.what, unlinked)
	}
}

func TestAProjectWhoseRereadIsBeingTakenIsOwedAnotherByASwitch(t *testing.T) {
	t.Parallel()
	rig := newVisibilitySwitchRig(t)
	rig.linkAll(t)
	apitest.SeedExec(t, rig.database, "owe "+waitingProject+" a reread", `insert into delivery_rank_order_wakes (writer, project_key) values (0, $1)`, waitingProject)
	before := rig.counted(t, linkedProjects()...)
	taking := rig.open(t)
	defer taking.Rollback(context.WithoutCancel(t.Context()))
	if _, err := taking.Exec(t.Context(), `delete from delivery_rank_order_wakes where writer = 0 and project_key = $1`, waitingProject); err != nil {
		t.Fatalf("take the reread of %s: %v", waitingProject, err)
	}
	switching := rig.open(t)
	defer switching.Rollback(context.WithoutCancel(t.Context()))
	rig.hide(t, switching, switchedProject)
	rig.commit(t, switching)
	wake := runPublisher(t, rig.served)
	wake <- struct{}{}
	apitest.WaitForDatabaseLocks(t, taking, 2)
	rig.commit(t, taking)
	testwait.Until(t, "the publisher to take each wake", func() (int, bool) {
		var left int
		if err := rig.database.Pool.QueryRow(store.WithSystemWork(t.Context()), `select count(*) from delivery_rank_order_wakes`).Scan(&left); err != nil {
			t.Fatal(err)
		}
		return left, left == 0
	})
	for _, link := range switchLinks {
		rig.requireToldOnce(t, "the switch beside a reread, where "+link.name, link.project, before[link.project])
	}
}

func TestASwitchAndAMoveOfTheOrderAreToldApart(t *testing.T) {
	t.Parallel()
	rig := newVisibilitySwitchRig(t)
	rig.linkAll(t)
	before := len(rig.told(t, waitingProject))
	apitest.SeedExec(t, rig.database, "the first order of "+waitingProject+" to publish", `insert into delivery_rank_order_wakes (project_key) values ($1)`, waitingProject)
	switching := rig.open(t)
	defer switching.Rollback(context.WithoutCancel(t.Context()))
	rig.hide(t, switching, switchedProject)
	rig.commit(t, switching)
	rig.publish(t)
	if told := rig.told(t, waitingProject)[before:]; len(told) != 2 || told[0].Ordered || !told[1].Ordered {
		t.Fatalf("%s was told %+v, want an event with no order for the switch and then one with its first order", waitingProject, told)
	}
}

func TestOrdinaryWorkOfAProjectTellsNoProjectThatOnlyAParentLinksToIt(t *testing.T) {
	t.Parallel()
	rig := newVisibilitySwitchRig(t)
	apitest.EnablePlannedBlockerDelivery(t, rig.database)
	waiting, worked := rig.switched[0], rig.switched[2:]
	for _, issue := range worked {
		apitest.SeedExec(t, rig.database, waiting+" waits on "+issue,
			`insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, waiting, issue)
	}
	rig.linkAll(t)
	others := rig.counted(t, "CHD", "PRT", unlinkedProject)
	own := rig.revision(t, switchedProject)
	for _, issue := range worked {
		apitest.SeedExec(t, rig.database, "a delivery input of "+issue,
			`insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, 'default/work', 'work')`, issue)
		apitest.PatchRankOrderIssue(t, rig.handler, issue, map[string]any{"status": "in_progress"})
		apitest.PatchRankOrderIssue(t, rig.handler, issue, map[string]any{"title": "Retitled " + issue})
	}
	rig.publish(t)
	if got := rig.revision(t, switchedProject); got <= own {
		t.Fatalf("the work left %s at revision %d, want it past %d", switchedProject, got, own)
	}
	rig.requireNotTold(t, "ordinary work of "+switchedProject, others)
}

func TestALinkThatCommitsDuringASwitchIsNotMissed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, rig *visibilitySwitchRig, linking, switching pgx.Tx)
	}{
		{"the link is open across the switch", func(t *testing.T, rig *visibilitySwitchRig, linking, switching pgx.Tx) {
			rig.link(t, linking)
			rig.hide(t, switching, switchedProject)
			rig.commit(t, switching)
			rig.commit(t, linking)
		}},
		{"the link commits before the switch does", func(t *testing.T, rig *visibilitySwitchRig, linking, switching pgx.Tx) {
			rig.hide(t, switching, switchedProject)
			rig.link(t, linking)
			rig.commit(t, linking)
			rig.commit(t, switching)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newVisibilitySwitchRig(t)
			before := rig.counted(t, linkedProjects()...)
			linking := rig.open(t)
			defer linking.Rollback(context.WithoutCancel(t.Context()))
			switching := rig.open(t)
			defer switching.Rollback(context.WithoutCancel(t.Context()))
			tc.run(t, rig, linking, switching)
			rig.publish(t)
			for _, link := range switchLinks {
				rig.requireToldOnce(t, "the switch, where "+link.name, link.project, before[link.project])
			}
		})
	}
}

func TestTwoSwitchesOfLinkedProjectsAtOnceBothCommit(t *testing.T) {
	t.Parallel()
	rig := newVisibilitySwitchRig(t)
	rig.linkAll(t)
	projects := slices.Concat([]string{switchedProject}, linkedProjects())
	before := rig.counted(t, projects...)
	first := rig.open(t)
	defer first.Rollback(context.WithoutCancel(t.Context()))
	second := rig.open(t)
	defer second.Rollback(context.WithoutCancel(t.Context()))
	rig.hide(t, first, switchedProject)
	rig.hide(t, second, waitingProject)
	rig.commit(t, second)
	rig.commit(t, first)
	rig.publish(t)
	for _, project := range projects {
		if got := rig.counted(t, project)[project]; got.told != before[project].told+1 || got.revision <= before[project].revision {
			t.Errorf("after both switches %s is at %+v, want it told once more than %+v, of a later revision", project, got, before[project])
		}
	}
}
