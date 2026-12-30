//go:build testhooks

package issues_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
)

func TestPriorityNodeReadCarriesItsStoredProtection(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	priority := apitest.CreateTestPriority(t, rig.Handler, map[string]any{
		"id": "stored-protection", "title": "Protection travels with these words", "owner": apitest.BrokerTestPerson,
	}, apitest.BrokerTestPerson)
	seedProtection := func(project, owner *string, parties []string) {
		t.Helper()
		if err := pgx.BeginFunc(t.Context(), rig.Database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `alter table priority_nodes disable trigger zz_row_security_stamp`); err != nil {
				return err
			}
			if _, err := tx.Exec(t.Context(), `
				update priority_nodes set project_key = $2, owner = $3, parties = $4
				where kind = 'priority' and id = $1`, priority.ID, project, owner, parties); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), `alter table priority_nodes enable trigger zz_row_security_stamp`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	seedProtection(new(apitest.BrokerTestProject), nil, nil)
	nodes, err := prioritystore.List(t.Context(), rig.Database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(nodes, func(node prioritystore.Node) bool { return node.ID == priority.ID })
	if at < 0 || nodes[at].Project == nil || *nodes[at].Project != apitest.BrokerTestProject || nodes[at].Owner != nil {
		t.Fatalf("priority words lost their stored project protection: %+v", nodes)
	}
	seedProtection(nil, new("deployment"), []string{"person:alice"})
	node, found, err := prioritystore.Read(t.Context(), rig.Database.Pool, priority.ID)
	if err != nil || !found {
		t.Fatalf("read owner priority: found=%t err=%v", found, err)
	}
	if node.Project != nil || node.Owner == nil || *node.Owner != "deployment" || !slices.Equal(node.Parties, []string{"person:alice"}) {
		t.Errorf("priority words lost stored owner protection: %+v", node)
	}
}

func TestPriorityReadsCountOnlyVisibleMembers(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, limitedPriorityMember, "restricted", apitest.BrokerTestProject)
	priority := apitest.CreateTestPriority(t, rig.Handler, map[string]any{
		"id": "visible-members", "title": "Visible members", "owner": apitest.BrokerTestPerson,
	}, apitest.BrokerTestPerson)
	file := func(project, title, status string, fields map[string]any) string {
		t.Helper()
		key := rig.Issue(t, project, title, fields)
		apitest.RequireTaken(t, "set "+title+" status", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": status}), http.StatusOK)
		return key
	}
	public := file(apitest.BrokerTestProject, "Public member", "todo", map[string]any{"advances": []string{priority.ID}})
	hidden := file(apitest.PrivateTestProject, "Hidden member", "testing", map[string]any{"advances": []string{priority.ID}})
	inherited := file(apitest.BrokerTestProject, "Visible inherited member", "needs_review", map[string]any{"parent": hidden})
	parked := file(apitest.BrokerTestProject, "Visible parked member", "backlog", map[string]any{"advances": []string{priority.ID}})
	hiddenParked := file(apitest.PrivateTestProject, "Hidden parked member", "backlog", map[string]any{"advances": []string{priority.ID}})
	hiddenClosed := file(apitest.PrivateTestProject, "Hidden closed member", "done", map[string]any{"advances": []string{priority.ID}})
	unplaced := file(apitest.BrokerTestProject, "Visible unplaced work", "in_progress", nil)
	hiddenUnplaced := file(apitest.PrivateTestProject, "Hidden unplaced work", "in_progress", nil)
	for _, key := range []string{public, hidden, inherited} {
		apitest.RequireTaken(t, "claim the member", rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{}), http.StatusOK)
		response := apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
			"question": "Is this member ready?", "actor": map[string]any{"kind": "session", "id": "visible-members-author"},
		})
		apitest.RequireTaken(t, "ask about the member", response, http.StatusCreated)
	}
	rig.MakePrivate(t)
	unprotected := testserver.NewRLSServer(t, rig.Database, false, testserver.TestServerOptions{})
	workOf := func(statuses map[string]int, claimed, asks, closed int) model.PriorityWork {
		work := model.PriorityWork{ByStatus: api.ZeroPriorityStatusCountsForTest(), Claimed: claimed, OpenAsks: asks, ClosedLast7Days: closed}
		maps.Copy(work.ByStatus, statuses)
		return work
	}
	type counted struct {
		work             []model.PriorityWork
		unplaced, parked int
	}
	type members struct {
		work  model.PriorityWork
		total int
	}
	everyStatus := map[string]int{"todo": 1, "testing": 1, "needs_review": 1, "backlog": 2}
	every := workOf(everyStatus, 3, 3, 1)
	everything := counted{[]model.PriorityWork{every}, 2, 2}
	visible, none := workOf(map[string]int{"todo": 1, "needs_review": 1, "backlog": 1}, 2, 2, 0), workOf(nil, 0, 0, 0)
	readers := []struct {
		login  string
		page   counted
		v1, v2 members
	}{
		{apitest.UnlistedPerson, counted{[]model.PriorityWork{visible}, 1, 1}, members{visible, 3},
			members{workOf(map[string]int{"todo": 1, "backlog": 1}, 1, 1, 0), 2}},
		{limitedPriorityMember, counted{nil, 2, 0}, members{none, 0}, members{none, 0}},
		{apitest.BrokerTestPerson, everything, members{every, 6}, members{every, 6}},
	}
	get := func(t *testing.T, handler http.Handler, path, login string) *httptest.ResponseRecorder {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login)
		apitest.RequireTaken(t, login+" reads "+path, response, http.StatusOK)
		return response
	}
	protected := func(t *testing.T, path, login string) *httptest.ResponseRecorder {
		t.Helper()
		response := get(t, rig.Handler, path, login)
		if login != apitest.BrokerTestPerson && strings.Contains(response.Body.String(), apitest.PrivateTestProject) {
			t.Errorf("%s names the hidden project or an issue of it to %s: %s", path, login, response.Body)
		}
		return response
	}
	read := func(t *testing.T, response *httptest.ResponseRecorder) counted {
		t.Helper()
		type fault struct {
			Count int `json:"count"`
		}
		body := apitest.DecodeBody[struct {
			Priorities []displaymodel.PriorityRow `json:"priorities"`
			Items      []displaymodel.PriorityRow `json:"items"`
			Unplaced   fault                      `json:"work_under_no_priority"`
			Parked     fault                      `json:"priority_work_parked"`
		}](t, response)
		got := counted{unplaced: body.Unplaced.Count, parked: body.Parked.Count}
		for _, row := range append(body.Priorities, body.Items...) {
			row.Work.NewestEventAt = nil
			got.work = append(got.work, row.Work)
		}
		return got
	}
	listed := func(t *testing.T, response *httptest.ResponseRecorder) members {
		t.Helper()
		body := apitest.DecodeBody[struct {
			Issues []displaymodel.IssueSummary `json:"issues"`
			Items  []displaymodel.IssueSummary `json:"items"`
			Total  int                         `json:"total"`
		}](t, response)
		work := workOf(nil, 0, 0, 0)
		for _, issue := range append(body.Issues, body.Items...) {
			if issue.ClosedAt != nil {
				work.ClosedLast7Days++
				continue
			}
			work.ByStatus[issue.Status]++
			work.OpenAsks += issue.OpenAsks
			if issue.Claim != nil {
				work.Claimed++
			}
		}
		return members{work, body.Total}
	}
	pages := []string{"/api/v1/priorities", "/api/v2/priorities?include=fault_issues"}
	for _, reader := range readers {
		for _, path := range pages {
			if got := read(t, protected(t, path, reader.login)); !reflect.DeepEqual(got, reader.page) {
				t.Errorf("%s reads %s as\n%+v\nwant\n%+v", reader.login, path, got, reader.page)
			}
			if got := read(t, get(t, unprotected.Handler, path, reader.login)); !reflect.DeepEqual(got, everything) {
				t.Errorf("past the policies %s reads %s as\n%+v\nwant the hidden issues in each count:\n%+v", reader.login, path, got, everything)
			}
		}
		for version, want := range map[string]members{"v1": reader.v1, "v2": reader.v2} {
			path := "/api/" + version + "/issues?limit=50&advances=" + priority.ID
			if got := listed(t, protected(t, path, reader.login)); !reflect.DeepEqual(got, want) {
				t.Errorf("%s reads %s as\n%+v\nwant\n%+v", reader.login, path, got, want)
			}
		}
	}
	for path, want := range map[string]counted{
		"/api/v1/priorities?project=":                      {work: []model.PriorityWork{none}},
		"/api/v2/priorities?include=fault_issues&project=": {work: []model.PriorityWork{none}},
		"/api/v1/priorities?summary=true&project=":         {},
	} {
		for _, project := range []string{apitest.PrivateTestProject, "NOBODYS"} {
			if got := read(t, protected(t, path+project, apitest.UnlistedPerson)); !reflect.DeepEqual(got, want) {
				t.Errorf("%s reads %s as\n%+v\nwant no work of a project that they do not see:\n%+v", apitest.UnlistedPerson, path+project, got, want)
			}
		}
	}
	response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/priorities", nil, apitest.UnlistedPerson)
	apitest.RequireTaken(t, "read visible priority members", response, http.StatusOK)
	body := apitest.DecodeBody[displaymodel.Priorities](t, response)
	if body.PriorityWorkParked.Count != 1 || body.PriorityWorkParked.ByPriority[priority.ID] != 1 ||
		len(body.PriorityWorkParked.Issues) != 1 || body.PriorityWorkParked.Issues[0].Key != parked {
		t.Errorf("visible parked work = %+v, want only %s", body.PriorityWorkParked, parked)
	}
	if body.WorkUnderNoPriority.Count != 1 || len(body.WorkUnderNoPriority.Issues) != 1 ||
		body.WorkUnderNoPriority.Issues[0].Key != unplaced {
		t.Errorf("visible unplaced work = %+v, want only %s", body.WorkUnderNoPriority, unplaced)
	}
	for _, key := range []string{hidden, hiddenParked, hiddenClosed, hiddenUnplaced} {
		if strings.Contains(response.Body.String(), key) {
			t.Errorf("priority response disclosed hidden member %s: %s", key, response.Body)
		}
	}
	list := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/issues?project="+apitest.BrokerTestProject+"&advances="+priority.ID, nil, apitest.UnlistedPerson)
	apitest.RequireTaken(t, "list visible members", list, http.StatusOK)
	rows := apitest.DecodeBody[[]displaymodel.IssueSummary](t, list)
	for _, key := range []string{public, parked} {
		if !slices.ContainsFunc(rows, func(row displaymodel.IssueSummary) bool { return row.Key == key }) {
			t.Errorf("member listing omitted %s: %s", key, list.Body)
		}
	}
	if !slices.ContainsFunc(rows, func(row displaymodel.IssueSummary) bool { return row.Key == inherited }) {
		t.Errorf("member listing lost inheritance through hidden ancestor: %s", list.Body)
	}
	for _, row := range rows {
		if row.Key == inherited && !slices.Equal(apitest.AdvanceEntries(row.Advances), []string{priority.ID + " inherited"}) {
			t.Errorf("member listing lost retained advances: %+v", row)
		}
	}
	detail := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/issues/"+inherited, nil, apitest.UnlistedPerson)
	apitest.RequireTaken(t, "read retained member advances", detail, http.StatusOK)
	if got := apitest.AdvanceEntries(apitest.DecodeBody[model.Issue](t, detail).Advances); !slices.Equal(got, []string{priority.ID + " inherited"}) {
		t.Errorf("issue advances = %v, want retained inherited %s", got, priority.ID)
	}
	for _, filter := range []struct {
		query  string
		v1, v2 bool
	}{
		{"advances=" + priority.ID, true, false},
		{"advances=any", true, false},
		{"advances=none", false, true},
	} {
		for version, want := range map[string]bool{"v1": filter.v1, "v2": filter.v2} {
			target := "/api/" + version + "/issues?project=" + apitest.BrokerTestProject + "&" + filter.query
			filtered := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, apitest.UnlistedPerson)
			apitest.RequireTaken(t, "filter retained visible members", filtered, http.StatusOK)
			filteredRows := rows
			if version == "v1" {
				filteredRows = apitest.DecodeBody[[]displaymodel.IssueSummary](t, filtered)
			} else {
				filteredRows = apitest.DecodeBody[struct{ Items []displaymodel.IssueSummary }](t, filtered).Items
			}
			if got := slices.ContainsFunc(filteredRows, func(row displaymodel.IssueSummary) bool { return row.Key == inherited }); got != want {
				t.Errorf("%s includes inherited child = %t, want %t: %s", target, got, want, filtered.Body)
			}
			for _, key := range []string{hidden, hiddenParked, hiddenClosed, hiddenUnplaced} {
				if strings.Contains(filtered.Body.String(), key) {
					t.Errorf("%s disclosed hidden member %s: %s", target, key, filtered.Body)
				}
			}
		}
	}
	summary := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/priorities?summary=true", nil, apitest.UnlistedPerson)
	apitest.RequireTaken(t, "summarize visible members", summary, http.StatusOK)
	counts := apitest.DecodeBody[displaymodel.Priorities](t, summary)
	if counts.WorkUnderNoPriority.Count != 1 || counts.PriorityWorkParked.Count != 1 {
		t.Errorf("summary counts changed visible faults: %+v", counts)
	}
	t.Run("the policies that close the stored counts", func(t *testing.T) {
		for _, step := range []struct {
			table string
			asks  int
		}{{"priority_members", 2}, {"asks", 3}} {
			apitest.SeedExec(t, rig.Database, "take the policy off "+step.table, `alter table `+step.table+` disable row level security`)
			want := []model.PriorityWork{workOf(everyStatus, 3, step.asks, 1)}
			for _, path := range pages {
				if got := read(t, get(t, rig.Handler, path, apitest.UnlistedPerson)).work; !reflect.DeepEqual(got, want) {
					t.Errorf("without the policy on %s an outsider reads %s as\n%+v\nwant the hidden member counted:\n%+v", step.table, path, got, want)
				}
			}
		}
	})
}

