//go:build testhooks

// issue_as_of_test.go holds two parts of the issue read and the issue listing at a cut that the
// shadows do not give (issue_as_of.go): whether a priority was live at the cut, and the members of a
// component attachment, which keep no history.
package issues_test

import (
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func newIssueAtCutServer(t *testing.T) (http.Handler, *store.Store, func()) {
	t.Helper()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true})
	settle := func() {
		t.Helper()
		apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, "alice")
		testserver.AwaitBackgroundWrites(t, served)
		testserver.SafeHorizon(t, served)
	}
	return handler, database, settle
}

func seedComponentModel(t *testing.T, database *store.Store, project string) {
	t.Helper()
	for _, statement := range []string{
		`insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
			values ($1, 1, 'example/architecture', 'main', 1, '{"kind":"system","id":"test"}')`,
		`insert into architecture_snapshots (id, project_key, commit, files) values (903, $1, 'c1', '{}')`,
		`insert into components (project_key, id, title, prose, parent, snapshot_id, source_id) values
			($1, 'platform', 'The platform', '', null, 903, 1), ($1, 'api', 'Public API', '', 'platform', 903, 1)`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement, project); err != nil {
			t.Fatalf("seed the component model: %v", err)
		}
	}
}

func readAsAlice[T any](t *testing.T, handler http.Handler, target string) (T, []string) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[T](t, response), apitest.AbsentPointers(response.Header().Get(contracts.DispatchAsOfAbsentHeader))
}

func advanceIDs(advances []model.IssueAdvance) []string {
	ids := make([]string, len(advances))
	for index, advance := range advances {
		ids[index] = advance.ID
	}
	return ids
}

func listedRow(rows []displaymodel.IssueSummary, key string) (displaymodel.IssueSummary, bool) {
	index := slices.IndexFunc(rows, func(row displaymodel.IssueSummary) bool { return row.Key == key })
	if index < 0 {
		return displaymodel.IssueSummary{}, false
	}
	return rows[index], true
}

// TestAPriorityDeletedAfterTheCutIsAdvancedAtTheCut: an issue advances a priority, and the
// priority is deleted after the cut. At the present the issue advances nothing, because a gone
// priority is no priority. At the cut the priority was live, so the issue read and the listing
// show the advance as it stood, and the listing's advances filter finds the issue. The state at
// the cut is the priority's newest state tuple at the cut (prioritiesLiveAtCutTerm), not the
// state that priority_nodes holds now.
func TestAPriorityDeletedAfterTheCutIsAdvancedAtTheCut(t *testing.T) {
	t.Parallel()
	handler, database, settle := newIssueAtCutServer(t)
	const project, priority = "ASPD", "asof-deleted-after-the-cut"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "A priority deleted later"}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/priorities", map[string]any{"id": priority, "title": "Deleted after the cut"}, "alice")
	issue := apitest.AsOfIssue(t, handler, map[string]any{"project": project, "title": "Advance a priority", "advances": []string{priority}})
	settle()
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time())
	apitest.AsOfWrite(t, handler, http.MethodDelete, "/api/v1/priorities/"+priority, nil, "alice")
	settle()

	issueTarget := "/api/v1/issues/" + issue.Key
	listTarget := "/api/v1/issues?" + url.Values{"project": {project}}.Encode()
	filterTarget := "/api/v1/issues?" + url.Values{"project": {project}, "advances": {priority}}.Encode()

	if present, _ := readAsAlice[model.Issue](t, handler, issueTarget); len(present.Advances) != 0 {
		t.Fatalf("the present issue read advances %v, want none: the priority is gone, so the read at the cut proves nothing", advanceIDs(present.Advances))
	}
	if read, _ := readAsAlice[model.Issue](t, handler, testserver.WithAsOf(t, issueTarget, cut)); !slices.Equal(advanceIDs(read.Advances), []string{priority}) {
		t.Errorf("the issue read at the cut advances %v, want [%s]: the priority was live at the cut", advanceIDs(read.Advances), priority)
	}

	present, _ := readAsAlice[[]displaymodel.IssueSummary](t, handler, listTarget)
	if row, listed := listedRow(present, issue.Key); !listed || len(row.Advances) != 0 {
		t.Fatalf("the present listing row of %s is %+v (listed %t), want it with no advance", issue.Key, row, listed)
	}
	atCut, _ := readAsAlice[[]displaymodel.IssueSummary](t, handler, testserver.WithAsOf(t, listTarget, cut))
	if row, listed := listedRow(atCut, issue.Key); !listed || !slices.Equal(advanceIDs(row.Advances), []string{priority}) {
		t.Errorf("the listing row of %s at the cut advances %v (listed %t), want [%s]", issue.Key, advanceIDs(row.Advances), listed, priority)
	}

	if present, _ := readAsAlice[[]displaymodel.IssueSummary](t, handler, filterTarget); len(present) != 0 {
		t.Fatalf("the present listing of the work that advances %s lists %d issues, want none: the priority is gone", priority, len(present))
	}
	filtered, _ := readAsAlice[[]displaymodel.IssueSummary](t, handler, testserver.WithAsOf(t, filterTarget, cut))
	if _, listed := listedRow(filtered, issue.Key); !listed {
		t.Errorf("the listing at the cut of the work that advances %s lists %d issues without %s: the issue advanced the live priority then", priority, len(filtered), issue.Key)
	}
	requireV2AnswersTheOldReadAtTheCut(t, handler, project, cut, issue.Key)
	if page, _ := readAsAlice[issuePageAtCut](t, handler, testserver.WithAsOf(t, "/api/v2/issues?advances="+priority, cut)); !slices.Equal(page.keys(), []string{issue.Key}) {
		t.Errorf("the /api/v2 list at the cut of the work that advances %s holds %v, want [%s]", priority, page.keys(), issue.Key)
	}
}

