//go:build testhooks

package requests_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
)

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAMisnamedPastTimeAnswerRefusesWithoutPanickingInServerMode(t *testing.T) {
	logs := &logtest.Recorder{}
	logtest.SetDefault(t, logs)

	const (
		route    = "GET /api/v1/issues/{key}"
		present  = "the route as it stands now"
		internal = `{"code":"INTERNAL","error":"internal server error"}` + "\n"
	)
	cut := asof.CutAt(time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC))
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/ASOA-1", nil)
	func() {
		defer func() {
			if panicked := recover(); panicked != nil {
				t.Fatalf("server mode panicked: %v", panicked)
			}
		}()
		answer := core.NewPastAnswerForTest(core.PastAnswerFieldsForTest{
			ResponseWriter: response, Route: route, Absent: apptest.TableRoute(t, route).AbsentFields, Cut: cut,
			Misnamed: func(route, problem string) { requestkit.ReportMisnamedAbsentForTest(route, problem) },
		})
		core.PastAnswerServeForTest(answer, request, func(w http.ResponseWriter, r *http.Request) {
			asof.LeaveOut(r.Context(), "/route_status", "/title")
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("ETag", `"the present answer"`)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"route_status":"` + present + `","title":"Name the cut"}`))
		})
	}()
	body := response.Body.String()
	if response.Code != http.StatusInternalServerError || body != internal {
		t.Errorf("the answer is %d %q, want 500 %q with none of the handler's body", response.Code, body, internal)
	}
	for _, header := range []string{contracts.DispatchAsOfHeader, contracts.DispatchAsOfAbsentHeader, "ETag"} {
		if value := response.Header().Get(header); value != "" {
			t.Errorf("the 500 carries %s %q, which describes the refused answer", header, value)
		}
	}

	var logged []slog.Record
	for _, record := range logs.Records() {
		if strings.Contains(record.Message, "a past-time answer names what it may not leave out") {
			logged = append(logged, record)
		}
	}
	if len(logged) != 1 || logged[0].Level != slog.LevelError {
		t.Fatalf("logged %d records of the misnamed member (%+v), want one at ERROR", len(logged), logged)
	}
	attributes := map[string]string{}
	logged[0].Attrs(func(attribute slog.Attr) bool {
		attributes[attribute.Key] = attribute.Value.String()
		return true
	})
	if attributes["route"] != route || !strings.Contains(attributes["problem"], "/title") {
		t.Errorf("the record names route %q and problem %q, want %q and a problem naming /title",
			attributes["route"], attributes["problem"], route)
	}
}

func TestAPastTimeAnswerThatNamesWhatItMayNotLeaveOutFailsClosed(t *testing.T) {
	t.Parallel()
	const (
		route    = "GET /api/v1/issues/{key}"
		present  = "the route as it stands now"
		internal = `{"code":"INTERNAL","error":"internal server error"}` + "\n"
	)
	cut := asof.CutAt(time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC))
	presentBody := `{"route_status":"` + present + `","title":"Name the cut","design_gates":[]}`
	serve := func(handler http.HandlerFunc) (response *httptest.ResponseRecorder, problems []string, aborted any) {
		response = httptest.NewRecorder()
		answer := core.NewPastAnswerForTest(core.PastAnswerFieldsForTest{ResponseWriter: response, Route: route, Absent: apptest.TableRoute(t, route).AbsentFields, Cut: cut, Misnamed: func(_, problem string) {
			problems = append(problems, problem)
		}})
		defer func() { aborted = recover() }()
		core.PastAnswerServeForTest(answer, httptest.NewRequest(http.MethodGet, "/api/v1/issues/ASOA-1", nil), handler)
		return response, problems, nil
	}
	writeHeaders := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `"the present answer"`)
		w.Header().Set(contracts.DispatchDocumentRetiredHeader, contracts.DispatchDocumentRetiredValue)
		w.WriteHeader(http.StatusOK)
	}
	for _, row := range []struct {
		name    string
		handler http.HandlerFunc
		problem string
	}{
		{
			name: "a member the route's list does not hold",
			handler: func(w http.ResponseWriter, r *http.Request) {
				asof.LeaveOut(r.Context(), "/route_status", "/title")
				writeHeaders(w)
				_, _ = w.Write([]byte(presentBody))
			},
			problem: "/title",
		},
		{
			name: "a body the members cannot be taken out of",
			handler: func(w http.ResponseWriter, r *http.Request) {
				asof.LeaveOut(r.Context(), "/route_status")
				writeHeaders(w)
				_, _ = w.Write([]byte(strings.TrimSuffix(presentBody, "}")))
			},
			problem: "asof: ",
		},
		{
			name: "a member named after the status was decided, with the status held",
			handler: func(w http.ResponseWriter, r *http.Request) {
				asof.LeaveOut(r.Context(), "/route_status")
				writeHeaders(w)
				asof.LeaveOut(r.Context(), "/design_gates")
				_, _ = w.Write([]byte(presentBody))
			},
			problem: "/design_gates",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			response, problems, aborted := serve(row.handler)
			if aborted != nil {
				t.Fatalf("the answer panicked with %v, want a 500", aborted)
			}
			if len(problems) != 1 || !strings.Contains(problems[0], row.problem) {
				t.Errorf("the writer reported %q, want one problem naming %q", problems, row.problem)
			}
			if response.Code != http.StatusInternalServerError || response.Body.String() != internal {
				t.Errorf("the answer is %d %q, want 500 %q with none of the handler's body", response.Code, response.Body.String(), internal)
			}
			for _, header := range []string{contracts.DispatchAsOfHeader, contracts.DispatchAsOfAbsentHeader, "ETag", contracts.DispatchDocumentRetiredHeader} {
				if value := response.Header().Get(header); value != "" {
					t.Errorf("the 500 carries %s %q, which describes the refused answer", header, value)
				}
			}
		})
	}

	t.Run("a member named after the status went out", func(t *testing.T) {
		response, problems, aborted := serve(func(w http.ResponseWriter, r *http.Request) {
			writeHeaders(w)
			asof.LeaveOut(r.Context(), "/route_status")
			_, _ = w.Write([]byte(presentBody))
		})
		if aborted != http.ErrAbortHandler {
			t.Errorf("the end of the response panicked with %v, want http.ErrAbortHandler, which drops the connection", aborted)
		}
		if len(problems) != 1 || !strings.Contains(problems[0], "/route_status") {
			t.Errorf("the writer reported %q, want one problem naming /route_status", problems)
		}
		if response.Body.Len() != 0 {
			t.Errorf("the writer sent %q after the refusal, want none of the handler's body", response.Body.String())
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestAPastTimeReadStoresNoDisplayTrees(t *testing.T) {
	t.Parallel()
	logs, logger := apitest.ServerLog()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Logger: logger})
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": "ASTR", "name": "Trees at a cut"}, "alice")
	issue := apitest.AsOfIssue(t, handler, map[string]any{"project": "ASTR", "title": "A thread read with its trees"})
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "A comment whose **tree** no read stored."}, "alice")
	testserver.SettleServed(t, served)
	cut := apitest.DatabaseCut(t, database)
	if _, err := database.Pool.Exec(t.Context(), `delete from text_trees`); err != nil {
		t.Fatalf("forget the stored trees: %v", err)
	}

	mark := logs.Len()
	target := "/api/v1/issues/" + issue.Key + "/comments"
	answer := apitest.TreesRequest(t, handler, testserver.WithAsOf(t, target, cut), true)
	if _, drawn := apitest.ValueAt(t, answer, "0.body_tree"); !drawn {
		t.Fatalf("GET %s as of the cut with Dispatch-Trees draws no tree: %s", target, answer.Body.String())
	}
	api.ServerDetachedForTest(served).Wait()
	if logged := logs.String()[mark:]; strings.Contains(logged, "store display trees failed") {
		t.Errorf("the read at the cut tried to store its display trees:\n%s", logged)
	}
}

type pathRows struct{ project, issue, artifact, slug, number, comment, message, ask string }

func (rows pathRows) path(pattern string) string {
	return strings.NewReplacer("/projects/{key}", "/projects/"+rows.project, "/issues/{key}", "/issues/"+rows.issue,
		"/artifacts/{id}", "/artifacts/"+rows.artifact, "/artifacts/{slug}", "/artifacts/"+rows.slug, "/versions/{number}", "/versions/"+rows.number,
		"/comments/{id}", "/comments/"+rows.comment, "/messages/{id}", "/messages/"+rows.message, "/asks/{id}", "/asks/"+rows.ask).Replace(pattern)
}

func (rows pathRows) unnamed(body string) string {
	return strings.NewReplacer(rows.project, "<project>", rows.issue, "<issue>", rows.artifact, "<artifact>", rows.slug, "<slug>",
		rows.comment, "<comment>", rows.message, "<message>", rows.ask, "<ask>", "version "+rows.number, "version <number>").Replace(body)
}

func TestARowMadeAfterTheCutReadsAsOneThatDoesNotExist(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	upload := func(owner, name, text string) model.Artifact {
		return apitest.AsOfUpload(t, rig.Handler, "/api/v1/"+owner, name, "# Notes\n\n"+text+"\n")
	}
	write := func(issue, kind string, body map[string]any) string {
		return apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, apitest.AsOfWrite(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/"+kind, body, apitest.BrokerTestPerson)).ID
	}
	made := func(project, title string) pathRows {
		rows := pathRows{project: project, issue: rig.Issue(t, apitest.BrokerTestProject, title, nil), number: "1"}
		document := upload("projects/"+project, "notes.md", "The first text.")
		if linked := upload("issues/"+rows.issue, "notes.md", "The first text."); linked.Slug != document.Slug {
			t.Fatalf("the issue's document has the slug %s and the project's %s, want one slug for both paths", linked.Slug, document.Slug)
		}
		rows.artifact, rows.slug = document.ID, document.Slug
		rows.comment = write(rows.issue, "comments", map[string]any{"body": "A comment."})
		rows.message = write(rows.issue, "messages", map[string]any{"body": "A message."})
		rows.ask = apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rows.issue+"/asks",
			map[string]any{"question": "Does it stand?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}})).ID
		return rows
	}

	before := made(apitest.BrokerTestProject, "Made before the cut")
	testserver.SettleServed(t, rig.Served)
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	apitest.AsOfWrite(t, rig.Handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": "LATER", "name": "Made after the cut"}, apitest.BrokerTestPerson)
	after := made("LATER", "Made after the cut")
	missing := pathRows{project: "NEVER", issue: apitest.MissingIssue, artifact: uuid.NewString(), slug: after.slug, number: after.number,
		comment: uuid.NewString(), message: uuid.NewString(), ask: uuid.NewString()}
	within, withinMissing := before, before
	within.slug, within.number = upload("issues/"+before.issue, "later.md", "A later document.").Slug, "2"
	upload("projects/"+before.project, "later.md", "A later document.")
	upload("projects/"+before.project, "notes.md", "The second text.")
	within.message = write(before.issue, "messages", map[string]any{"body": "A later message."})
	withinMissing.slug, withinMissing.number, withinMissing.message = "never-md", "99", uuid.NewString()
	apitest.AsOfWrite(t, rig.Handler, http.MethodPatch, "/api/v1/artifacts/"+before.artifact, map[string]any{"name": "renamed.md"}, apitest.BrokerTestPerson)
	testserver.SettleServed(t, rig.Served)

	refusedBeforeTheRow := map[string]string{
		"GET /api/v1/issues/{key}/results":  "?at=" + apitest.HeadCommit,
		"GET /api/v1/issues/{key}/comments": "?order=newest",
		"GET /api/v2/issues/{key}":          "?include=legion",
	}
	for _, reader := range []struct {
		name, person string
		prepare      func(*testing.T)
	}{
		{name: "a caller who sees every row", person: apitest.BrokerTestPerson, prepare: func(*testing.T) {}},
		{name: "a caller with limited sight", person: apitest.UnlistedPerson, prepare: rig.MakePrivate},
	} {
		reader.prepare(t)
		read := func(target string) (int, string) {
			answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, testserver.WithAsOf(t, target, cut), nil, reader.person)
			return answer.Code, answer.Body.String()
		}
		walked := 0
		for _, route := range apptest.Table(false) {
			if _, addressed := core.SightRowsForTest[route.ProjectOf]; !testserver.RowAnswersAsOf(route) || !addressed || strings.Contains(route.Pattern, "{session_id}") {
				continue
			}
			name := route.Method + " " + route.Pattern
			if status, body := read(before.path(route.Pattern)); status != http.StatusOK {
				t.Errorf("%s by %s: a row that existed at the cut answers %d %s, want 200", name, reader.name, status, apitest.AbbreviateAnswer([]byte(body)))
			}
			forms := []string{""}
			if form, held := refusedBeforeTheRow[name]; held {
				forms = append(forms, form)
			}
			for _, form := range forms {
				for _, pair := range []struct {
					what        string
					later, none pathRows
				}{
					{"a row made after the cut", after, missing},
					{"a row made after the cut in one that existed at it", within, withinMissing},
				} {
					later, none := pair.later.path(route.Pattern), pair.none.path(route.Pattern)
					if strings.ContainsAny(later, "{}") {
						t.Fatalf("%s: the path %s names a row that this test makes none of", name, later)
					}
					if later == none {
						continue
					}
					laterStatus, laterBody := read(later + form)
					noneStatus, noneBody := read(none + form)
					if noneStatus/100 != 4 && strings.TrimSpace(noneBody) != "[]" {
						t.Errorf("GET %s by %s names no row and answers %d %s, want a refusal or an empty list", none+form, reader.name, noneStatus, noneBody)
					}
					if laterStatus != noneStatus || pair.later.unnamed(laterBody) != pair.none.unnamed(noneBody) {
						t.Errorf("%s%s by %s: %s answers %d %s\nand one that does not exist answers %d %s", name, form, reader.name, pair.what,
							laterStatus, strings.TrimSpace(laterBody), noneStatus, strings.TrimSpace(noneBody))
					}
				}
			}
			walked++
		}
		if walked == 0 {
			t.Fatal("no route that answers a past time names a row in its path, so this test proves nothing")
		}
		t.Logf("%s: read %d routes", reader.name, walked)
	}
}
