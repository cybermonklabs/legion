//go:build testhooks

package routes_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type shapedCase struct {
	entry string
	path  map[string]string
}

type shapedRequest struct{ target, body string }

type switchedShape struct {
	method, address string
	by              core.CaseChoice
	cases           map[string]shapedCase
	old, final      shapedRequest
	status          int
}

func (shape switchedShape) name() string { return shape.method + " " + shape.address }

func (shape switchedShape) oldMethod() string {
	for _, stated := range shape.cases {
		method, _, _ := strings.Cut(stated.entry, " ")
		return method
	}
	return shape.method
}

func (shape switchedShape) inTheLists() bool {
	pattern := "/api/v2" + shape.address
	return shape.method == http.MethodGet && going.GoingAgentReadRoute(pattern) || going.GoingWriteRoute(shape.method, pattern)
}

func (shape switchedShape) servedByAnOperation(operations []string) bool {
	return slices.Contains(operations, shape.method+" /api/v2"+shape.address)
}

func (shape switchedShape) entriesWithNoRow(operations []string) []string {
	var entries []string
	for _, stated := range shape.cases {
		if method, pattern, _ := strings.Cut(stated.entry, " "); slices.Contains(operations, method+" /api/v2"+pattern) {
			entries = append(entries, stated.entry)
		}
	}
	return entries
}

func operationsServed(served *api.ServerForTest) []string {
	var operations []string
	for _, route := range testserver.ServedRoutes(served) {
		if route.Ref.NamesOperation() {
			operations = append(operations, route.Method+" "+route.Pattern)
		}
	}
	return operations
}