func TestThePrioritiesFaultsAreCutOnceHiddenIssuesAreOut(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	priority := apitest.CreateTestPriority(t, rig.Handler, map[string]any{
		"id": "cut-faults", "title": "Cut faults", "owner": apitest.BrokerTestPerson,
	}, apitest.BrokerTestPerson).ID
	unplaced, parked := seedBulkFaults(t, rig.Database, priority)
	file := func(title string, fields map[string]any, statuses ...string) string {
		t.Helper()
		key := rig.Issue(t, apitest.PrivateTestProject, title, fields)
		for _, status := range statuses {
			apitest.RequireTaken(t, "move "+title+" to "+status,
				rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": status}), http.StatusOK)
		}
		return key
	}
	hiddenParked := file("Hidden parked work", map[string]any{"advances": []string{priority}}, "todo", "backlog")
	hiddenUnplaced := file("Hidden work in flight", nil, "in_progress")
	apitest.SeedExec(t, rig.Database, "the first rank of the hidden parked issue",
		`update issues set rank = $2 where key = $1`, hiddenParked, apitest.SeededRank(0))
	allParked := append([]string{hiddenParked}, parked...)
	allUnplaced := append([]string{hiddenUnplaced}, unplaced...)

	type fault struct {
		count  int
		groups map[string]int
		rows   []string
	}
	type faults struct{ parked, unplaced fault }
	want := func(parked, unplaced []string) faults {
		projects := map[string]int{}
		for _, key := range unplaced {
			project, _, _ := strings.Cut(key, "-")
			projects[project]++
		}
		return faults{
			parked:   fault{len(parked), map[string]int{priority: len(parked)}, parked[:api.PriorityFaultRowsForTest]},
			unplaced: fault{len(unplaced), projects, unplaced[:api.PriorityFaultRowsForTest]},
		}
	}
	get := func(t *testing.T, handler http.Handler, path, login string) *httptest.ResponseRecorder {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login)
		apitest.RequireTaken(t, login+" reads "+path, response, http.StatusOK)
		return response
	}
	read := func(t *testing.T, handler http.Handler, path, login string) faults {
		t.Helper()
		body := apitest.DecodeBody[struct {
			Unplaced model.WorkUnderNoPriority `json:"work_under_no_priority"`
			Parked   model.PriorityWorkParked  `json:"priority_work_parked"`
		}](t, get(t, handler, path, login))
		return faults{
			parked:   fault{body.Parked.Count, body.Parked.ByPriority, apitest.FaultKeys(body.Parked.Issues)},
			unplaced: fault{body.Unplaced.Count, body.Unplaced.ByProject, apitest.FaultKeys(body.Unplaced.Issues)},
		}
	}
	pages := []string{"/api/v1/priorities", "/api/v2/priorities?include=fault_issues"}
	counts := []string{"/api/v1/priorities?summary=true", "/api/v2/priorities?limit=0"}

	public := map[string]string{}
	for _, path := range pages {
		public[path] = get(t, rig.Handler, path, apitest.BrokerTestPerson).Body.String()
	}
	rig.MakePrivate(t)
	unprotected := testserver.NewRLSServer(t, rig.Database, false, testserver.TestServerOptions{})

	for _, path := range pages {
		if got, want := read(t, rig.Handler, path, apitest.UnlistedPerson), want(parked, unplaced); !reflect.DeepEqual(got, want) {
			t.Errorf("an outsider reads %s as\n%+v\nwant\n%+v", path, got, want)
		}
		if got, want := read(t, rig.Handler, path, apitest.BrokerTestPerson), want(allParked, allUnplaced); !reflect.DeepEqual(got, want) {
			t.Errorf("a member of the project reads %s as\n%+v\nwant\n%+v", path, got, want)
		}
		if got := get(t, rig.Handler, path, apitest.BrokerTestPerson).Body.String(); got != public[path] {
			t.Errorf("a member of the project reads %s as\n%s\nand read while every project was public\n%s", path, got, public[path])
		}
	}
	for _, path := range counts {
		if got := read(t, rig.Handler, path, apitest.UnlistedPerson); got.parked.count != len(parked) || got.unplaced.count != len(unplaced) {
			t.Errorf("an outsider reads %s as %d parked and %d under no priority, want %d and %d",
				path, got.parked.count, got.unplaced.count, len(parked), len(unplaced))
		}
	}
	t.Run("the outsider on the owner's pool", func(t *testing.T) {
		for _, path := range pages {
			if got, want := read(t, unprotected.Handler, path, apitest.UnlistedPerson), want(allParked, allUnplaced); !reflect.DeepEqual(got, want) {
				t.Errorf("without the policies an outsider reads %s as\n%+v\nwant the hidden issues in it:\n%+v", path, got, want)
			}
		}
	})
	t.Run("the issues of one priority", func(t *testing.T) {
		listed := func(path, login string) ([]string, int) {
			t.Helper()
			answer := apitest.DecodeBody[struct {
				Issues []displaymodel.IssueSummary `json:"issues"`
				Items  []displaymodel.IssueSummary `json:"items"`
				Total  int                         `json:"total"`
			}](t, get(t, rig.Handler, path, login))
			return summaryKeys(append(answer.Issues, answer.Items...)), answer.Total
		}
		for _, path := range []string{"/api/v1/issues?limit=50&advances=" + priority, "/api/v2/issues?limit=50&sort=rank&advances=" + priority} {
			for login, keys := range map[string][]string{apitest.UnlistedPerson: parked, apitest.BrokerTestPerson: allParked} {
				if got, total := listed(path, login); total != len(keys) || !slices.Equal(got, keys[:50]) {
					t.Errorf("%s reads %s as %v of %d, want %v of %d", login, path, got, total, keys[:50], len(keys))
				}
			}
		}
	})
}