// TestAComponentAttachmentChangedAfterTheCutReadsAsItStoodThen: each issue's component attachment
// changes after the cut, and each one holds the member api now. At the cut the issue read and
// the listing give each attachment as it stood, and never today's members:
//   - an attachment of mode none at the cut (the issue's own, and one an issue inherits from its
//     parent) gives mode none and empty ids and unknown ids, its value then: an attachment of
//     mode none holds no member at any time (issue_component_members cascades from
//     issue_components, and writeIssueComponents writes members only for explicit);
//   - an explicit attachment at the cut (the issue's own, and one an issue inherits) leaves out
//     its ids and its unknown ids and names both absent: the members and the project's component
//     model keep no history (reason M).
func TestAComponentAttachmentChangedAfterTheCutReadsAsItStoodThen(t *testing.T) {
	t.Parallel()
	handler, database, settle := newIssueAtCutServer(t)
	const project = "ASCM"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "Components read at a cut"}, "alice")
	seedComponentModel(t, database, project)
	none := map[string]any{"mode": "none", "reason": "No component at the cut"}
	platform := map[string]any{"mode": "explicit", "ids": []string{"platform"}}
	create := func(title string, body map[string]any) string {
		t.Helper()
		body["project"], body["title"] = project, title
		return apitest.AsOfIssue(t, handler, body).Key
	}
	ownNone := create("Its own attachment is none at the cut", map[string]any{"components": none})
	noneParent := create("A parent whose attachment is none at the cut", map[string]any{"components": none})
	inheritsNone := create("It inherits none at the cut", map[string]any{"parent": noneParent})
	explicitParent := create("A parent whose attachment is explicit at the cut", map[string]any{"components": platform})
	inheritsExplicit := create("It inherits an explicit attachment at the cut", map[string]any{"parent": explicitParent})
	ownExplicit := create("Its own attachment is explicit at the cut", map[string]any{"components": platform})
	settle()
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time())
	for _, key := range []string{ownNone, noneParent, explicitParent, ownExplicit} {
		apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+key,
			map[string]any{"components": map[string]any{"mode": "explicit", "ids": []string{"api"}}}, "alice")
	}
	settle()

	requireV2AnswersTheOldReadAtTheCut(t, handler, project, cut, ownNone, inheritsNone, inheritsExplicit, ownExplicit)
	issues := []struct {
		name     string
		key      string
		mode     string
		leftOut  bool
		inherits string
	}{
		{name: "its own attachment none at the cut", key: ownNone, mode: "none"},
		{name: "an inherited attachment none at the cut", key: inheritsNone, mode: "none", inherits: noneParent},
		{name: "an inherited attachment explicit at the cut", key: inheritsExplicit, mode: "explicit", leftOut: true, inherits: explicitParent},
		{name: "its own attachment explicit at the cut", key: ownExplicit, mode: "explicit", leftOut: true},
	}
	listTarget := "/api/v1/issues?" + url.Values{"project": {project}}.Encode()
	presentRows, _ := readAsAlice[[]map[string]any](t, handler, listTarget)
	rowsAtCut, listingAbsent := readAsAlice[[]map[string]any](t, handler, testserver.WithAsOf(t, listTarget, cut))
	for _, issue := range issues {
		t.Run(issue.name, func(t *testing.T) {
			present, _ := readAsAlice[map[string]any](t, handler, "/api/v1/issues/"+issue.key)
			if components, _ := present["components"].(map[string]any); apitest.AbbreviateValue(components["ids"]) != `["api"]` {
				t.Fatalf("the present read's components are %v, want the member api: the read at the cut proves nothing", components)
			}
			read, absent := readAsAlice[map[string]any](t, handler, testserver.WithAsOf(t, "/api/v1/issues/"+issue.key, cut))
			for _, problem := range componentsAtCut(read, absent, "/components", issue.mode, issue.inherits, issue.leftOut) {
				t.Errorf("the issue read at the cut: %s", problem)
			}

			index := slices.IndexFunc(rowsAtCut, func(row map[string]any) bool { return row["key"] == issue.key })
			if index < 0 || !slices.ContainsFunc(presentRows, func(row map[string]any) bool { return row["key"] == issue.key }) {
				t.Fatalf("the listing lists %s at the cut (%t) and at the present (%t), want both", issue.key, index >= 0,
					slices.ContainsFunc(presentRows, func(row map[string]any) bool { return row["key"] == issue.key }))
			}
			for _, problem := range componentsAtCut(rowsAtCut[index], listingAbsent, "/*/components", issue.mode, issue.inherits, issue.leftOut) {
				t.Errorf("the listing row at the cut: %s", problem)
			}
		})
	}
}

