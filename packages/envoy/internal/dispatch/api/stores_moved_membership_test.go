package api

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/storesmove"
	"github.com/sjawhar/envoy/internal/logtest"
)

// membershipDatabase is one of the two moved databases
// TestPriorityMembersAfterTheBootStepMatchTheMembersBeforeIt drives: what it is, its handler and
// its store.
type membershipDatabase struct {
	what     string
	handler  http.Handler
	database *store.Store
}

// membershipWrite sends one request of the sequence to db through its route, and fails t, naming
// the database and the step, unless the route answers want.
func membershipWrite(t *testing.T, db membershipDatabase, step, method, target string, body map[string]any, want int) *httptest.ResponseRecorder {
	t.Helper()
	response := dispatchRequest(t, db.handler, method, target, body, "alice")
	if response.Code != want {
		t.Fatalf("%s: %s (%s %s): status=%d body=%s, want %d", db.what, step, method, target, response.Code, response.Body.String(), want)
	}
	return response
}

// priorityMembersRows reads priority_members of db as its (priority_id, issue_key, own, inherited),
// one row a line, in byte order.
func priorityMembersRows(t *testing.T, db membershipDatabase) []string {
	t.Helper()
	rows, err := db.database.Pool.Query(context.Background(), `
		select priority_id, issue_key, own, inherited from priority_members
		order by priority_id collate "C", issue_key collate "C"`)
	if err != nil {
		t.Fatalf("%s: read priority_members: %v", db.what, err)
	}
	defer rows.Close()
	var read []string
	for rows.Next() {
		var priority, issue string
		var own, inherited bool
		if err := rows.Scan(&priority, &issue, &own, &inherited); err != nil {
			t.Fatalf("%s: read priority_members: %v", db.what, err)
		}
		read = append(read, memberRow(priority, issue, own, inherited))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: read priority_members: %v", db.what, err)
	}
	return read
}

// memberRow writes one row of priority_members as priorityMembersRows reads it.
func memberRow(priority, issue string, own, inherited bool) string {
	return priority + " " + issue + " own=" + strconv.FormatBool(own) + " inherited=" + strconv.FormatBool(inherited)
}

// advancesReadKeys is the keys GET /api/v1/issues?advances=<priority> answers on db, sorted.
func advancesReadKeys(t *testing.T, db membershipDatabase, step, priority string) []string {
	t.Helper()
	response := membershipWrite(t, db, step+", the advances read", http.MethodGet, "/api/v1/issues?advances="+priority, nil, http.StatusOK)
	var keys []string
	for _, row := range decodeBody[[]model.IssueSummary](t, response) {
		keys = append(keys, row.Key)
	}
	slices.Sort(keys)
	return keys
}