func (shape switchedShape) row(s *core.Server) core.RouteRow {
	row := core.RouteRowForTest{
		Method: shape.method, Pattern: shape.address, Versions: core.OnlyV2ForAPI,
		Description: "One address for each kind.", By: shape.by, Cases: core.Cases{},
	}
	var parameters, members []reflect.StructField
	add := func(fields []reflect.StructField, tag string, field reflect.StructField) []reflect.StructField {
		name, _, _ := strings.Cut(field.Tag.Get(tag), ",")
		if field.Anonymous || !field.IsExported() || name == "" || name == "-" || slices.ContainsFunc(fields, func(held reflect.StructField) bool {
			stated, _, _ := strings.Cut(held.Tag.Get(tag), ",")
			return stated == name
		}) {
			return fields
		}
		return append(fields, reflect.StructField{Name: fmt.Sprintf("Field%d", len(fields)), Type: field.Type, Tag: field.Tag})
	}
	own := map[string]string{}
	for _, field := range shape.by.Fields {
		own[field] = ""
	}
	if shape.by.Value != "" {
		own[shape.by.Value] = ` enum:"` + strings.Join(slices.Sorted(maps.Keys(shape.cases)), ",") + `"`
	}
	for _, name := range slices.Sorted(maps.Keys(shape.cases)) {
		stated := shape.cases[name]
		method, pattern, _ := strings.Cut(stated.entry, " ")
		entry := testserver.RegisteredRow(s, method, pattern)
		row.Cases[name] = core.Case{Entry: entry, Path: stated.path}
		row.Shape, row.List, row.NoSession = entry.Shape, entry.List, entry.NoSession
		if entry.Body.Kind != 0 {
			row.Body = core.RequestBodyForAPI{Kind: entry.Body.Kind, Optional: entry.Body.Optional}
			for _, field := range reflect.VisibleFields(reflect.TypeOf(entry.Body.Type)) {
				members = add(members, "json", field)
			}
		}
		if entry.Query != nil {
			for _, field := range reflect.VisibleFields(reflect.TypeOf(entry.Query)) {
				parameters = add(parameters, "query", field)
			}
		}
		for _, field := range stated.path {
			if _, chosen := own[field]; !chosen && !core.PatternNames(shape.address, field) {
				own[field] = ""
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(own)) {
		switch text := reflect.TypeFor[*string](); {
		case row.Body.Kind == core.BodyJSONForAPI && shape.method != http.MethodDelete:
			members = add(members, "json", reflect.StructField{Name: "Own", Type: text, Tag: reflect.StructTag(`json:"` + name + `"` + own[name])})
		default:
			parameters = add(parameters, "query", reflect.StructField{Name: "Own", Type: text, Tag: reflect.StructTag(`query:"` + name + `"` + own[name])})
		}
	}
	if len(parameters) > 0 {
		row.Query = reflect.Zero(reflect.StructOf(parameters)).Interface()
	}
	if row.Body.Kind != 0 {
		row.Body.Type = reflect.Zero(reflect.StructOf(members)).Interface()
	}
	return row
}

func switchedShapes(t *testing.T, rig *switchRig, plain http.Handler) []switchedShape {
	t.Helper()
	issue, comments := "/api/v2/issues/"+rig.issue, "/api/v2/issues/"+rig.issue+"/comments"
	commented := func() string {
		answer := apitest.KeyedRequest(t, plain, http.MethodPost, comments, map[string]any{"body": "One."}, apitest.BrokerTestPerson, uuid.NewString())
		if answer.Code != http.StatusCreated {
			t.Fatalf("a comment: answered %d %s", answer.Code, answer.Body.String())
		}
		return apitest.DecodeBody[model.Comment](t, answer).ID
	}
	first, second, kept := commented(), commented(), commented()
	document := apitest.UploadDocument(t, plain, "/api/v1/issues/"+rig.issue, "notes.md", "# Notes\n\nSome words.\n").Artifact.ID
	ask, followed := apitest.CreateIssueAsk(t, plain, rig.issue, "May it ship?"), apitest.CreateIssueAsk(t, plain, rig.issue, "May it wait?")
	const edit = `{"ops":[{"op":"replace","block":"no-such-block","content":"Other words."}]}`
	one := func(entry string) map[string]shapedCase { return map[string]shapedCase{"one": {entry: entry}} }
	return []switchedShape{
		{method: http.MethodGet, address: "/comments", by: core.CaseChoice{Sent: []string{"issue", "artifact"}}, cases: map[string]shapedCase{
			"issue":    {"GET /issues/{key}/comments", map[string]string{"key": "issue"}},
			"artifact": {"GET /artifacts/{id}/comments", map[string]string{"id": "artifact"}},
		}, old: shapedRequest{target: comments}, final: shapedRequest{target: "/api/v2/comments?issue=" + rig.issue}, status: http.StatusOK},
		{method: http.MethodGet, address: "/comments/{id}", cases: one("GET /comments/{id}"),
			old: shapedRequest{target: "/api/v2/comments/" + kept}, final: shapedRequest{target: "/api/v2/comments/" + kept}, status: http.StatusOK},
		{method: http.MethodGet, address: "/artifacts/{id}", cases: one("GET /artifacts/{id}"),
			old: shapedRequest{target: "/api/v2/artifacts/" + document}, final: shapedRequest{target: "/api/v2/artifacts/" + document}, status: http.StatusOK},
		{method: http.MethodGet, address: "/issues/{key}", cases: one("GET /issues/{key}"),
			old: shapedRequest{target: issue}, final: shapedRequest{target: issue}, status: http.StatusOK},
		{method: http.MethodGet, address: "/issues/{key}/runs", cases: one("GET /issues/{key}/steps"),
			old: shapedRequest{target: issue + "/steps"}, final: shapedRequest{target: issue + "/runs"}, status: http.StatusOK},
		{method: http.MethodPost, address: "/artifacts", by: core.CaseChoice{Sent: []string{"issue", "project"}}, cases: map[string]shapedCase{
			"issue":   {"POST /issues/{key}/artifacts", map[string]string{"key": "issue"}},
			"project": {"POST /projects/{key}/artifacts", map[string]string{"key": "project"}},
		}, old: shapedRequest{issue + "/artifacts", `{"name":"one.md","content":"# One\n"}`},
			final: shapedRequest{"/api/v2/artifacts?issue=" + rig.issue, `{"name":"two.md","content":"# One\n"}`}, status: http.StatusCreated},
		{method: http.MethodPost, address: "/artifacts/{id}/edits", cases: one("POST /artifacts/{id}/edits"),
			old: shapedRequest{"/api/v2/artifacts/" + document + "/edits", edit}, final: shapedRequest{"/api/v2/artifacts/" + document + "/edits", edit}},
		{method: http.MethodPatch, address: "/settings", by: core.CaseChoice{Value: "name"}, cases: map[string]shapedCase{"new-issue": {entry: "PUT /settings/new-issue"}},
			old:   shapedRequest{"/api/v2/settings/new-issue", `{"label":"new","session":"ses-1"}`},
			final: shapedRequest{"/api/v2/settings", `{"name":"new-issue","label":"new","session":"ses-1"}`}, status: http.StatusOK},
		{method: http.MethodPatch, address: "/me/marks", cases: one("PATCH /me/marks"),
			old:   shapedRequest{"/api/v2/me/marks", `{"items":[{"kind":"issue","id":"` + rig.issue + `","read":true}]}`},
			final: shapedRequest{"/api/v2/me/marks", `{"items":[{"kind":"issue","id":"` + rig.issue + `","read":true}]}`}},
		{method: http.MethodPatch, address: "/issues/{key}", cases: one("PATCH /issues/{key}"),
			old: shapedRequest{issue, `{"title":"Another title"}`}, final: shapedRequest{issue, `{"title":"Another title"}`}, status: http.StatusOK},
		{method: http.MethodPut, address: "/asks/{id}/rewrite", cases: one("POST /asks/{id}/rewrites"),
			old: shapedRequest{target: "/api/v2/asks/" + ask + "/rewrites"}, final: shapedRequest{target: "/api/v2/asks/" + ask + "/rewrite"}},
		{method: http.MethodPut, address: "/follows/{follower}/{node}", cases: map[string]shapedCase{
			"ask": {"PUT /asks/{id}/followers/{session_id}", map[string]string{"id": "node", "session_id": "follower"}},
		}, old: shapedRequest{"/api/v2/asks/" + ask + "/followers/ses-1", `{}`}, final: shapedRequest{"/api/v2/follows/ses-1/" + followed, `{}`}},
		{method: http.MethodPut, address: "/projects/{key}/sources/{owner}/{repo}", by: core.CaseChoice{Value: "kind"}, cases: map[string]shapedCase{
			"architecture": {entry: "PUT /projects/{key}/architecture-sources/{owner}/{repo}"},
			"spec":         {entry: "PUT /projects/{key}/spec-sources/{owner}/{repo}"},
		}, old: shapedRequest{"/api/v2/projects/" + repeatsOpen + "/spec-sources/acme/one", `{"branch":"main"}`},
			final: shapedRequest{"/api/v2/projects/" + repeatsOpen + "/sources/acme/one", `{"kind":"spec","branch":"main"}`}},
		{method: http.MethodDelete, address: "/projects/{key}/sources/{owner}/{repo}", by: core.CaseChoice{Value: "kind"}, cases: map[string]shapedCase{
			"architecture": {entry: "DELETE /projects/{key}/architecture-sources/{owner}/{repo}"},
			"spec":         {entry: "DELETE /projects/{key}/spec-sources/{owner}/{repo}"},
		}, old: shapedRequest{target: "/api/v2/projects/" + repeatsOpen + "/spec-sources/acme/one"},
			final: shapedRequest{target: "/api/v2/projects/" + repeatsOpen + "/sources/acme/one?kind=spec"}},
		{method: http.MethodDelete, address: "/comments/{id}", cases: one("DELETE /comments/{id}"),
			old: shapedRequest{target: "/api/v2/comments/" + first}, final: shapedRequest{target: "/api/v2/comments/" + second}, status: http.StatusOK},
		{method: http.MethodDelete, address: "/me/grants/{id}", cases: one("DELETE /credential-grants/{id}"),
			old: shapedRequest{target: "/api/v2/credential-grants/grant-1"}, final: shapedRequest{target: "/api/v2/me/grants/grant-1"}},
	}
}

var changingValue = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|\d{4}-\d\d-\d\dT[0-9:.]+Z|sha256:[0-9a-f]+|(one|two)[.-]md|"event_ids":\[\d+\]|"last_seq":\d+|(req|trace)[-_a-z]*[0-9a-f]{8,}`)

func (rig *switchRig) answerOfShape(handler http.Handler, method string, sent shapedRequest) (int, string) {
	request := httptest.NewRequest(method, sent.target, strings.NewReader(sent.body))
	if sent.body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, apitest.WithPerson(request, apitest.BrokerTestPerson))
	return answer.Code, fmt.Sprintf("%d %s", answer.Code, changingValue.ReplaceAllString(answer.Body.String(), "..."))
}

// The server starts with cases at each of these shapes of address that the design has, mounted as the
// command mounts its own table, and answers there as at the old address. An address that the lists
// of the command bar name stops the server by that fault alone. An address that an operation serves
// gets no row: the operation answers there as the old address does. GET /api/v2/reference-reads
// answers a read of such an address as the address does.
func TestTheServerStartsWithCasesAtEveryShapeOfAddress(t *testing.T) {
	t.Parallel()
	rig := newSwitchRigOn(t, apptest.RegisterModules)
	plain := rig.Handler
	operations := operationsServed(rig.Served)
	shapes := slices.DeleteFunc(switchedShapes(t, rig, plain), func(shape switchedShape) bool {
		entries := shape.entriesWithNoRow(operations)
		if shape.servedByAnOperation(operations) || len(entries) == 0 {
			return false
		}
		t.Errorf("%s: %q are operations, and the entry of a case is a row: give this shape the entry of another row", shape.name(), entries)
		return true
	})
	var table []func(*core.Server) core.RouteRow
	var beside []core.RouteRowForTest
	for _, shape := range shapes {
		if shape.servedByAnOperation(operations) {
			continue
		}
		if !shape.inTheLists() {
			table = append(table, shape.row)
			continue
		}
		row := shape.row(rig.Served.Server)
		beside = append(beside, row)
		faults := api.ServerCaseFaultsForTest(rig.Served, requestkit.MountRowForTest(row))
		if len(faults) != 1 || !strings.Contains(faults[0], "stands in the lists of a run of the command bar") {
			t.Errorf("%s: the faults are %q, want the one of the lists of the command bar", shape.name(), faults)
		}
	}
	mux := http.NewServeMux()
	served := app.MountTableForTest(testserver.RegistriesWithRows(table...))(mux, t.Context(), rig.Deps)
	testcleanup.Add(t, func() { testserver.AwaitBackgroundWrites(t, served) })
	switched := testserver.BesideRows(rig.Served, mux, beside...)
	for _, shape := range shapes {
		status, old := rig.answerOfShape(plain, shape.oldMethod(), shape.old)
		_, final := rig.answerOfShape(switched, shape.method, shape.final)
		if final != old || shape.status != 0 && status != shape.status {
			t.Errorf("%s: %s\nthe old address: %s\nwant %d", shape.name(), final, old, shape.status)
		}
	}
	rig.referenceReadsAnswerAsTheAddress(t, switched)
}

func (rig *switchRig) referenceReadsAnswerAsTheAddress(t *testing.T, handler http.Handler) {
	t.Helper()
	const stranger = "stranger@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, stranger, "full", "")
	said := func(issue string) string {
		answer := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": "Said."}, apitest.BrokerTestPerson, uuid.NewString())
		if answer.Code != http.StatusCreated {
			t.Fatalf("a comment on %s: answered %d %s", issue, answer.Code, answer.Body.String())
		}
		return "/api/v2/comments/" + apitest.DecodeBody[model.Comment](t, answer).ID
	}
	open, hidden := said(rig.issue), said(rig.other)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	read := func(target string) *httptest.ResponseRecorder {
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, apitest.WithPerson(httptest.NewRequest(http.MethodGet, target, nil), stranger))
		return answer
	}
	reads := map[string]int{open: http.StatusOK, hidden: http.StatusNotFound, "/api/v2/comments/" + uuid.NewString(): http.StatusNotFound}
	targets := slices.Sorted(maps.Keys(reads))
	several := read(apitest.ReferenceReadsOf("v2", targets...))
	if several.Code != http.StatusOK {
		t.Fatalf("the reads of several comments: answered %d %s", several.Code, several.Body.String())
	}
	answers := apitest.DecodeBody[struct {
		Items []graph.ReferenceRead `json:"items"`
	}](t, several).Items
	if len(answers) != len(targets) {
		t.Fatalf("%d answers to %d reads: %s", len(answers), len(targets), several.Body.String())
	}
	for index, target := range targets {
		alone := read(target)
		if got, want := answers[index], strings.TrimSpace(alone.Body.String()); alone.Code != reads[target] || got.Status != alone.Code ||
			changingValue.ReplaceAllString(string(got.Body), "...") != changingValue.ReplaceAllString(want, "...") {
			t.Errorf("%s among several: %d %s\nalone: %d %s\nwant %d", target, got.Status, got.Body, alone.Code, want, reads[target])
		}
	}
}