func TestParkedWorkListsVisibleOriginBehindHiddenIntermediary(t *testing.T) {
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	const priorityID = "parked-hidden-intermediary"
	apitest.RequireTaken(t, "create priority",
		rig.AsPerson(t, http.MethodPost, "/api/v1/priorities", map[string]any{
			"id": priorityID, "title": "Parked hidden intermediary",
		}), http.StatusCreated)
	root := rig.Issue(t, apitest.BrokerTestProject, "Visible root", map[string]any{
		"advances": []string{priorityID},
	})
	middle := rig.Issue(t, apitest.PrivateTestProject, "Hidden intermediary", map[string]any{
		"parent": root,
	})
	leaf := rig.Issue(t, apitest.BrokerTestProject, "Visible parked leaf", map[string]any{
		"parent": middle, "advances": []string{priorityID},
	})
	for _, move := range []struct{ key, status string }{{root, "todo"}, {middle, "todo"}, {leaf, "backlog"}} {
		apitest.RequireTaken(t, "set "+move.key+" "+move.status,
			rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+move.key, map[string]any{"status": move.status}),
			http.StatusOK)
	}
	rig.MakePrivate(t)

	outside := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/priorities", nil, apitest.UnlistedPerson)
	apitest.RequireTaken(t, "read priorities outside hidden project", outside, http.StatusOK)
	outsideBody := apitest.DecodeBody[displaymodel.Priorities](t, outside)
	if outsideBody.PriorityWorkParked.Count != 1 || outsideBody.PriorityWorkParked.ByPriority[priorityID] != 1 ||
		len(outsideBody.PriorityWorkParked.Issues) != 1 || outsideBody.PriorityWorkParked.Issues[0].Key != leaf {
		t.Errorf("outside reader parked work = %+v, want count=1 by_priority[%s]=1 issues=[%s]",
			outsideBody.PriorityWorkParked, priorityID, leaf)
	}
	if len(outsideBody.Priorities) != 1 || outsideBody.Priorities[0].Work.ByStatus["todo"] != 1 || outsideBody.Priorities[0].Work.ByStatus["backlog"] != 1 {
		t.Errorf("outside reader priority counts = %+v, want todo=1 backlog=1", outsideBody.Priorities)
	}
	outsideSummary := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/priorities?summary=true", nil, apitest.UnlistedPerson)
	apitest.RequireTaken(t, "read priorities summary outside hidden project", outsideSummary, http.StatusOK)
	if got := apitest.DecodeBody[displaymodel.Priorities](t, outsideSummary).PriorityWorkParked.Count; got != 1 {
		t.Errorf("outside reader summary parked count = %d, want 1", got)
	}

	fullChain := rig.AsPerson(t, http.MethodGet, "/api/v1/priorities", nil)
	apitest.RequireTaken(t, "read priorities as full-chain reader", fullChain, http.StatusOK)
	fullBody := apitest.DecodeBody[displaymodel.Priorities](t, fullChain)
	if fullBody.PriorityWorkParked.Count != 0 || fullBody.PriorityWorkParked.ByPriority[priorityID] != 0 || len(fullBody.PriorityWorkParked.Issues) != 0 {
		t.Errorf("full-chain reader parked work = %+v, want 0 parked origins", fullBody.PriorityWorkParked)
	}
	if len(fullBody.Priorities) != 1 || fullBody.Priorities[0].Work.ByStatus["todo"] != 2 || fullBody.Priorities[0].Work.ByStatus["backlog"] != 1 {
		t.Errorf("full-chain reader priority counts = %+v, want todo=2 backlog=1", fullBody.Priorities)
	}
	fullSummary := rig.AsPerson(t, http.MethodGet, "/api/v1/priorities?summary=true", nil)
	apitest.RequireTaken(t, "read priorities summary as full-chain reader", fullSummary, http.StatusOK)
	if got := apitest.DecodeBody[displaymodel.Priorities](t, fullSummary).PriorityWorkParked.Count; got != 0 {
		t.Errorf("full-chain reader summary parked count = %d, want 0", got)
	}
}
