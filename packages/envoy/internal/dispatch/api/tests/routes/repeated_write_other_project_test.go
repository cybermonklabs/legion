//go:build testhooks

package routes_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var requestWords = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9_-]*`)

const namedRows = `with documents as (
		select a.id, coalesce(a.project_key, i.project_key) as project from artifacts a left join issues i on i.key = a.issue_key
	), named(name, project) as (
		select p.key, p.key from projects p
		union all select i.key, i.project_key from issues i
		union all select i.title, i.project_key from issues i
		union all select d.id::text, d.project from documents d
		union all select k.id::text, coalesce(i.project_key, d.project) from asks k
			left join issues i on i.key = k.issue_key left join documents d on d.id = k.artifact_id
		union all select c.id::text, coalesce(i.project_key, d.project) from comments c
			left join issues i on i.key = c.issue_key left join documents d on d.id = c.artifact_id
		union all select c.body, coalesce(i.project_key, d.project) from comments c
			left join issues i on i.key = c.issue_key left join documents d on d.id = c.artifact_id
		union all select m.id::text, i.project_key from messages m join issues i on i.key = m.issue_key
		union all select r.id::text, i.project_key from check_results r join issues i on i.key = r.issue_key
	)`

func projectsNamedIn(t *testing.T, database *store.Store, sent string) (projects []string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), namedRows+`
		select coalesce(array_agg(distinct project order by project), '{}') from named
		where project is not null and name = any($1::text[])`, requestWords.FindAllString(sent, -1)).Scan(&projects); err != nil {
		t.Fatalf("read the projects that the request names: %v", err)
	}
	return projects
}

func namesOnlyOutside(t *testing.T, database *store.Store, keep []string) (names []string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), namedRows+`
		select coalesce(array_agg(name), '{}') from (
			select name from named where length(name) > 3 group by name
			having bool_and(project is not null and project <> all($1::text[]))
		) outside`, keep).Scan(&names); err != nil {
		t.Fatalf("read the names of the rows of the other projects: %v", err)
	}
	return names
}

func holdsName(body []byte, name string) bool {
	return bytes.Contains(body, []byte(name)) &&
		regexp.MustCompile(`(^|[^A-Za-z0-9])`+regexp.QuoteMeta(name)+`($|[^A-Za-z0-9])`).Match(body)
}

func membersNaming(body []byte, name string) (members []string) {
	var object map[string]json.RawMessage
	if json.Unmarshal(body, &object) != nil {
		if holdsName(body, name) {
			return []string{""}
		}
		return nil
	}
	for member, value := range object {
		if holdsName(value, name) {
			members = append(members, member)
		}
	}
	slices.Sort(members)
	return members
}

func repeatSeeingOnly(t *testing.T, database *store.Store, keep []string, sent string,
	repeat func() *httptest.ResponseRecorder, fresh func() []byte,
) *httptest.ResponseRecorder {
	t.Helper()
	names, written := namesOnlyOutside(t, database, keep), countWritten(t, database)
	var before []byte
	if err := database.Pool.QueryRow(t.Context(),
		`select jsonb_object_agg(key, jsonb_build_array(owner, visibility)) from projects`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, database, "every other project a stranger's", `update projects
		set owner = 'stranger@example.com', visibility = 'private' where key <> all($1::text[])`, keep)
	defer apitest.SeedExec(t, database, "every project as it was", `update projects p
		set owner = held.value->>0, visibility = held.value->>1 from jsonb_each($1::jsonb) held where held.key = p.key`, string(before))
	again := repeat()
	if after := countWritten(t, database); after != written {
		t.Errorf("the repeat wrote: %s, before it %s", after, written)
	}
	var shown []byte
	if fresh != nil {
		shown = fresh()
	}
	for _, name := range names {
		for _, member := range membersNaming(again.Body.Bytes(), name) {
			if fresh == nil && holdsName([]byte(sent), name) || fresh != nil && slices.Contains(membersNaming(shown, name), member) {
				continue
			}
			t.Errorf("the repeat names %q of a project that its caller no longer sees in %q: %d %s\nwhile a fresh read answers %s",
				name, member, again.Code, again.Body.String(), shown)
		}
	}
	return again
}

func requestText(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest, request testserver.TourRequest, key string) string {
	t.Helper()
	sending := tour.Request(t, route, request, key)
	sent := sending.URL.String()
	if sending.Body != nil {
		var body bytes.Buffer
		if _, err := body.ReadFrom(sending.Body); err != nil {
			t.Fatal(err)
		}
		sent += body.String()
	}
	return sent
}

const otherProjectWalkParts = 4

var otherProjectWalkChecks = []string{"POST /api/v2/issues", "POST /api/v2/issues/{key}/comments"}

func walkWithOtherProjectsHidden(t *testing.T, part int) {
	tour := witnessedTour(t)
	sentByALogin, walking, walked := map[string]bool{}, map[string]bool{}, map[string]bool{}
	at := 0
	for _, step := range testserver.TourSteps() {
		route := tour.StepRoute(t, step)
		if !usecases.KeyedMethodForTest(route) {
			continue
		}
		at++
		write := route.Method + " " + route.Pattern
		if at%otherProjectWalkParts != part%otherProjectWalkParts {
			if slices.Contains(otherProjectWalkChecks, write) && !sentByALogin[write] {
				_, request := step.SetupMethod(t, tour)
				sentByALogin[write] = request.As.Login != ""
			}
			continue
		}
		t.Run(step.NameMethod(), func(t *testing.T) {
			tour, request := step.SetupMethod(t, tour)
			if request.As.Login == "" {
				return
			}
			sentByALogin[write], walking[write] = true, true
			key := uuid.NewString()
			requireWritten(t, "the first send", tour.Send(t, route, request, key), step.Status)
			settleWrites(t, tour.Served)
			sent := requestText(t, tour, route, request, key)
			own := projectsNamedIn(t, tour.Database, sent)
			if len(own) == 0 {
				return
			}
			walked[write] = true
			again := repeatSeeingOnly(t, tour.Database, own, sent, func() *httptest.ResponseRecorder { return tour.Send(t, route, request, key) }, nil)
			if strings.HasSuffix(route.Pattern, "/dry-run") {
				if !apitest.Replayed(again) || again.Code != step.Status || !strings.Contains(again.Body.String(), contracts.IdempotencyAnswerNotKept) {
					t.Errorf("the repeat of a dry run answers %d %s, want %s at %d, since its check can stand on a parent in a project that its caller no longer sees",
						again.Code, again.Body.String(), contracts.IdempotencyAnswerNotKept, step.Status)
				}
			} else if !isKeptAnswer(again, step.Status) {
				t.Errorf("the repeat answers %d %s, want the kept %d", again.Code, again.Body.String(), step.Status)
			}
		})
	}
	for _, write := range otherProjectWalkChecks {
		if !sentByALogin[write] {
			t.Errorf("the tour sends no keyed %s with a login: the walk doesn't hold it", write)
		}
		if walking[write] && !walked[write] {
			t.Errorf("the walk kept no project of %s in sight", write)
		}
	}
}

func memberOrder(t *testing.T, body []byte) (names []string) {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(body))
	if _, err := decoder.Token(); err != nil {
		t.Fatalf("read an answer's members: %v\n%s", err, body)
	}
	for decoder.More() {
		name, err := decoder.Token()
		if err != nil {
			t.Fatalf("read an answer's members: %v\n%s", err, body)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			t.Fatalf("read an answer's members: %v\n%s", err, body)
		}
		names = append(names, name.(string))
	}
	return names
}

func firstRow(t *testing.T, body []byte) []byte {
	t.Helper()
	var plan struct{ Rows []json.RawMessage }
	if err := json.Unmarshal(body, &plan); err != nil || len(plan.Rows) == 0 {
		t.Fatalf("the answer holds no row (%v): %s", err, body)
	}
	return plan.Rows[0]
}

func firstRowOrder(t *testing.T, body []byte) []string {
	t.Helper()
	return memberOrder(t, firstRow(t, body))
}

func firstRowReason(t *testing.T, body []byte) string {
	t.Helper()
	var row struct {
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(firstRow(t, body), &row); err != nil {
		t.Fatalf("read the reason of the answer's first row: %v\n%s", err, body)
	}
	return row.Reason
}

const hideProjectOfIssue = `update projects set owner = 'stranger@example.com', visibility = 'private' where key = split_part($1, '-', 1)`

func hideProjectOf(t *testing.T, database *store.Store, issue string) {
	t.Helper()
	apitest.SeedExec(t, database, "the project of "+issue+" is a stranger's", hideProjectOfIssue, issue)
}

type keyedReview struct {
	w      testserver.CommandWitness
	path   string
	plan   goingplan.Plan
	review []byte
	key    string
	first  *httptest.ResponseRecorder
}

func rejectUnderKey(t *testing.T, w testserver.CommandWitness, path string) keyedReview {
	t.Helper()
	plan := w.ReadPlan(t, path)
	review, err := json.Marshal(map[string]any{"decision": "reject", "plan": plan.Number, "version": plan.Version})
	if err != nil {
		t.Fatal(err)
	}
	kept := keyedReview{w: w, path: path, plan: plan, review: review, key: uuid.NewString()}
	kept.first = kept.send(false)
	requireWritten(t, "reject the plan", kept.first, http.StatusOK)
	return kept
}

func (k keyedReview) send(prefer bool) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPut, k.path+"/plan-review", bytes.NewReader(k.review))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(contracts.IdempotencyKeyHeader, k.key)
	if prefer {
		request.Header.Set("Prefer", core.RecipientPreference)
	}
	answer := httptest.NewRecorder()
	k.w.Alice.ServeHTTP(answer, request)
	return answer
}

func (k keyedReview) again() *httptest.ResponseRecorder {
	return k.send(false)
}

func (k keyedReview) read(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, k.w.Alice, http.MethodGet, k.path+"/plan", nil, "")
}

func (k keyedReview) notesNoProject(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, k.w.Db, "the run notes no project", `update going_runs set copied_project_keys = '{}' where id = $1::uuid`, k.plan.Run)
}

func proposeParentMove(t *testing.T, w testserver.CommandWitness, issue, parent string) string {
	t.Helper()
	apitest.RequireCommandStatus(t, "put "+issue+" under "+parent, apitest.DispatchRequest(t, w.Alice, http.MethodPatch,
		"/api/v2/issues/"+issue, map[string]string{"parent": parent}, ""), http.StatusOK)
	harbour := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/issues", map[string]string{
		"project": apitest.CommandWitnessProject, "title": "Harbour route",
	}, "")
	apitest.RequireCommandStatus(t, "file the harbour route", harbour, http.StatusCreated)
	change := agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: apitest.CommandJSON(t, map[string]string{
		"issue": issue, "parent": apitest.DecodeBody[struct{ Key string }](t, harbour).Key,
	})}
	path, _ := w.Propose(t, "Move the ferry route under the harbour route", change)
	return path
}

func changeAtTheJudgesRunRead(t *testing.T, gate *storetest.StatementGate, database *store.Store, sql string, args ...any) (ran func()) {
	var err error
	read := false
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "from going_runs r where") && calledFrom("going.(*Server).authorizeStoredGoingPlan")
	}, func(context.Context, *pgx.Conn) {
		read = true
		_, err = database.Pool.Exec(t.Context(), sql, args...)
	})
	return func() {
		t.Helper()
		if !read {
			t.Fatal("the route's judge read no run")
		}
		if err != nil {
			t.Fatalf("change what the person sees as the repeat reads the run: %v", err)
		}
	}
}

func calledFrom(function string) bool {
	callers := make([]uintptr, 64)
	frames := runtime.CallersFrames(callers[:runtime.Callers(2, callers)])
	for {
		frame, more := frames.Next()
		if strings.HasSuffix(frame.Function, function) {
			return true
		}
		if !more {
			return false
		}
	}
}

// TestARepeatNamesNoOtherProjectThatItsCallerNoLongerSees1 and the three tests after it each walk a quarter of the
// tour's keyed writes as TestARepeatAnswersAsAFreshWriteOnceItsProjectIsHidden does, but hide only the projects that a
// request does not name. Its own project stays in its caller's sight, so the repeat passes every check of that project,
// and it must still name no row of the others that the request does not send. The repeat of a result's dry run is
// withheld instead of kept: its check can stand on the issue's parent, in a project that its caller no longer sees, and
// its answer does not say where.
func TestARepeatNamesNoOtherProjectThatItsCallerNoLongerSees1(t *testing.T) {
	t.Parallel()
	walkWithOtherProjectsHidden(t, 1)
}

func TestARepeatNamesNoOtherProjectThatItsCallerNoLongerSees2(t *testing.T) {
	t.Parallel()
	walkWithOtherProjectsHidden(t, 2)
}

func TestARepeatNamesNoOtherProjectThatItsCallerNoLongerSees3(t *testing.T) {
	t.Parallel()
	walkWithOtherProjectsHidden(t, 3)
}

func TestARepeatNamesNoOtherProjectThatItsCallerNoLongerSees4(t *testing.T) {
	t.Parallel()
	walkWithOtherProjectsHidden(t, 4)
}

// TestARepeatedReviewNamesNoIssueThatItsPersonNoLongerSees keeps a review, by a run that notes no project, that
// names an issue of another project in its titles and in the reason of a row, whose landing tells that reason too.
// Once that project is a stranger's, the run still stands, and the repeat tells the row's reason as a
// fresh read of the plan tells it, and leaves out the issue's title.
func TestARepeatedReviewNamesNoIssueThatItsPersonNoLongerSees(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original chart")
	other := testserver.CreateTestIssue(t, w.Bob, "VAULT", "Private chart")
	path, _ := w.Propose(t, "Rename the chart", apitest.E4Rename(t, issue, "Renamed chart"))
	review := rejectUnderKey(t, w, path)
	review.notesNoProject(t)
	read := func() []byte {
		return review.read(t).Body.Bytes()
	}
	whole, needs := review.first.Body.String(), `"needs":[]`
	if !strings.Contains(whole, `"write_recipients"`) || !strings.Contains(whole, `"titles":{`) || !strings.Contains(whole, needs) {
		t.Fatalf("the review answers no recipients, titles or row needs: %s", whole)
	}
	reason := fmt.Sprintf("would create a cycle: %s, %s, %s", issue, other, issue)
	landed, err := json.Marshal(agentwire.CallAnswer{Status: http.StatusConflict, Body: fmt.Appendf(nil, `{"message":%q}`, reason)})
	if err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, w.Db, "the row's landing, refused in words that name an issue of another project",
		`insert into going_plan_landings (run_id, plan, row, step, call, answer) values ($1::uuid, $2, $3, 1, 1, $4::jsonb)`,
		review.plan.Run, review.plan.Number, review.plan.Rows[0].Number, string(landed))
	if told := firstRowReason(t, read()); told != reason {
		t.Fatalf("while the other project is public, a fresh read of the plan tells the row's reason %q, want the landing's %q", told, reason)
	}
	held := strings.Replace(strings.Replace(whole, `"titles":{`, fmt.Sprintf(`"titles":{%q:"Private chart",`, other), 1),
		needs, needs+fmt.Sprintf(`,"reason":%q`, reason), 1)
	apitest.SeedExec(t, w.Db, "the kept review names an issue of another project and its title",
		`update request_keys set response = convert_to($2, 'UTF8') where idempotency_key like '%' || $1`, review.key, held)
	if again := review.again(); !isKeptAnswer(again, http.StatusOK) || !apitest.JsonEqual(t, again.Body.Bytes(), held) {
		t.Fatalf("while the other project is public, the repeat answers %d %s, want the kept review %s", again.Code, again.Body.String(), held)
	}
	var shown []byte
	again := repeatSeeingOnly(t, w.Db, []string{apitest.CommandWitnessProject}, "", review.again, func() []byte {
		shown = read()
		return shown
	})
	told := firstRowReason(t, shown)
	if told == reason {
		t.Fatalf("once the other project is a stranger's, a fresh read of the plan still tells the row's reason %q", told)
	}
	if !isKeptAnswer(again, http.StatusOK) {
		t.Fatalf("the repeat answers %d %s, want the kept review", again.Code, again.Body.String())
	}
	if got := firstRowReason(t, again.Body.Bytes()); got != told {
		t.Errorf("the repeat tells the row's reason %q, want the fresh read's %q", got, told)
	}
	if want := strings.Replace(whole, needs, needs+fmt.Sprintf(`,"reason":%q`, told), 1); again.Body.String() != want {
		t.Errorf("the repeat answers %q\nwant the kept review without the other project's issue, in the kept answer's order and with its end: %q", again.Body.String(), want)
	}
}

// TestACutRepeatedReviewCarriesWhatEveryRepeatCarries repeats a review, by a run that notes no project,
// whose kept answer names an issue of another project and holds headers of its own, first while that project
// is public and then once it is a stranger's, each time with and without the preference for the write's recipients.
// The cut repeat carries what the uncut one carries: the kept headers, the same Vary fields, the length of its own body
// and the same form for the preference. Of the answer, only the members that the cut changed differ, and of its row
// only the reason.
func TestACutRepeatedReviewCarriesWhatEveryRepeatCarries(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original chart")
	other := testserver.CreateTestIssue(t, w.Bob, "VAULT", "Private chart")
	path, _ := w.Propose(t, "Rename the chart", apitest.E4Rename(t, issue, "Renamed chart"))
	review := rejectUnderKey(t, w, path)
	review.notesNoProject(t)
	whole, needs := review.first.Body.String(), `"needs":[]`
	if !strings.Contains(whole, `"titles":{`) || !strings.Contains(whole, needs) {
		t.Fatalf("the review answers no titles or row needs: %s", whole)
	}
	held := strings.Replace(strings.Replace(whole, `"titles":{`, fmt.Sprintf(`"titles":{%q:"Private chart",`, other), 1),
		needs, needs+fmt.Sprintf(`,"reason":"would create a cycle: %s, %s, %s"`, issue, other, issue), 1)
	apitest.SeedExec(t, w.Db, "the kept review names an issue of another project and holds headers of its own",
		`update request_keys set response = convert_to($2, 'UTF8'), headers = headers || $3::jsonb where idempotency_key like '%' || $1`,
		review.key, held, http.Header{"Cache-Control": {"no-store"}, "Content-Length": {strconv.Itoa(len(held))}})
	uncut := map[bool]*httptest.ResponseRecorder{}
	for _, prefer := range []bool{false, true} {
		again := review.send(prefer)
		if !isKeptAnswer(again, http.StatusOK) || !apitest.JsonEqual(t, again.Body.Bytes(), held) || again.Result().Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("while the other project is public, the repeat with the preference %t answers %d %v %s, want the kept review and its headers %s",
				prefer, again.Code, again.Result().Header, again.Body.String(), held)
		}
		uncut[prefer] = again
	}
	hideProjectOf(t, w.Db, other)
	for _, prefer := range []bool{false, true} {
		kept, again := uncut[prefer], review.send(prefer)
		if !isKeptAnswer(again, http.StatusOK) || holdsName(again.Body.Bytes(), other) {
			t.Errorf("the repeat with the preference %t answers %d %s, want the kept review without %s", prefer, again.Code, again.Body.String(), other)
			continue
		}
		if got, want := again.Result().Header.Values("Vary"), kept.Result().Header.Values("Vary"); !slices.Equal(got, want) {
			t.Errorf("the cut repeat with the preference %t varies on %q, want the uncut repeat's %q", prefer, got, want)
		}
		for name, answer := range map[string]*httptest.ResponseRecorder{"cut": again, "uncut": kept} {
			if length := answer.Result().Header.Get("Content-Length"); length != strconv.Itoa(answer.Body.Len()) {
				t.Errorf("the %s repeat with the preference %t says Content-Length %q of a body of %d bytes", name, prefer, length, answer.Body.Len())
			}
		}
		got, want := again.Result().Header.Clone(), kept.Result().Header.Clone()
		got.Del("Content-Length")
		want.Del("Content-Length")
		if !maps.EqualFunc(got, want, slices.Equal[[]string]) {
			t.Errorf("the cut repeat with the preference %t has the headers %v, want the uncut repeat's %v", prefer, got, want)
		}
		if differing := membersThatDiffer(t, kept.Body.Bytes(), again.Body.Bytes()); !slices.Equal(differing, []string{"rows", "titles"}) {
			t.Errorf("the cut repeat with the preference %t differs from the uncut one in %q, want the cut members rows and titles alone:\n%s\n%s",
				prefer, differing, again.Body.String(), kept.Body.String())
		}
		if differing := membersThatDiffer(t, firstRow(t, kept.Body.Bytes()), firstRow(t, again.Body.Bytes())); !slices.Equal(differing, []string{"reason"}) {
			t.Errorf("the cut repeat's row with the preference %t differs from the uncut one's in %q, want its reason alone", prefer, differing)
		}
	}
}

// TestARepeatedReviewWhoseTargetIsHiddenAnswersAsAFreshRead reviews a rename of an issue by a run that notes no project,
// asked on no page. Once the issue's project is a stranger's, the run still stands and a fresh
// read of the plan answers that the run has no plan, and so must the repeat, with nothing of the kept review.
func TestARepeatedReviewWhoseTargetIsHiddenAnswersAsAFreshRead(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original chart")
	path, _ := w.Propose(t, "Rename the chart", apitest.E4Rename(t, issue, "Renamed chart"))
	review := rejectUnderKey(t, w, path)
	review.notesNoProject(t)
	hideProjectOf(t, w.Db, issue)
	fresh := review.read(t)
	read, _ := testserver.RefusalOf(t, fresh)
	if fresh.Code != http.StatusNotFound || read != apicode.GoingPlanNotFound.Name() {
		t.Fatalf("once the review's target is hidden, a fresh read of the plan answers %d %s, want 404 %s", fresh.Code, fresh.Body.String(), apicode.GoingPlanNotFound.Name())
	}
	again := review.again()
	if repeated, _ := testserver.RefusalOf(t, again); again.Code != fresh.Code || repeated != read || holdsName(again.Body.Bytes(), issue) {
		t.Errorf("the repeat answers %d %s, want what a fresh read of the plan answers: %d %s", again.Code, again.Body.String(), fresh.Code, fresh.Body.String())
	}
}

// TestARepeatedReviewRefusesAnEndedSignInBeforeAHiddenTarget repeats a review of a run that notes no project, and as the
// route's judge reads the run, its person signs in again elsewhere and the project of the review's target becomes a
// stranger's. The judge checks the sign-in before the rows, so the repeat answers that the sign-in no longer stands,
// not that the plan is missing.
func TestARepeatedReviewRefusesAnEndedSignInBeforeAHiddenTarget(t *testing.T) {
	t.Parallel()
	gate, database := storetest.NewStatementGate(), storetest.Open(t)
	w := testserver.NewCookieCommandWitnessOn(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, gate)})
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original chart")
	path, _ := w.Propose(t, "Rename the chart", apitest.E4Rename(t, issue, "Renamed chart"))
	review := rejectUnderKey(t, w, path)
	review.notesNoProject(t)
	ran := changeAtTheJudgesRunRead(t, gate, database, `with signed_in_again as (
			update user_sessions set generation = generation + 1 where login = $2
		) `+hideProjectOfIssue, issue, apitest.CommandWitnessAlice)
	again := review.again()
	ran()
	if refused, _ := testserver.RefusalOf(t, again); again.Code != http.StatusForbidden || refused != apicode.OAuthScopeRequired.Name() {
		t.Errorf("the repeat answers %d %s, want 403 %s", again.Code, again.Body.String(), apicode.OAuthScopeRequired.Name())
	}
}

// TestARepeatedReviewOfARunItsPersonNoLongerSeesAnswersAsAFreshRead reviews the plan of a run asked on an issue's page,
// whose row changes that issue. Once the issue's project is a stranger's, a fresh read of the plan answers that there
// is no such run, and so must the repeat, not that the run has no plan to review.
func TestARepeatedReviewOfARunItsPersonNoLongerSeesAnswersAsAFreshRead(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original chart")
	path, _ := w.ProposeAsked(t, going.GoingRunInputForTest{Words: "Rename the chart", Context: &going.GoingContextInputForTest{Issue: issue}},
		apitest.E4Rename(t, issue, "Renamed chart"))
	review := rejectUnderKey(t, w, path)
	first := review.first
	if again := review.again(); !isKeptAnswer(again, http.StatusOK) || !apitest.JsonEqual(t, again.Body.Bytes(), first.Body.String()) {
		t.Fatalf("while the run's issue is in sight, the repeat answers %d %s, want the kept review %s", again.Code, again.Body.String(), first.Body.String())
	}
	hideProjectOf(t, w.Db, issue)
	fresh := review.read(t)
	read, _ := testserver.RefusalOf(t, fresh)
	if fresh.Code != http.StatusNotFound || read != apicode.GoingRunNotFound.Name() {
		t.Fatalf("once the run's issue is hidden, a fresh read of the plan answers %d %s, want 404 %s", fresh.Code, fresh.Body.String(), apicode.GoingRunNotFound.Name())
	}
	again := review.again()
	if repeated, _ := testserver.RefusalOf(t, again); again.Code != fresh.Code || repeated != read {
		t.Errorf("the repeat answers %d %s, want what a fresh read of the plan answers: %d %s", again.Code, again.Body.String(), fresh.Code, fresh.Body.String())
	}
}

func limitedMembersReport(t *testing.T) (send func() *httptest.ResponseRecorder, hide func()) {
	t.Helper()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	api.ServerDepsForTest(rig.Served).ResolveWriteDestinations = func(context.Context, func() context.Context, []int64) ([]model.WriteEventDestinations, error) {
		return nil, nil
	}
	fixture := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "A limited member's session")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "restricted", "")
	caller := testserver.NewBrokerCaller(t)
	const token = "a-limited-members-session-token"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	asker := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
	asked := testserver.SeedUnsubscribeEvent(t, rig.Database, core.IssueOwnerForTest(fixture.Issue), "subscription.removed", asker,
		model.SubscriptionRemovedEventPayload{SessionID: apitest.BrokerTestSession, By: asker, Topics: []string{contracts.LegacyDispatchIssueSubject(fixture.Issue, ">")}},
		time.Time{})
	path, key := fmt.Sprintf("/api/v2/agents/%s/unsubscribe-requests/dispatch-%d/report", apitest.BrokerTestSession, asked.ID), uuid.NewString()
	send = func() *httptest.ResponseRecorder {
		report := caller.Presenting(t, http.MethodPut, path, token, nil)
		report.Header.Set(contracts.IdempotencyKeyHeader, key)
		report.Header.Set("Prefer", core.RecipientPreference)
		return rig.Serve(report)
	}
	return send, func() { hideProjectOf(t, rig.Database, fixture.Issue) }
}

func TestARepeatByALimitedMemberKeepsTheKnownAndEventIDsOfTheFirstAnswer(t *testing.T) {
	t.Parallel()
	send, _ := limitedMembersReport(t)
	first := send()
	requireWritten(t, "report the unsubscribe request", first, http.StatusOK)
	if recipients := audienceOf(t, first); len(recipients.EventIDs) == 0 {
		t.Fatalf("the report's recipients are %+v, want the id of its event: %s", recipients, first.Body.String())
	}
	again := send()
	if differing := membersThatDiffer(t, first.Body.Bytes(), again.Body.Bytes()); !isKeptAnswer(again, http.StatusOK) || len(differing) != 0 {
		t.Errorf("the repeat answers %d %s, which differs from the first answer in %q: %s", again.Code, again.Body.String(), differing, first.Body.String())
	}
}

func TestAWritesAnswerNamesTheEventsThatItsCallerSeesWhenItIsGiven(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		sees bool
	}{
		{"a member who does not see the project", false},
		{"a member who sees the project at the first answer and not at the repeat", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			send, hide := limitedMembersReport(t)
			if !row.sees {
				hide()
			}
			first := send()
			requireWritten(t, "report the unsubscribe request", first, http.StatusOK)
			if recipients := audienceOf(t, first); (len(recipients.EventIDs) != 0) != row.sees {
				t.Errorf("the first answer names the events %v, want its event named: %t", recipients.EventIDs, row.sees)
			}
			hide()
			again := send()
			if recipients := audienceOf(t, again); !isKeptAnswer(again, http.StatusOK) || len(recipients.EventIDs) != 0 {
				t.Errorf("the repeat answers %d %s, want the kept answer, which names no event", again.Code, again.Body.String())
			}
		})
	}
}

// TestARepeatedReviewAnswersAsAFreshReadOnceAShownParentIsHidden reviews, by a run that notes no project, a change of an
// issue's parent away from an issue of another project, which the row shows as its value before. Once that project is
// a stranger's, the run still stands, a fresh read of the plan shows the row without it, and so must the repeat, not
// answer that the plan is missing.
func TestARepeatedReviewAnswersAsAFreshReadOnceAShownParentIsHidden(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry route")
	hidden := testserver.CreateTestIssue(t, w.Bob, "VAULT", "Private route")
	path := proposeParentMove(t, w, issue, hidden)
	review := rejectUnderKey(t, w, path)
	review.notesNoProject(t)
	first := review.first
	if !strings.Contains(first.Body.String(), `"parent":"`+hidden+`"`) {
		t.Fatalf("the review shows no parent %s before the change: %s", hidden, first.Body.String())
	}
	if again := review.again(); !isKeptAnswer(again, http.StatusOK) || !apitest.JsonEqual(t, again.Body.Bytes(), first.Body.String()) {
		t.Fatalf("while the other project is public, the repeat answers %d %s, want the kept review %s", again.Code, again.Body.String(), first.Body.String())
	}
	var shown []byte
	again := repeatSeeingOnly(t, w.Db, []string{apitest.CommandWitnessProject}, "", review.again, func() []byte {
		shown = review.read(t).Body.Bytes()
		return shown
	})
	differing := slices.DeleteFunc(membersThatDiffer(t, shown, again.Body.Bytes()), func(member string) bool { return member == "write_recipients" })
	if !isKeptAnswer(again, http.StatusOK) || len(differing) != 0 {
		t.Errorf("the repeat answers %d %s, want what a fresh read of the plan answers then: %s", again.Code, again.Body.String(), shown)
	}
	if got, want := memberOrder(t, again.Body.Bytes()), memberOrder(t, first.Body.Bytes()); !slices.Equal(got, want) {
		t.Errorf("the repeat's members stand in the order %q, want the kept answer's %q", got, want)
	}
	if got, want := firstRowOrder(t, again.Body.Bytes()), firstRowOrder(t, first.Body.Bytes()); !slices.Equal(got, want) {
		t.Errorf("the repeat's row members stand in the order %q, want the kept answer's %q", got, want)
	}
}

// TestARepeatedReviewReadsWhatItsPersonSeesOnceItHasReadTheRun reviews, by a run that notes no project, a change of an
// issue's parent away from an issue of VAULT, which the row shows as its value before with its title, while its person
// sees VAULT and not ANNEX. As the route's judge reads the run, she loses VAULT and gains ANNEX. The judge reads what
// she sees after it reads the run, as a fresh read of the plan does, so the repeat names neither that parent nor its
// title.
func TestARepeatedReviewReadsWhatItsPersonSeesOnceItHasReadTheRun(t *testing.T) {
	t.Parallel()
	gate, database := storetest.NewStatementGate(), storetest.Open(t)
	w := testserver.NewCookieCommandWitnessOn(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, gate)})
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry route")
	lost := testserver.CreateTestIssue(t, w.Bob, "VAULT", "Private route")
	hideProjectOf(t, w.Db, testserver.CreateTestIssue(t, w.Bob, "ANNEX", "Annex route"))
	const title = "Private route"
	review := rejectUnderKey(t, w, proposeParentMove(t, w, issue, lost))
	if first := review.first.Body.Bytes(); !holdsName(first, lost) || !bytes.Contains(first, []byte(title)) {
		t.Fatalf("the review shows no parent %s with its title before the change: %s", lost, first)
	}
	review.notesNoProject(t)
	ran := changeAtTheJudgesRunRead(t, gate, database, `update projects
		set owner = case key when 'VAULT' then 'stranger@example.com' else $1 end, visibility = 'private'
		where key in ('VAULT', 'ANNEX')`, apitest.CommandWitnessAlice)
	again := review.again()
	ran()
	shown := review.read(t).Body.Bytes()
	if holdsName(shown, lost) || bytes.Contains(shown, []byte(title)) {
		t.Fatalf("once she sees ANNEX and not VAULT, a fresh read of the plan still names %s or its title: %s", lost, shown)
	}
	if !isKeptAnswer(again, http.StatusOK) || holdsName(again.Body.Bytes(), lost) || bytes.Contains(again.Body.Bytes(), []byte(title)) {
		t.Errorf("the repeat answers %d %s, want the kept review without %s and its title, as a fresh read of the plan answers: %s",
			again.Code, again.Body.String(), lost, shown)
	}
	if differing := slices.DeleteFunc(membersThatDiffer(t, shown, again.Body.Bytes()), func(member string) bool { return member == "write_recipients" }); len(differing) != 0 {
		t.Errorf("the repeat differs from a fresh read of the plan in %q: %s\n%s", differing, again.Body.String(), shown)
	}
}

// TestARepeatedDefinitionAnswersAsAFreshReadOnceItsAskIsHidden repeats a definition of an ask's words after the ask's
// project became a stranger's: the kept definition names that ask's issue in its inputs and its side question, and the
// repeat must answer as a fresh read of the definition does.
func TestARepeatedDefinitionAnswersAsAFreshReadOnceItsAskIsHidden(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	steps := testserver.TourSteps()
	at := slices.IndexFunc(steps, func(step testserver.TourStep) bool { return step.NameMethod() == "POST /api/v2/definitions" })
	if at < 0 {
		t.Fatal("the tour defines no words")
	}
	route := tour.StepRoute(t, steps[at])
	tour, request := steps[at].SetupMethod(t, tour)
	key := uuid.NewString()
	first := tour.Send(t, route, request, key)
	requireWritten(t, "a definition", first, http.StatusCreated)
	defined := apitest.DecodeBody[struct {
		ID     string   `json:"id"`
		Inputs []string `json:"inputs"`
	}](t, first)
	named := slices.IndexFunc(defined.Inputs, func(input string) bool { return strings.HasPrefix(input, "issue:") })
	if named < 0 {
		t.Fatalf("the definition names no issue: %s", first.Body.String())
	}
	issue := strings.TrimPrefix(defined.Inputs[named], "issue:")
	if again := tour.Send(t, route, request, key); !isKeptAnswer(again, http.StatusCreated) || !apitest.JsonEqual(t,
		apitest.WithoutMembers(t, again.Body.Bytes(), steps[at].ReplayMoves), string(apitest.WithoutMembers(t, first.Body.Bytes(), steps[at].ReplayMoves))) {
		t.Fatalf("while the ask's project is public, the repeat answers %d %s, want the kept definition %s", again.Code, again.Body.String(), first.Body.String())
	}
	hideProjectOf(t, tour.Database, issue)
	again := tour.Send(t, route, request, key)
	fresh := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v2/definitions/"+defined.ID, nil, request.As.Login)
	repeated, _ := testserver.RefusalOf(t, again)
	read, _ := testserver.RefusalOf(t, fresh)
	if fresh.Code != http.StatusNotFound || again.Code != fresh.Code || repeated != read || strings.Contains(again.Body.String(), issue) {
		t.Errorf("the repeat answers %d %s, want what a fresh read of the definition answers: %d %s", again.Code, again.Body.String(), fresh.Code, fresh.Body.String())
	}
}

// TestARepeatedIssueWriteNamesNoHiddenBlockerThatAFreshReadLeavesOut creates an issue of the open project that waits
// on an issue of another, and writes the status of one, then makes the other project a stranger's: the repeat of each
// write names the blocker only where a fresh read of the issue does.
func TestARepeatedIssueWriteNamesNoHiddenBlockerThatAFreshReadLeavesOut(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "full", "")
	blocker := testserver.SeedProject(t, rig, repeatsHidden, "Hidden").Issue
	testserver.SeedProject(t, rig, repeatsOpen, "Open")
	blocked := func(title string) map[string]any {
		return map[string]any{"project": repeatsOpen, "title": title, "force": true, "blocked_by": []string{blocker}}
	}
	keyOf := func(answer *httptest.ResponseRecorder) string {
		return apitest.DecodeBody[struct {
			Key string `json:"key"`
		}](t, answer).Key
	}
	type write struct {
		name, path, issue string
		body              map[string]any
		status            int
	}
	var writes []write
	for _, version := range []string{"/api/v1", "/api/v2"} {
		writes = append(writes, write{name: "an issue on " + version, path: version + "/issues", body: blocked("Blocked work on " + version), status: http.StatusCreated})
	}
	statusIssue := apitest.CreatedIssue(t, "an issue whose status is written",
		apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues", blocked("Blocked status on /api/v2"), apitest.BrokerTestPerson)).Key
	writes = append(writes, write{name: "a status write on /api/v2", path: "/api/v2/issues/" + statusIssue + "/status-writes", issue: statusIssue, body: map[string]any{
		"status": "todo", "expected_sequence": apitest.ReadMarkedIssueState(t, rig.Database, statusIssue).LastSeq, "write_id": uuid.NewString(),
	}, status: http.StatusOK})
	for _, write := range writes {
		t.Run(write.name, func(t *testing.T) {
			key := uuid.NewString()
			send := func() *httptest.ResponseRecorder {
				return apitest.KeyedRequest(t, rig.Handler, http.MethodPost, write.path, write.body, apitest.BrokerTestPerson, key)
			}
			first := send()
			requireWritten(t, write.name, first, write.status)
			if !holdsName(first.Body.Bytes(), blocker) {
				t.Fatalf("the first answer names no blocker %s: %s", blocker, first.Body.String())
			}
			if again := send(); !isKeptAnswer(again, write.status) || !holdsName(again.Body.Bytes(), blocker) {
				t.Fatalf("while the blocker's project is public, the repeat answers %d %s, want the kept answer that names %s", again.Code, again.Body.String(), blocker)
			}
			issue := cmp.Or(write.issue, keyOf(first))
			again := repeatSeeingOnly(t, rig.Database, []string{repeatsOpen}, "", send, func() []byte {
				return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/issues/"+issue, nil, apitest.BrokerTestPerson).Body.Bytes()
			})
			if !isKeptAnswer(again, write.status) {
				t.Errorf("the repeat answers %d %s, want the kept answer", again.Code, again.Body.String())
			}
		})
	}
}
