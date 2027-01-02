//go:build testhooks

package issuelists_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const noPriority = -1

type filedWork struct {
	project, parent string
	priority        int
	advances        []string
	closed          bool
}

type listedWork struct {
	parent, source string
	priority       int
	advances       string
}

// worldOfWork is each issue as it was filed, by its key, at one time.
type worldOfWork map[string]filedWork

func (world worldOfWork) resolved(key string) (priority int, source string) {
	for at := key; at != ""; at = world[at].parent {
		if world[at].priority != noPriority {
			if at == key {
				return world[at].priority, ""
			}
			return world[at].priority, at
		}
	}
	return noPriority, ""
}

func (world worldOfWork) inherited(key string) (advances []string) {
	for at := world[key].parent; at != ""; at = world[at].parent {
		advances = append(advances, world[at].advances...)
	}
	return advances
}

func (world worldOfWork) advancing(key string) []string {
	return slices.Compact(slices.Sorted(slices.Values(slices.Concat(world[key].advances, world.inherited(key)))))
}

func (world worldOfWork) originating(key string) []string {
	return slices.DeleteFunc(slices.Clone(world[key].advances), func(id string) bool { return slices.Contains(world.inherited(key), id) })
}

// listReader is a caller of the list: who it is, how it sends a request, the projects it sees and whether it is a limited
// member, to whom no issue names a strategic priority.
type listReader struct {
	name    string
	send    func(handler http.Handler, path string) *httptest.ResponseRecorder
	sees    []string
	limited bool
}

// TestTheV1IssueListAnswersTheSameInEachStateOfRowSecurity reads the list of issues of two projects whose issues stand below
// each other, beside a request pool: with row security off, with it off and a member limited, and with it on. It asks for the
// whole list in blocks of two issues, for a page, for the list at a past time and for each filter that follows an issue's
// parents. An issue keeps what it inherits from above a parent that its reader doesn't see, and no answer names that parent.
// A limited member is told of no strategic priority, and a filter by one answers them as one that nobody made. Each answer is
// the one that the same route gives on the pool of the tables' owner, and the database role shows that the route's own
// statements ran as a request. At the end, rows are hidden from the role of requests one table after the other, and each
// leaves the list: the route reads every one of those tables in that role.
func TestTheV1IssueListAnswersTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	for name, private := range map[string]bool{"while a project is private": true, "while every project is public": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testTheV1IssueListInEachStateOfRowSecurity(t, private)
		})
	}
}

