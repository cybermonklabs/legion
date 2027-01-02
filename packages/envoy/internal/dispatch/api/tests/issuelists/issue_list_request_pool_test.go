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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

// listReader is a caller of the list: who it is, how it sends a request, the projects it sees, whether it is a limited
// member, to whom no issue names a strategic priority, and whether it is a person, who can have pins.
type listReader struct {
	name            string
	send            func(handler http.Handler, path string) *httptest.ResponseRecorder
	sees            []string
	limited, person bool
}

// TestTheV1IssueListAnswersTheSameInEachStateOfRowSecurity reads the list of issues of two projects whose issues stand below
// each other, beside a request pool: with row security off, with it off and a member limited, and with it on. It asks for the
// whole list in blocks of two issues, for a page, for the list at a past time and for each filter that follows an issue's
// parents. An issue keeps what it inherits from above a parent that its reader doesn't see, and no answer names that parent.
// Up to the past time, the last event of each issue is one that each of its readers sees.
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
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules),
	})
	setIssueStreamBlockSize(rig.Served, 2)
	for _, priority := range []string{harbour, reef} {
		apitest.RequireTaken(t, "make the priority "+priority,
			rig.AsPerson(t, http.MethodPost, "/api/v2/priorities", map[string]any{"id": priority, "title": priority}), http.StatusCreated)
	}

	seedComponentModel(t, rig.Database, second)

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
	cancel := func(title, parent, foldedInto string) string {
		key := issue(title, filedWork{first, parent, noPriority, nil, true}, nil)
		patch(key, map[string]any{"status": "done"})
		apitest.SeedExec(t, rig.Database, "make the closing a cancelled one", `
			update events set payload = jsonb_set(payload, '{close}', jsonb_build_object('disposition', 'cancelled', 'folded_into', $2::text))
			where issue_key = $1 and type = 'issue.closed'`, key, foldedInto)
		return key
	}
	cancelled := []string{
		cancel("Cancelled", "", ""),
		cancel("Folded into an issue of the second project", "", root),
		cancel("Cancelled below an issue of the second project", root, ""),
	}
	finished := cancel("Cancelled at first, and finished later", "", "")
	patch(finished, map[string]any{"status": "todo"})
	patch(finished, map[string]any{"status": "done"})
	filedByAgent := apitest.CreatedIssue(t, "file an agent's issue", rig.Serve(rig.Caller.Presenting(t, http.MethodPost, "/api/v2/issues", apitest.ScopedToken,
		map[string]any{"project": first, "title": "Filed by an agent", "force": true}))).Key
	present[filedByAgent] = filedWork{first, "", noPriority, nil, false}
	equips := issue("Sets a repository and components", filedWork{second, "", noPriority, nil, false}, map[string]any{
		"components": map[string]any{"mode": "explicit", "ids": []string{"platform"}}})
	apitest.SeedExec(t, rig.Database, "name a component that the model no longer has", `
		insert into issue_component_members (issue_key, project_key, component_id) values ($1, $2, 'retired-thing')`, equips, second)
	equipped := issue("Below it, in the first project", filedWork{first, equips, noPriority, nil, false}, map[string]any{
		"spec": "# Spec\n\nIt follows " + equips + ".\n"})
	apitest.RequireTaken(t, "ask on "+equipped, rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+equipped+"/asks",
		map[string]any{"question": "What follows " + equips + "?"}), http.StatusCreated)
	patch(equipped, map[string]any{"rank": map[string]any{"before": blocked}})
	parked := []string{
		issue("Moved to the backlog", filedWork{first, "", noPriority, nil, false}, map[string]any{"status": "todo"}),
		issue("Moved to the backlog below the second project", filedWork{first, equips, noPriority, nil, false}, map[string]any{"status": "todo"}),
	}
	for _, key := range parked {
		patch(key, map[string]any{"status": "backlog"})
	}
	patch(equips, map[string]any{"repo": "example/gadgets"})
	patch(root, map[string]any{"labels": []string{"urgent"}})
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
		}, sees, limited, true}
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
		}, []string{first}, true, false},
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
	}

	shownTo := func(reader listReader, key string) string {
		if key != "" && slices.Contains(reader.sees, present[key].project) {
			return key
		}
		return ""
	}
	requireRows := func(t *testing.T, who string, rows []displaymodel.IssueSummary, world worldOfWork, reader listReader, holds func(worldOfWork, string) bool) {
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
	shownNothingElse := func(t *testing.T, who string, reader listReader, answer *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		t.Helper()
		for key := range present {
			if shownTo(reader, key) == "" && strings.Contains(answer.Body.String(), `"`+key+`"`) {
				t.Errorf("%s: the answer names %s, which the reader doesn't see: %s", who, key, answer.Body)
			}
		}
		return answer
	}
	answerOf := func(t *testing.T, who string, reader listReader, path string) *httptest.ResponseRecorder {
		t.Helper()
		answer := reader.send(rig.Handler, path)
		if owner := reader.send(owners, path); answer.Code != owner.Code || answer.Body.String() != owner.Body.String() {
			t.Errorf("%s: %d %s, and on the owner's pool %d %s, want one answer", who, answer.Code, answer.Body, owner.Code, owner.Body)
		}
		return shownNothingElse(t, who, reader, answer)
	}
	rowsOf := func(t *testing.T, who string, answer *httptest.ResponseRecorder) (rows []displaymodel.IssueSummary) {
		t.Helper()
		apitest.RequireTaken(t, who, answer, http.StatusOK)
		if err := json.Unmarshal(answer.Body.Bytes(), &rows); err != nil {
			t.Fatalf("%s: %s: %v", who, answer.Body, err)
		}
		return rows
	}
	pageOf := func(t *testing.T, who string, answer *httptest.ResponseRecorder) (page displaymodel.IssueSummaryPage) {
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
	requireForm := func(t *testing.T, who string, reader listReader, asked form, world worldOfWork, path string) {
		t.Helper()
		holds := asked.holds
		if reader.limited {
			holds = asked.toLimited
		}
		if named, filtered := strings.CutPrefix(asked.query, "parent="); filtered && shownTo(reader, named) == "" {
			holds = none
		}
		whole := answerOf(t, who, reader, path)
		if holds == nil && whole.Code != http.StatusOK {
			return
		}
		rows := rowsOf(t, who, whole)
		if holds != nil {
			requireRows(t, who, rows, world, reader, holds)
		}
		page := pageOf(t, who+", a page", shownNothingElse(t, who+", a page", reader, reader.send(rig.Handler, path+"&limit=2&offset=1")))
		if want := keysOf(rows[min(1, len(rows)):min(3, len(rows))]); page.Total != len(rows) || !slices.Equal(keysOf(page.Issues), want) {
			t.Errorf("%s: a page holds %v of %d, want %v of %d", who, keysOf(page.Issues), page.Total, want, len(rows))
		}
	}

	requireLists := func(t *testing.T, who string, reader listReader) {
		t.Helper()
		for _, asked := range forms {
			at := who + ", at ?" + asked.query
			requireForm(t, at, reader, asked, present, list+"?"+asked.query)
			if asked.past {
				requireForm(t, at+" at the cut", reader, asked, past, testserver.WithAsOf(t, list+"?"+asked.query, cut))
			}
		}
		if reader.person {
			var want []string
			for _, key := range pinned {
				if shownTo(reader, key) != "" {
					want = append(want, key)
				}
			}
			slices.Sort(want)
			if got := slices.Sorted(slices.Values(keysOf(rowsOf(t, who, answerOf(t, who, reader, list+"?pinned=true"))))); !slices.Equal(got, want) {
				t.Errorf("%s: the pinned issues are %v, want %v", who, got, want)
			}
		}
		for _, row := range rowsOf(t, who, answerOf(t, who, reader, list+"?moved=true")) {
			if moved := row.MovedBy != nil; moved != slices.Contains(parked, row.Key) {
				t.Errorf("%s: %s tells who moved it: %t", who, row.Key, moved)
			}
			if closing := row.CancelledCloseSeq != 0; closing != slices.Contains(cancelled, row.Key) {
				t.Errorf("%s: %s names a cancelled closing: %t", who, row.Key, closing)
			}
			if row.Key == equipped && (row.PrimaryArtifactID == "" || row.OpenAsks != 1 || row.RankRevision == nil || *row.RankRevision == 0) {
				t.Errorf("%s: %s lacks its document, its ask or the revision of its rank: %+v", who, row.Key, row)
			}
			set, ownRepo := row.Components, row.ResolvedRepo != nil && *row.ResolvedRepo == "example/gadgets"
			if row.Key == equips && (!ownRepo || set.Mode != "explicit" || !slices.Equal(set.IDs, []string{"platform"}) || !slices.Equal(set.Unknown, []string{"retired-thing"})) ||
				row.Key == equipped && (ownRepo || set.Mode != "inherit") {
				t.Errorf("%s: %s has the repository %v and the components %+v", who, row.Key, row.ResolvedRepo, set)
			}
		}
		query := url.Values{"advances": {reef}, "limit": {"2"}}
		var onPages []string
		for {
			page := pageOf(t, who, answerOf(t, who, reader, list+"?"+query.Encode()))
			onPages = append(onPages, keysOf(page.Issues)...)
			if page.NextAfter == "" {
				break
			}
			query.Set("after", page.NextAfter)
		}
		if whole := keysOf(rowsOf(t, who, answerOf(t, who, reader, list+"?advances="+reef))); !slices.Equal(onPages, whole) {
			t.Errorf("%s: the pages after one another hold %v, want %v", who, onPages, whole)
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
			t.Run("while "+state.Name, func(t *testing.T) {
				for _, reader := range readers {
					t.Run(reader.name, func(t *testing.T) {
						t.Parallel()
						requireLists(t, "while "+state.Name+", "+reader.name, reader)
					})
				}
			})
		})
		rows := rowsOf(t, "an agent's issue", elsewhere.send(rig.Handler, list+"?project="+first))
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
		{"events", `issue_key in ('` + strings.Join(parked, `', '`) + `')`, now, counted(func(row displaymodel.IssueSummary) bool { return row.MovedBy != nil })},
		{"issues", `project_key = '` + first + `'`, now, counted(func(displaymodel.IssueSummary) bool { return true })},
	} {
		held := hidden.held(rowsOf(t, "before "+hidden.table+" is hidden", member.send(rig.Handler, hidden.path)))
		storetest.HideFromRequests(t, rig.Database, hidden.table, hidden.rows)
		if after := hidden.held(rowsOf(t, "with "+hidden.table+" hidden", member.send(rig.Handler, hidden.path))); held == 0 || after != 0 {
			t.Errorf("with the rows of %s hidden from the role of requests, %s holds %d of what it held %d of before, want none of some", hidden.table, hidden.path, after, held)
		}
	}
	for _, path := range []string{before, list + "?route_status=live&project=" + first} {
		if rows := rowsOf(t, "with the issues hidden, "+path, member.send(rig.Handler, path)); len(rows) != 0 {
			t.Errorf("with the issues hidden from the role of requests, %s holds %d of them", path, len(rows))
		}
	}
}