// TestPriorityMembersAfterTheBootStepMatchTheMembersBeforeIt holds the membership of a priority
// to the same rows whether or not the boot step has retired the four names the move kept for the
// release before (startup.StoresMovedRetirement; dispatch://INFRA-1098/comment/d37a304f-1a04-46a4-9319-ea3c672323ed):
// a function the triggers of priority_members run that still read priority_tuples would fail once
// the view is gone. Two databases the boot's move swapped (storesmove.Move) take one sequence
// through the routes, the database whose views stand first at each step and then the database
// whose boot step dropped them (startup.Retire, at a boot that created it from empty):
//   - a priority P, and issues A and B of one project (POST /api/v1/priorities, POST /api/v1/issues);
//   - A advances P (PATCH /api/v1/issues/{key} with advances, writeIssueAdvances, which states the
//     relation through prioritystore.Advance into the graph store);
//   - C is created with parent A (POST /api/v1/issues with parent);
//   - C's parent changes to B, which advances nothing (PATCH /api/v1/issues/{key} with parent);
//   - C advances P itself.
//
// After each step neither database answers an error, priority_members holds the same rows on both,
// as (priority_id, issue_key, own, inherited), and the rows the step leaves: A own once A advances
// P, C inherited once C is created under A, C no member once it moves under B, and C own once it
// advances P; and the advances read (GET /api/v1/issues?advances=P) answers the same keys on both,
// the members' keys.
func TestPriorityMembersAfterTheBootStepMatchTheMembersBeforeIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	retired := storetest.Open(t)
	if result, err := storesmove.Move(ctx, retired.Pool.Config().ConnString(), storesmove.Options{}); err != nil || !result.Moved {
		t.Fatalf("move the stores: moved=%v, %v; want them moved", result != nil && result.Moved, err)
	}
	var logged logtest.Buffer
	startup.Retire(ctx, retired.Pool, "e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0", true, slog.New(slog.NewTextHandler(&logged, nil)),
		[]startup.Retirement{startup.StoresMovedRetirement})
	t.Logf("the boot step logged:\n%s", logged.String())
	retiredHandler, _, _ := newTestServer(t, testServerOptions{store: retired})
	kept := storetest.Open(t)
	keptHandler, _, _ := newTestServer(t, testServerOptions{store: kept})
	databases := []membershipDatabase{
		{what: "the database whose views stand", handler: keptHandler, database: kept},
		{what: "the database the boot step retired", handler: retiredHandler, database: retired},
	}
	// The views of the database whose boot step has not run stand; whether the other database's
	// stand is the boot step's to answer (startup's TestTheBootStepDropsTheMovedStoresObjectsOnlyAfterStoresMoved),
	// and is logged here, so a step that kept a view reads in this test's log.
	for _, db := range databases {
		var view *string
		if err := db.database.Pool.QueryRow(ctx, `select to_regclass('priority_tuples')::text`).Scan(&view); err != nil {
			t.Fatalf("%s: read whether priority_tuples stands: %v", db.what, err)
		}
		resolves := "no relation"
		if view != nil {
			resolves = *view
		}
		t.Logf("%s: the name priority_tuples resolves to %s", db.what, resolves)
		if db.database == kept && view == nil {
			t.Fatalf("%s: the view priority_tuples does not stand, want it standing until a boot step retires it", db.what)
		}
	}

	const priority = "membership-goal"
	keys := map[string]map[string]string{}
	created := func(db membershipDatabase, step string, body map[string]any) string {
		response := membershipWrite(t, db, step, http.MethodPost, "/api/v1/issues", body, http.StatusCreated)
		return decodeBody[model.Issue](t, response).Key
	}
	for _, db := range databases {
		createTestProject(t, db.handler, "MEMB")
		membershipWrite(t, db, "create the priority P", http.MethodPost, "/api/v1/priorities",
			map[string]any{"id": priority, "title": "Membership goal"}, http.StatusCreated)
		keys[db.what] = map[string]string{
			"A": created(db, "create A", map[string]any{"project": "MEMB", "title": "A", "force": true}),
			"B": created(db, "create B", map[string]any{"project": "MEMB", "title": "B", "force": true}),
		}
	}
	// A key is the project's next number, so each database names A and B alike, and the rows of
	// the two compare as they stand.
	a, b := keys[databases[0].what]["A"], keys[databases[0].what]["B"]
	if other := keys[databases[1].what]; other["A"] != a || other["B"] != b {
		t.Fatalf("the two databases name A and B %v and %v, want the same keys", keys[databases[0].what], other)
	}
	var c string

	steps := []struct {
		name    string
		write   func(db membershipDatabase)
		members func() []string
		read    func() []string
	}{
		{
			name: "A advances P",
			write: func(db membershipDatabase) {
				membershipWrite(t, db, "A advances P", http.MethodPatch, "/api/v1/issues/"+a, map[string]any{"advances": []string{priority}}, http.StatusOK)
			},
			members: func() []string { return []string{memberRow(priority, a, true, false)} },
			read:    func() []string { return []string{a} },
		},
		{
			name: "C is created with parent A",
			write: func(db membershipDatabase) {
				key := created(db, "C is created with parent A", map[string]any{"project": "MEMB", "title": "C", "force": true, "parent": a})
				if c != "" && key != c {
					t.Fatalf("%s names C %s, the other database %s, want the same key", db.what, key, c)
				}
				c = key
			},
			members: func() []string {
				return []string{memberRow(priority, a, true, false), memberRow(priority, c, false, true)}
			},
			read: func() []string { return []string{a, c} },
		},
		{
			name: "C's parent changes to B",
			write: func(db membershipDatabase) {
				membershipWrite(t, db, "C's parent changes to B", http.MethodPatch, "/api/v1/issues/"+c, map[string]any{"parent": b}, http.StatusOK)
			},
			members: func() []string { return []string{memberRow(priority, a, true, false)} },
			read:    func() []string { return []string{a} },
		},
		{
			name: "C advances P",
			write: func(db membershipDatabase) {
				membershipWrite(t, db, "C advances P", http.MethodPatch, "/api/v1/issues/"+c, map[string]any{"advances": []string{priority}}, http.StatusOK)
			},
			members: func() []string {
				return []string{memberRow(priority, a, true, false), memberRow(priority, c, true, false)}
			},
			read: func() []string { return []string{a, c} },
		},
	}
	for _, step := range steps {
		members, reads := map[string][]string{}, map[string][]string{}
		for _, db := range databases {
			step.write(db)
			members[db.what] = priorityMembersRows(t, db)
			reads[db.what] = advancesReadKeys(t, db, step.name, priority)
			t.Logf("%s, after %s: priority_members %q, the advances read %v", db.what, step.name, members[db.what], reads[db.what])
		}
		wantMembers, wantRead := step.members(), step.read()
		slices.Sort(wantMembers)
		slices.Sort(wantRead)
		standing, dropped := databases[0].what, databases[1].what
		if !slices.Equal(members[standing], members[dropped]) {
			t.Errorf("after %s, priority_members holds %q on %s and %q on %s, want the same rows", step.name, members[standing], standing, members[dropped], dropped)
		}
		if !slices.Equal(reads[standing], reads[dropped]) {
			t.Errorf("after %s, the advances read answers %v on %s and %v on %s, want the same keys", step.name, reads[standing], standing, reads[dropped], dropped)
		}
		for _, db := range databases {
			if !slices.Equal(members[db.what], wantMembers) {
				t.Errorf("%s: after %s, priority_members holds %q, want %q", db.what, step.name, members[db.what], wantMembers)
			}
			if !slices.Equal(reads[db.what], wantRead) {
				t.Errorf("%s: after %s, the advances read answers %v, want %v", db.what, step.name, reads[db.what], wantRead)
			}
		}
	}
}