func testTheV1IssueListInEachStateOfRowSecurity(t *testing.T, private bool) {
	const (
		outsider, listed, unlisted = "erin@example.com", "carol@example.com", "dave@example.com"
		ownAgent                   = "the limited member's agent"
		first, second              = apitest.BrokerTestProject, apitest.PrivateTestProject
		harbour, reef              = "mend-the-harbour", "chart-the-reef"
		list                       = "/api/v1/issues"
	)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	setIssueStreamBlockSize(rig.Served, 2)
	for _, priority := range []string{harbour, reef} {
		apitest.RequireTaken(t, "make the priority "+priority,
			rig.AsPerson(t, http.MethodPost, "/api/v2/priorities", map[string]any{"id": priority, "title": priority}), http.StatusCreated)
	}

	present := worldOfWork{}
	issue := func(title string, filed filedWork, fields map[string]any) string {
		sent := map[string]any{}
		maps.Copy(sent, fields)
		if filed.parent != "" {
			sent["parent"] = filed.parent
		}
		if filed.priority != noPriority {
			sent["priority"] = filed.priority
		}
		if len(filed.advances) != 0 {
			sent["advances"] = filed.advances
		}
		key := rig.Issue(t, filed.project, title, sent)
		present[key] = filed
		return key
	}
	patch := func(key string, fields map[string]any) {
		apitest.RequireTaken(t, "change "+key, rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+key, fields), http.StatusOK)
	}
	root := issue("An urgent parent", filedWork{second, "", 1, []string{harbour}, false}, nil)
	between := issue("Below it, in its project", filedWork{second, root, noPriority, nil, false}, nil)
	routed := issue("Below the urgent parent", filedWork{first, root, noPriority, nil, false}, nil)
	issue("Two below the urgent parent", filedWork{first, between, noPriority, []string{reef}, false}, nil)
	issue("With its own priority below the urgent parent", filedWork{first, root, 2, []string{harbour}, false}, nil)
	top := issue("A parent in the first project", filedWork{first, "", 3, []string{reef}, false}, map[string]any{
		"components": map[string]any{"mode": "none", "reason": "It touches no component."}})
	across := issue("Below the first project", filedWork{second, top, noPriority, nil, false}, nil)
	issue("Below the first project through the second", filedWork{first, across, noPriority, nil, false}, nil)
	issue("Inherits its components", filedWork{first, top, noPriority, nil, false}, nil)
	blocked := issue("Blocked by both projects", filedWork{first, "", noPriority, nil, false}, map[string]any{
		"blocked_by": []string{root, top}, "spec": "# Spec\n\n- [x] The first task\n- [ ] The second task\n"})
	closed := issue("Finished", filedWork{first, "", noPriority, nil, true}, nil)
	patch(closed, map[string]any{"status": "done"})
	filedByAgent := apitest.CreatedIssue(t, "file an agent's issue", rig.Serve(rig.Caller.Presenting(t, http.MethodPost, "/api/v2/issues", apitest.ScopedToken,
		map[string]any{"project": first, "title": "Filed by an agent", "force": true}))).Key
	present[filedByAgent] = filedWork{first, "", noPriority, nil, false}
	parked := issue("Moved to the backlog", filedWork{first, "", noPriority, nil, false}, map[string]any{"status": "todo"})
	patch(parked, map[string]any{"status": "backlog"})
	apitest.SeedExec(t, rig.Database, "route an issue", `update issues set route = 'role:sre' where key = $1`, routed)
	pinned := []string{root, top}
	apitest.SeedExec(t, rig.Database, "pin an issue of each project", `
		insert into user_issue_state (login, issue_key, pinned)
		select login, key, true from unnest($1::text[]) login cross join unnest($2::text[]) key`,
		[]string{apitest.BrokerTestPerson, outsider, listed, unlisted}, pinned)
	if private {
		rig.MakePrivate(t)
	}
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	past := maps.Clone(present)
	patch(root, map[string]any{"priority": 0, "advances": []string{}})
	patch(root, map[string]any{"advances": []string{reef}})
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+blocked, "spec.md", "# Spec\n\n- [x] The first task\n- [x] The second task\n")
	present[root] = filedWork{second, "", 0, []string{reef}, false}

	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	person := func(name, login string, limited bool, sees ...string) listReader {
		return listReader{name, func(handler http.Handler, path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login)
		}, sees, limited}
	}
	agent := apitest.LiveNamedToken(rig.Caller.Jkt)
	agent.Person, agent.Session = unlisted, "a-limited-members-agent"
	rig.Broker.Says(ownAgent, agent)
	member := person("a member", apitest.BrokerTestPerson, false, first, second)
	elsewhere := person("a full member who isn't on the second project's list", outsider, false, first, second)
	if private {
		elsewhere.sees = []string{first}
	}
	full := []listReader{member, elsewhere}
	limited := []listReader{
		person("a limited member of the second project", listed, true, second),
		person("a limited member of the first project", unlisted, true, first),
		{ownAgent, func(handler http.Handler, path string) *httptest.ResponseRecorder {
			answer := httptest.NewRecorder()
			handler.ServeHTTP(answer, rig.Caller.Presenting(t, http.MethodGet, path, ownAgent, nil))
			return answer
		}, []string{first}, true},
	}

	onOwner := rig.Deps
	onOwner.Requests = nil
	owners := testserver.RoutesUnderViewer(t, rig.Served, testserver.DirectServer(onOwner), http.MethodGet+" "+list)

	every := func(worldOfWork, string) bool { return true }
	inProject := func(projects ...string) func(worldOfWork, string) bool {
		return func(world worldOfWork, key string) bool { return slices.Contains(projects, world[key].project) }
	}
	childrenOf := func(parent string) func(worldOfWork, string) bool {
		return func(world worldOfWork, key string) bool { return world[key].parent == parent }
	}
	ofPriority := func(priorities ...int) func(worldOfWork, string) bool {
		return func(world worldOfWork, key string) bool {
			priority, _ := world.resolved(key)
			return slices.Contains(priorities, priority)
		}
	}
	type form struct {
		query     string
		holds     func(world worldOfWork, key string) bool
		toLimited func(world worldOfWork, key string) bool
		past      bool
	}
	none := func(worldOfWork, string) bool { return false }
	stillOpen := func(world worldOfWork, key string) bool { return !world[key].closed }
	routedAlone := func(_ worldOfWork, key string) bool { return key == routed }
	strategic := func(query string, holds func(world worldOfWork, key string) bool) form {
		return form{query, holds, none, true}
	}
	forms := []form{
		{"", every, every, true},
		{"project=" + first, inProject(first), inProject(first), true},
		{"project=" + second, inProject(second), inProject(second), true},
		{"project=" + first + "&project=" + second, every, every, false},
		{"project=NOSUCH", none, none, false},
		{"order=rank", every, every, false},
		{"order=rank&project=" + first, inProject(first), inProject(first), false},
		{"order=rank&project=" + first + "&project=" + second, every, every, true},
		{"open=true", stillOpen, stillOpen, true},
		{"parent=" + root, childrenOf(root), childrenOf(root), true},
		{"parent=" + top, childrenOf(top), childrenOf(top), true},
		{"priority=0", ofPriority(0), ofPriority(0), true},
		{"priority=1&priority=3", ofPriority(1, 3), ofPriority(1, 3), true},
		{"priority=none", ofPriority(noPriority), ofPriority(noPriority), true},
		strategic("advances="+harbour, func(world worldOfWork, key string) bool { return slices.Contains(world.advancing(key), harbour) }),
		strategic("project="+first+"&advances="+reef, func(world worldOfWork, key string) bool {
			return world[key].project == first && slices.Contains(world.advancing(key), reef)
		}),
		strategic("own=true&advances="+harbour+"&advances="+reef, func(world worldOfWork, key string) bool { return len(world.originating(key)) != 0 }),
		strategic("own=true&advances="+reef, func(world worldOfWork, key string) bool { return slices.Contains(world.originating(key), reef) }),
		strategic("advances=any", func(world worldOfWork, key string) bool { return len(world.advancing(key)) != 0 }),
		strategic("own=true&advances=any", func(world worldOfWork, key string) bool { return len(world.originating(key)) != 0 }),
		{"advances=none", func(world worldOfWork, key string) bool { return len(world.advancing(key)) == 0 }, every, true},
		strategic("advances=nosuch", none),
		{"route_status=unknown", routedAlone, routedAlone, false},
		{"route_status=live", nil, nil, false},
		{"pinned=true", nil, nil, false},
	}

	shownTo := func(reader listReader, key string) string {
		if key != "" && slices.Contains(reader.sees, present[key].project) {
			return key
		}
		return ""
	}
	requireRows := func(who string, rows []displaymodel.IssueSummary, world worldOfWork, reader listReader, holds func(worldOfWork, string) bool) {
		t.Helper()
		want, got := map[string]listedWork{}, map[string]listedWork{}
		for key := range world {
			if shownTo(reader, key) == "" || !holds(world, key) {
				continue
			}
			priority, source := world.resolved(key)
			work := listedWork{shownTo(reader, world[key].parent), shownTo(reader, source), priority, strings.Join(world.advancing(key), " ")}
			if reader.limited {
				work.advances = ""
			}
			want[key] = work
		}
		for _, row := range rows {
			work := listedWork{priority: noPriority, advances: strings.Join(slices.Compact(slices.Sorted(slices.Values(advanceIDs(row.Advances)))), " ")}
			if row.ResolvedPriority != nil {
				work.priority = *row.ResolvedPriority
			}
			if row.Parent != nil {
				work.parent = *row.Parent
			}
			if row.PriorityFrom != nil {
				work.source = *row.PriorityFrom
			}
			got[row.Key] = work
			if reader.limited && row.AdvancesRevision != 0 {
				t.Errorf("%s: %s tells the revision %d of its strategic priorities", who, row.Key, row.AdvancesRevision)
			}
		}
		if len(rows) != len(got) || !maps.Equal(got, want) {
			t.Errorf("%s: %d rows that hold %+v, want %+v", who, len(rows), got, want)
		}
	}
	answerOf := func(who string, reader listReader, path string) *httptest.ResponseRecorder {
		t.Helper()
		answer := reader.send(rig.Handler, path)
		if owner := reader.send(owners, path); answer.Code != owner.Code || answer.Body.String() != owner.Body.String() {
			t.Errorf("%s: %d %s, and on the owner's pool %d %s, want one answer", who, answer.Code, answer.Body, owner.Code, owner.Body)
		}
		for key := range present {
			if shownTo(reader, key) == "" && strings.Contains(answer.Body.String(), `"`+key+`"`) {
				t.Errorf("%s: the answer names %s, which the reader doesn't see: %s", who, key, answer.Body)
			}
		}
		return answer
	}
	rowsOf := func(who string, answer *httptest.ResponseRecorder) (rows []displaymodel.IssueSummary) {
		t.Helper()
		apitest.RequireTaken(t, who, answer, http.StatusOK)
		if err := json.Unmarshal(answer.Body.Bytes(), &rows); err != nil {
			t.Fatalf("%s: %s: %v", who, answer.Body, err)
		}
		return rows
	}
	pageOf := func(who string, answer *httptest.ResponseRecorder) (page displaymodel.IssueSummaryPage) {
		t.Helper()
		apitest.RequireTaken(t, who, answer, http.StatusOK)
		if err := json.Unmarshal(answer.Body.Bytes(), &page); err != nil {
			t.Fatalf("%s: %s: %v", who, answer.Body, err)
		}
		return page
	}
	keysOf := func(rows []displaymodel.IssueSummary) []string {
		keys := make([]string, len(rows))
		for index, row := range rows {
			keys[index] = row.Key
		}
		return keys
	}
	requireForm := func(who string, reader listReader, asked form, world worldOfWork, path string) {
		t.Helper()
		holds := asked.holds
		if reader.limited {
			holds = asked.toLimited
		}
		if named, filtered := strings.CutPrefix(asked.query, "parent="); filtered && shownTo(reader, named) == "" {
			holds = none
		}
		whole := answerOf(who, reader, path)
		if holds == nil && whole.Code != http.StatusOK {
			return
		}
		rows := rowsOf(who, whole)
		if holds != nil {
			requireRows(who, rows, world, reader, holds)
		}
		page := pageOf(who+", a page", answerOf(who+", a page", reader, path+"&limit=2&offset=1"))
		if want := keysOf(rows[min(1, len(rows)):min(3, len(rows))]); page.Total != len(rows) || !slices.Equal(keysOf(page.Issues), want) {
			t.Errorf("%s: a page holds %v of %d, want %v of %d", who, keysOf(page.Issues), page.Total, want, len(rows))
		}
	}

	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, listed, "restricted", second)
		testserver.SeedMember(t, rig.Database, rig.Deps, unlisted, "restricted", first)
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		readers := full
		if state.Policies {
			readers = slices.Concat(full, limited)
		}
		state.RequireRole(t, "the list of issues", func() {
			for _, reader := range readers {
				for _, asked := range forms {
					who := "while " + state.Name + ", " + reader.name + ", at ?" + asked.query
					requireForm(who, reader, asked, present, list+"?"+asked.query)
					if asked.past {
						requireForm(who+" at the cut", reader, asked, past, testserver.WithAsOf(t, list+"?"+asked.query, cut))
					}
				}

				who := "while " + state.Name + ", " + reader.name
				pins := rowsOf(who, answerOf(who, reader, list+"?pinned=true"))
				var wantPins []string
				for _, key := range pinned {
					if shownTo(reader, key) != "" {
						wantPins = append(wantPins, key)
					}
				}
				if got := slices.Sorted(slices.Values(keysOf(pins))); !slices.Equal(got, slices.Sorted(slices.Values(wantPins))) {
					t.Errorf("%s: the pinned issues are %v, want %v", who, got, wantPins)
				}
				for _, row := range rowsOf(who, answerOf(who, reader, list+"?moved=true")) {
					if moved := row.MovedBy != nil; moved != (row.Key == parked) {
						t.Errorf("%s: %s tells who moved it: %t", who, row.Key, moved)
					}
				}
				query := url.Values{"advances": {reef}, "limit": {"2"}}
				var onPages []string
				for {
					page := pageOf(who, answerOf(who, reader, list+"?"+query.Encode()))
					onPages = append(onPages, keysOf(page.Issues)...)
					if page.NextAfter == "" {
						break
					}
					query.Set("after", page.NextAfter)
				}
				if whole := keysOf(rowsOf(who, answerOf(who, reader, list+"?advances="+reef))); !slices.Equal(onPages, whole) {
					t.Errorf("%s: the pages after one another hold %v, want %v", who, onPages, whole)
				}
			}
		})
		rows := rowsOf("an agent's issue", elsewhere.send(rig.Handler, list+"?project="+first))
		if index := slices.Index(keysOf(rows), filedByAgent); index < 0 || rows[index].CreatedBy == nil || rows[index].CreatedBy.ID != apitest.BrokerTestSession {
			t.Errorf("while %s, %s: the issue that an agent of a project they see filed doesn't name it: %+v", state.Name, elsewhere.name, rows)
		}
	})

	counted := func(holds func(displaymodel.IssueSummary) bool) func([]displaymodel.IssueSummary) int {
		return func(rows []displaymodel.IssueSummary) (held int) {
			for _, row := range rows {
				if holds(row) {
					held++
				}
			}
			return held
		}
	}
	now, before := list+"?moved=true&project="+first, testserver.WithAsOf(t, list+"?project="+first, cut)
	for _, hidden := range []struct {
		table, rows, path string
		held              func([]displaymodel.IssueSummary) int
	}{
		{"artifacts", `issue_key = '` + blocked + `'`, before, counted(func(row displaymodel.IssueSummary) bool { return row.Progress.Tasks != nil })},
		{"issue_links", `issue_key = '` + blocked + `'`, now, counted(func(row displaymodel.IssueSummary) bool { return len(row.BlockedBy) != 0 })},
		{"issue_components", `issue_key = '` + top + `'`, now, counted(func(row displaymodel.IssueSummary) bool { return row.Components.Reason != nil })},
		{"priority_members", `issue_key like '` + first + `-%'`, now, counted(func(row displaymodel.IssueSummary) bool { return len(row.Advances) != 0 })},
		{"issue_resolved", `issue_key like '` + first + `-%'`, now, counted(func(row displaymodel.IssueSummary) bool { return row.ResolvedPriority != nil })},
		{"events", `issue_key = '` + parked + `'`, now, counted(func(row displaymodel.IssueSummary) bool { return row.MovedBy != nil })},
		{"issues", `project_key = '` + first + `'`, now, counted(func(displaymodel.IssueSummary) bool { return true })},
	} {
		held := hidden.held(rowsOf("before "+hidden.table+" is hidden", member.send(rig.Handler, hidden.path)))
		storetest.HideFromRequests(t, rig.Database, hidden.table, hidden.rows)
		if after := hidden.held(rowsOf("with "+hidden.table+" hidden", member.send(rig.Handler, hidden.path))); held == 0 || after != 0 {
			t.Errorf("with the rows of %s hidden from the role of requests, %s holds %d of what it held %d of before, want none of some", hidden.table, hidden.path, after, held)
		}
	}
	for _, path := range []string{before, list + "?route_status=live&project=" + first} {
		if rows := rowsOf("with the issues hidden, "+path, member.send(rig.Handler, path)); len(rows) != 0 {
			t.Errorf("with the issues hidden from the role of requests, %s holds %d of them", path, len(rows))
		}
	}
}