// TestTheV1IssueListHoldsItsReaderToTheSnapshotOfItsRows takes a project from the caller after the server has read what the
// caller sees and before the list opens its snapshot. Each form of the list then answers by what its own snapshot holds of
// the caller: no row, no count and no parent of that project.
func TestTheV1IssueListHoldsItsReaderToTheSnapshotOfItsRows(t *testing.T) {
	t.Parallel()
	const (
		reader, limitedMember = "carol@example.com", "dave@example.com"
		kept, taken           = apitest.BrokerTestProject, apitest.PrivateTestProject
		harbour               = "mend-the-harbour"
		list                  = "/api/v1/issues"
	)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	hook := &apitest.AfterTheViewerRead{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Tracer:   hook,
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules),
	})
	apitest.RequireTaken(t, "make the priority "+harbour,
		rig.AsPerson(t, http.MethodPost, "/api/v2/priorities", map[string]any{"id": harbour, "title": harbour}), http.StatusCreated)
	parent := rig.Issue(t, taken, "Above, in the project that is taken", map[string]any{"priority": 1, "advances": []string{harbour}})
	below := rig.Issue(t, kept, "Below it", map[string]any{"parent": parent})
	beside := rig.Issue(t, kept, "Blocked by it", map[string]any{"priority": 1, "advances": []string{harbour}, "blocked_by": []string{parent}})
	apitest.SeedExec(t, rig.Database, "route the issues", `update issues set route = 'role:sre'`)
	rig.MakePrivate(t)
	name := func() { testserver.SeedMember(t, rig.Database, rig.Deps, reader, "full", taken) }
	name()
	hook.Act = func() {
		apitest.AccessWrite(t, rig.Database, "take "+taken+" from "+reader, func(tx pgx.Tx) error {
			_, _, err := access.RemovePrincipal(t.Context(), tx, rig.Deps.Events, taken, access.PrincipalPerson, reader,
				model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
			return err
		})
	}
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	testserver.AwaitBackgroundWrites(t, rig.Served)

	forms := []string{list, list + "?order=rank", list + "?priority=1", list + "?advances=" + harbour, list + "?advances=any", list + "?route_status=unknown"}
	for _, form := range slices.Clone(forms) {
		if !strings.Contains(form, "route_status") {
			forms = append(forms, testserver.WithAsOf(t, form, cut))
		}
	}
	for _, form := range slices.Clone(forms) {
		at, err := url.Parse(form)
		if err != nil {
			t.Fatal(err)
		}
		query := at.Query()
		query.Set("limit", "5")
		at.RawQuery = query.Encode()
		forms = append(forms, at.String())
	}

	type listed struct {
		keys  []string
		total int
	}
	read := func(who, form string) (listed, string) {
		t.Helper()
		answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, form, nil, reader)
		apitest.RequireTaken(t, who, answer, http.StatusOK)
		var page displaymodel.IssueSummaryPage
		if strings.Contains(form, "limit=") {
			if err := json.Unmarshal(answer.Body.Bytes(), &page); err != nil {
				t.Fatalf("%s: %s: %v", who, answer.Body, err)
			}
		} else if err := json.Unmarshal(answer.Body.Bytes(), &page.Issues); err != nil {
			t.Fatalf("%s: %s: %v", who, answer.Body, err)
		} else {
			page.Total = len(page.Issues)
		}
		keys := make([]string, len(page.Issues))
		for index, issue := range page.Issues {
			keys[index] = issue.Key
		}
		slices.Sort(keys)
		return listed{keys, page.Total}, answer.Body.String()
	}
	every, remaining := slices.Sorted(slices.Values([]string{parent, below, beside})), slices.Sorted(slices.Values([]string{below, beside}))
	limit := func() { testserver.SeedMember(t, rig.Database, rig.Deps, limitedMember, "restricted", kept) }
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		state.RequireRole(t, "the list of issues", func() {
			for _, form := range forms {
				who := "while " + state.Name + ", " + form
				if before, body := read(who+", before", form); !slices.Equal(before.keys, every) || before.total != len(every) {
					t.Errorf("%s: before the project is taken the list holds %v of %d, want %v: %s", who, before.keys, before.total, every, body)
				}
				hook.Ran.Store(false)
				hook.Armed.Store(true)
				after, body := read(who, form)
				if !hook.Ran.Load() {
					t.Fatalf("%s: nothing was taken from the caller", who)
				}
				if !slices.Equal(after.keys, remaining) || after.total != len(remaining) || strings.Contains(body, `"`+parent+`"`) {
					t.Errorf("%s: with the project taken before the list's snapshot the list holds %v of %d, want %v, and no name of %s: %s",
						who, after.keys, after.total, remaining, parent, body)
				}
				name()
			}
		})
	})
}