func componentsAtCut(answer map[string]any, absent []string, pointer, mode, inherits string, leftOut bool) []string {
	components, _ := answer["components"].(map[string]any)
	var problems []string
	if components["mode"] != mode {
		problems = append(problems, "its mode is "+apitest.AbbreviateValue(components["mode"])+", want "+mode)
	}
	if inheritedFrom, _ := components["inherited_from"].(string); inheritedFrom != inherits {
		problems = append(problems, "it inherits from "+apitest.AbbreviateValue(components["inherited_from"])+", want "+apitest.AbbreviateValue(inherits))
	}
	for _, member := range []string{"ids", "unknown"} {
		value, given := components[member]
		named := slices.Contains(absent, pointer+"/"+member)
		switch {
		case leftOut && given:
			problems = append(problems, "it gives "+member+" "+apitest.AbbreviateValue(value)+": the members keep no history, so an explicit attachment leaves them out")
		case leftOut && !named:
			problems = append(problems, "it leaves out "+member+" and names absent only "+apitest.AbbreviateValue(absent))
		case !leftOut && (!given || apitest.AbbreviateValue(value) != "[]"):
			problems = append(problems, "it gives "+member+" "+apitest.AbbreviateValue(value)+" (given "+apitest.AbbreviateValue(given)+"), want []: an attachment of mode none held no member then")
		}
	}
	if !leftOut && pointer == "/components" && slices.ContainsFunc(absent, func(named string) bool { return named == pointer+"/ids" || named == pointer+"/unknown" }) {
		problems = append(problems, "it names "+apitest.AbbreviateValue(absent)+" absent for an attachment of mode none")
	}
	return problems
}
