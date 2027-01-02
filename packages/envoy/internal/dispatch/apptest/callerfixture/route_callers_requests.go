//go:build testhooks

package callerfixture

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

type CallerRequest func(t *testing.T, w *CallerWorld, mount CallerMount) func(t *testing.T) CallerBuilt

func (built *CallerBuilt) nameNewSession() string {
	session := "ses_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	built.Send.Target = strings.Replace(built.Send.Target, built.Target.Session, session, 1)
	built.Target.Session = session
	return session
}

func CallerRequests(t *testing.T, mounts []CallerMount) map[string]CallerRequest {
	t.Helper()
	requests := map[string]CallerRequest{}
	add := func(name string, request CallerRequest) {
		if _, twice := requests[name]; twice {
			t.Fatalf("callerRequests holds two requests for %s", name)
		}
		requests[name] = request
	}
	named, withCases := map[string][]string{}, map[string]bool{}
	for _, mount := range mounts {
		address := mount.Method + " " + mount.Pattern
		named[address] = append(named[address], mount.Name())
		if mount.At != nil {
			withCases[mount.At.Route.Method+" "+mount.At.Route.Pattern] = true
		}
	}
	for _, drives := range []map[string]apitest.RowDrive{routedrives.ReadRowDrives, apitest.GetWriteDrives} {
		for name, drive := range drives {
			if len(named[name]) == 0 {
				add(name, callerGET(drive))
			}
			for _, mount := range named[name] {
				add(mount, callerGET(drive))
			}
		}
	}
	written := CallerWrites()
	for name, request := range written {
		add(name, request)
	}
	for name, request := range callerRequestRows.All() {
		add(name, request)
		written[name] = nil
	}
	for name, step := range CallerTourWrites(testserver.TourSteps()) {
		if _, ok := written[name]; !ok && !withCases[name] {
			add(name, CallerTourWrite(step, name))
		}
	}
	for name, change := range callerRequestChanges.All() {
		build, ok := requests[name]
		if !ok {
			t.Fatalf("callerRequestChanges changes the request of %s, which has none", name)
		}
		requests[name] = change(build)
	}
	if build, ok := requests[CallerAgentMark]; ok {
		requests[CallerAgentMark] = func(t *testing.T, w *CallerWorld, m CallerMount) func(t *testing.T) CallerBuilt {
			made := build(t, w, m)
			takeBackFilledPairs(t, w)
			return func(t *testing.T) CallerBuilt {
				w.Tour.Project(t)
				built := made(t)
				session := built.nameNewSession()
				w.PlaceSession(t, session, built.Target.Project)
				return built
			}
		}
	}
	for _, name := range CallerIssueCreateMounts {
		if build, ok := requests[name]; ok {
			requests[name] = func(t *testing.T, w *CallerWorld, m CallerMount) func(t *testing.T) CallerBuilt {
				made := build(t, w, m)
				return func(t *testing.T) CallerBuilt {
					built := made(t)
					built.Send.BearerActor = true
					return built
				}
			}
		}
	}
	for _, name := range CallerSessionAnswersMounts {
		if build, ok := requests[name]; ok {
			requests[name] = func(t *testing.T, w *CallerWorld, m CallerMount) func(t *testing.T) CallerBuilt {
				made := build(t, w, m)
				return func(t *testing.T) CallerBuilt {
					built := made(t)
					session := built.nameNewSession()
					if _, err := access.TieSession(t.Context(), w.Database.Pool, session, apitest.DrivePerson, access.ProofHeld); err != nil {
						t.Fatalf("tie %s to a person who is no caller's: %v", session, err)
					}
					return built
				}
			}
		}
	}
	if missing, stray := DealCallerRequests(requests, mounts); len(missing)+len(stray) > 0 {
		t.Fatalf("callerRequests holds no request for %d mounts:\n\t%s\nand requests for %d names no server mounts:\n\t%s",
			len(missing), strings.Join(missing, "\n\t"), len(stray), strings.Join(stray, "\n\t"))
	}
	return requests
}

// DealCallerRequests gives each case of mounts its own request, or the one that stands under the name
// of its entry. It answers the mounts that have none, and the names whose request no mount takes.
func DealCallerRequests(requests map[string]CallerRequest, mounts []CallerMount) (missing, stray []string) {
	mounted := map[string]bool{}
	for _, mount := range mounts {
		mounted[mount.Name()] = true
		request, ok := requests[mount.Name()]
		if !ok && mount.At != nil {
			entry := mount.Method + " " + mount.Pattern
			request, ok = requests[entry]
			mounted[entry] = true
		}
		if !ok {
			missing = append(missing, mount.Name())
		} else if mount.At != nil {
			requests[mount.Name()] = request.ToItsCase()
		}
	}
	for name := range requests {
		if !mounted[name] {
			stray = append(stray, name)
		}
	}
	slices.Sort(missing)
	slices.Sort(stray)
	return missing, stray
}

func (w *CallerWorld) HoldParentArchitect(t *testing.T, child, session string) {
	t.Helper()
	ctx := context.Background()
	var parent string
	if err := w.Database.Pool.QueryRow(ctx, `select parent_key from issues where key = $1`, child).Scan(&parent); err != nil {
		t.Fatalf("read the parent of %s: %v", child, err)
	}
	tx, err := w.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin replacing the architect holder of %s: %v", parent, err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `delete from issue_role_session_holders where issue_key = $1 and role = 'architect'`, parent); err != nil {
		t.Fatalf("clear the architect holders of %s: %v", parent, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into issue_role_session_holders (issue_key, role, session, claim, works_step, recorded_at, daemon_proven)
		values ($1, 'architect', $2, $3, true, now(), true)
		on conflict (issue_key, session) do update set role = excluded.role, claim = excluded.claim, works_step = true, daemon_proven = true
	`, parent, session, testserver.ClaimTokenOf(parent, "architect")); err != nil {
		t.Fatalf("hold the architect claim of %s for %s: %v", parent, session, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("replace the architect holder of %s: %v", parent, err)
	}
}

func (w *CallerWorld) reopenPrivacyPreparation(t *testing.T, project string) {
	t.Helper()
	if _, err := w.Database.Pool.Exec(context.Background(), `delete from project_privacy_preparations where project_key = $1 and state = 'committed'`, project); err != nil {
		t.Fatalf("take back each switch to private that closed the preparation of %s: %v", project, err)
	}
}

func (w *CallerWorld) ReadsBuild(mount CallerMount, make func(t *testing.T) CallerSend) func(t *testing.T) CallerBuilt {
	projects, person := []string(nil), mount.needsPerson()
	return func(t *testing.T) CallerBuilt {
		t.Helper()
		if projects == nil {
			projects = w.projectsOf(t)
		}
		send := make(t)
		w.tieReadSession(t, mount, send.Target)
		return CallerBuilt{Send: send, Target: CallerTarget{
			Project: cmp.Or(CallerPathProject(send.Target), apitest.DriveProject), Projects: projects, Session: callerPathSession(send.Target), Person: person,
		}}
	}
}

func callerTaskWrite(_ *testing.T, w *CallerWorld, mount CallerMount) func(*testing.T) CallerBuilt {
	return w.WritesBuild(mount, func(t *testing.T) CallerSend {
		t.Helper()
		issue := w.Tour.Issue(t)
		project := core.LegionProjectOfForTest(issue.Key)
		rig := testserver.TaskWorkflowRig{RouteTour: w.Tour, Issue: issue,
			Daemon: testserver.OutageByItsDaemon(t, w.Tour, project, nil).As}
		const task, repo = "write-probe", "acme/source"
		definition := map[string]any{"id": task, "role": "implementer"}
		if mount.Name() == "POST /api/v2/issues/{key}/tasks/{task}/take-settlement" {
			definition["repository"] = repo
		}
		rig.SetPlan(t, definition)
		team := uuid.NewString()
		send := CallerSend{Method: mount.Method, Target: "/api/v2/issues/" + issue.Key}
		switch mount.Name() {
		case "POST /api/v2/issues/{key}/tasks/{task}/take":
			send.Target += "/tasks/" + task + "/take"
			send.Body = apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, task))
		case "POST /api/v2/issues/{key}/tasks/{task}/take-settlement":
			created := apitest.WantStatus(t, "create the executing team's issue", apitest.DispatchRequest(t, w.Tour.Handler,
				http.MethodPost, "/api/v2/issues", map[string]string{
					"project": project, "title": "Executing team's issue", "spec": "# Spec\n\nA team taking work on another issue.",
				}, "alice"), http.StatusCreated)
			taker := testserver.TaskWorkflowRig{RouteTour: w.Tour, Issue: apitest.DecodeBody[apitest.TourIssue](t, created), Daemon: rig.Daemon}
			testserver.ActivateTaskTeamRun(t, taker, team)
			take := apitest.OutsideTaskTakeBody(taker.Issue.Key, team, rig.Revision(t, task), repo, "implementer")
			take["current_architect_session"] = take["architect_session"]
			send.Target += "/tasks/" + task + "/take-settlement"
			send.Body = take
		case "POST /api/v2/issues/{key}/tasks/{task}/release/close":
			send.Target += "/tasks/" + task + "/release/close"
			send.Body = map[string]any{"team_run": team, "attempt": rig.Take(t, task, team)}
		case "POST /api/v2/issues/{key}/tasks/{task}/release/open":
			attempt := rig.Take(t, task, team)
			close := apitest.WantStatus(t, "close task for the caller's release", rig.Call(t, http.MethodPost,
				"/tasks/"+task+"/release/close", rig.Daemon, map[string]any{"team_run": team, "attempt": attempt}), http.StatusOK)
			release := apitest.DecodeBody[struct {
				ReleaseID string `json:"release_id"`
			}](t, close).ReleaseID
			if release == "" {
				t.Fatalf("fixture task closed without a release id: %s", close.Body.String())
			}
			send.Target += "/tasks/" + task + "/release/open"
			send.Body = map[string]any{"team_run": team, "release_id": release, "ended": []any{}}
		case "PUT /api/v2/issues/{key}/runs/{run}/launches/{number}/execution":
			attempt := rig.Take(t, task, team)
			binding := rig.Confirm(t, attempt, team, testserver.TourCaller{Token: w.Session})
			send.Target += "/runs/" + attempt + "/launches/1/execution"
			send.Body = map[string]any{"team_run": team, "binding_id": binding, "execution_model": "observed-model"}
		default:
			t.Fatalf("no task write fixture for %s", mount.Name())
		}
		return send
	})
}

func callerWorkflowImport(_ *testing.T, w *CallerWorld, mount CallerMount) func(*testing.T) CallerBuilt {
	return w.WritesBuild(mount, func(t *testing.T) CallerSend {
		t.Helper()
		issue := w.Tour.Issue(t)
		send := CallerSend{Method: mount.Method, Target: "/api/v2/issues/" + issue.Key + "/workflow/import"}
		switch mount.Name() {
		case "PUT /api/v2/issues/{key}/workflow/import":
			send.Body = TaskImportBody()
		case "PUT /api/v2/issues/{key}/workflow/import/continuation":
			send.Target += "/continuation"
			send.Body = TaskImportContinuationBody(t, testserver.TaskWorkflowRig{RouteTour: w.Tour, Issue: issue,
				Daemon: testserver.OutageByItsDaemon(t, w.Tour, core.LegionProjectOfForTest(issue.Key), nil).As})
		default:
			t.Fatalf("no workflow import fixture for %s", mount.Name())
		}
		return send
	})
}

// Every build must sign with the same key: the server keeps the broker's answer for a token for 8
// seconds, and refuses a second key for that session as BROKER_TOKEN_KEY_MISMATCH.
func callerWorkflowWait(_ *testing.T, w *CallerWorld, mount CallerMount) func(*testing.T) CallerBuilt {
	return w.WritesBuild(mount, func(t *testing.T) CallerSend {
		t.Helper()
		issue := w.Tour.Issue(t)
		token := w.SessionCaller(w.Session, CallerTarget{Project: core.LegionProjectOfForTest(issue.Key)})
		f := testserver.PeopleReviewFixtureFor(t, w.Tour, issue, w.Session, testserver.TourCaller{Token: token, Broker: w.Key})
		if strings.HasSuffix(mount.Pattern, "/acknowledgement") {
			ask, wait := f.Wait(t)
			f.Answer(t, ask, f.Person, "Ship the release branch.", nil)
			answer := testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.answered")
			return CallerSend{Method: mount.Method, Target: f.Path + "/workflow/waits/" + wait + "/acknowledgement",
				Body: legion.WorkflowWaitAcknowledgementForTest{AnswerEvent: answer.ID, Disposition: "received"}}
		}
		ask := f.Open(t)
		opened := testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.opened")
		return CallerSend{Method: mount.Method, Target: f.Path + "/workflow/waits/" + uuid.NewString(),
			Body: map[string]any{"ask_id": ask.ID, "ask_revision": opened.Seq}}
	})
}

func (w *CallerWorld) WritesBuild(mount CallerMount, make func(t *testing.T) CallerSend) func(t *testing.T) CallerBuilt {
	person := mount.needsPerson()
	return func(t *testing.T) CallerBuilt {
		t.Helper()
		send := make(t)
		if usecases.KeyedMethodForTest(mount.Route) && send.Header.Get(contracts.IdempotencyKeyHeader) == "" {
			send.Header = send.Header.Clone()
			if send.Header == nil {
				send.Header = http.Header{}
			}
			send.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		}
		made := w.Privatize(t)
		project := CallerPathProject(send.Target)
		if project == "" && len(made) > 0 {
			project = made[len(made)-1]
		}
		if project == "" {
			project = w.latestProject(t)
		}
		projects := made
		if !slices.Contains(projects, project) {
			projects = append(projects, project)
		}
		slices.Sort(projects)
		return CallerBuilt{Send: send, Target: CallerTarget{
			Project: project, Projects: projects, Session: cmp.Or(mount.SessionOf(send.Target), callerBodySession(send.Body)), Person: person,
		}}
	}
}

func callerBodySession(body any) string {
	fields, _ := body.(map[string]any)
	actor, _ := fields["actor"].(map[string]any)
	if kind, _ := actor["kind"].(string); kind != "session" {
		return ""
	}
	session, _ := actor["id"].(string)
	return session
}

func CallerPathProject(target string) string {
	path, _, _ := strings.Cut(target, "?")
	segments := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(segments) < 4 || segments[0] != "api" {
		return ""
	}
	switch segments[2] {
	case "projects":
		return segments[3]
	case "issues":
		if strings.Contains(segments[3], "-") {
			return core.LegionProjectOfForTest(segments[3])
		}
	}
	return ""
}

func callerPathSession(target string) string {
	path, _, _ := strings.Cut(target, "?")
	_, rest, named := strings.Cut(path, "/agents/")
	if !named {
		return ""
	}
	session, _, _ := strings.Cut(rest, "/")
	return session
}

func (w *CallerWorld) tieReadSession(t *testing.T, mount CallerMount, target string) {
	t.Helper()
	session := mount.PathValue(target, "{session_id}")
	if session == "" {
		return
	}
	person := "alice"
	if slices.Contains(CallerSessionAnswersMounts, mount.Name()) {
		person = apitest.DrivePerson
	}
	if _, err := access.TieSession(t.Context(), w.Database.Pool, session, person, access.ProofHeld); err != nil {
		t.Fatalf("tie %s to %s: %v", session, person, err)
	}
}

func callerGET(drive apitest.RowDrive) CallerRequest {
	return func(_ *testing.T, w *CallerWorld, mount CallerMount) func(t *testing.T) CallerBuilt {
		return w.ReadsBuild(mount, func(t *testing.T) CallerSend {
			target := cmp.Or(drive.StepReportTarget, drive.Target)
			if (strings.Contains(target, "$workflow") || strings.Contains(target, "$liveLaunch")) && w.Drive.Values["workflowIssue"] == "" {
				w.seedWorkflowReads(t)
			}
			if strings.Contains(target, "$outsideExecutor") && w.Drive.Values["outsideExecutor"] == "" {
				w.Drive.SeedOutsideGrantRead(t)
			}
			t.Helper()
			values := w.Drive.Values
			if drive.Stored != "" {
				values = maps.Clone(values)
				for _, name := range callerNamesOf(drive.Stored) {
					values[name] = w.freshGETValue(t, name)
				}
			}
			return CallerSend{Method: http.MethodGet, Target: os.Expand(target, func(name string) string {
				value, ok := values[name]
				if !ok {
					t.Fatalf("the target %s names $%s, which the seeded store holds no value of", target, name)
				}
				return value
			})}
		})
	}
}

func (w *CallerWorld) seedWorkflowReads(t *testing.T) {
	t.Helper()
	w.WhileDriveProjectIsPublic(t, func() { w.Drive.SeedWorkflowReads(t) })
}

func callerNamesOf(text string) []string {
	var names []string
	os.Expand(text, func(name string) string {
		names = append(names, name)
		return ""
	})
	return names
}

func (w *CallerWorld) freshGETValue(t *testing.T, name string) string {
	t.Helper()
	if name == "going" {
		alice, _, err := api.ServerOptionalActorForTest(w.Served, callerCookie("alice")(t, w, CallerSend{Method: http.MethodGet, Target: "/api/v2/me"}, CallerTarget{}))
		if err != nil {
			t.Fatalf("resolve alice's browser: %v", err)
		}
		author, err := json.Marshal(alice)
		if err != nil {
			t.Fatalf("encode alice's actor: %v", err)
		}
		var going string
		facts.Row(t, w.Database.Pool, &going, `
			insert into going_requests (author, project, words, created_at, ends_at)
			values ($1::jsonb, '', 'what happened to the pod?', now() - interval '2 minutes', now() - interval '90 seconds')
			returning id::text
		`, author)
		return going
	}
	if name == "taskSession" {
		session := "ses_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
		w.Drive.SeedAgentTask(t, session)
		return session
	}
	t.Fatalf("a GET that writes names an unsupported fresh value $%s", name)
	return ""
}

func CallerTourWrites(tour []testserver.TourStep) map[string]testserver.TourStep {
	chosen := map[string]testserver.TourStep{}
	for _, step := range tour {
		if step.Method == http.MethodGet {
			continue
		}
		mount := step.Route()
		switch mount {
		case "PATCH /api/v2/me/marks/{kind}/{id}":
			if step.Name == "issue" {
				chosen[mount] = step
			}
		case "POST /api/v2/issues":
			if step.Name == "" {
				chosen[mount] = step
			}
		default:
			if _, ok := chosen[mount]; !ok {
				chosen[mount] = step
			}
		}
	}
	steps := maps.Clone(chosen)
	table := apptest.ReadOnlyTable()
	for _, route := range table {
		if route.Version != core.ApiV1ForTest || route.Method == http.MethodGet {
			continue
		}
		if core.ApiRouteColumnsForTest(&route) {
			if step, ok := chosen[route.Method+" /api/v2"+strings.TrimPrefix(route.Pattern, "/api/v1")]; ok {
				steps[route.Method+" "+route.Pattern] = step
			}
			continue
		}
		successor := route.Successor.Method + " /api/v2" + route.Successor.Pattern
		step, ok := chosen[successor]
		if !ok || route.Successor.Deleted || !slices.Equal(routing.PatternWildcards(route.Pattern), routing.PatternWildcards(route.Successor.Pattern)) {
			continue
		}
		for _, row := range table {
			if row.Method+" "+row.Pattern == successor && reflect.TypeOf(row.Body.Type) == reflect.TypeOf(route.Shape.Request) {
				steps[route.Method+" "+route.Pattern] = step
			}
		}
	}
	return steps
}

func CallerTourWrite(step testserver.TourStep, mount string) CallerRequest {
	method, pattern, _ := strings.Cut(mount, " ")
	return func(_ *testing.T, w *CallerWorld, m CallerMount) func(t *testing.T) CallerBuilt {
		return w.WritesBuild(m, func(t *testing.T) CallerSend {
			t.Helper()
			request := step.Setup(t, w.Tour)
			send := CallerSend{Method: method, Target: CallerFilled(t, pattern, request.Path, request.Query), Header: request.Header.Clone()}
			if request.Key != "" {
				if send.Header == nil {
					send.Header = http.Header{}
				}
				send.Header.Set(contracts.IdempotencyKeyHeader, request.Key)
			}
			callerBody(t, &send, request.Body)
			return send
		})
	}
}

func CallerFilled(t *testing.T, pattern string, path map[string]string, query url.Values) string {
	t.Helper()
	target := pattern
	for _, name := range routing.PatternWildcards(pattern) {
		value, named := path[name]
		if !named {
			t.Fatalf("the request names no {%s} of %s", name, pattern)
		}
		target = strings.Replace(target, "{"+name+"}", url.PathEscape(value), 1)
		target = strings.Replace(target, "{"+name+"...}", value, 1)
	}
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	return target
}

func callerBody(t *testing.T, send *CallerSend, body any) {
	t.Helper()
	upload, isUpload := body.(apitest.TourUpload)
	if !isUpload {
		send.Body = body
		return
	}
	encoded, contentType, err := apitest.MultipartUpload(upload.Fields, upload.Filename, upload.ContentType, upload.Content)
	if err != nil {
		t.Fatalf("encode the upload %s: %v", upload.Filename, err)
	}
	send.Raw, send.ContentType = encoded.Bytes(), contentType
}

func (w *CallerWorld) WhileDriveProjectIsPublic(t *testing.T, act func()) {
	t.Helper()
	private := slices.Contains(w.Strings(t, `select key from projects where visibility = $1`, model.ProjectPrivate), apitest.DriveProject)
	show := func(visibility string) {
		apitest.AccessWrite(t, w.Database, "make "+apitest.DriveProject+" "+visibility, func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(t.Context(), tx, w.Deps.Events, apitest.DriveProject, visibility, model.Actor{Kind: "user", ID: "alice"})
			return err
		})
	}
	if private {
		show(model.ProjectPublic)
	}
	act()
	if private {
		show(model.ProjectPrivate)
	}
}

var callerRequestChanges apitest.ModuleRows[func(CallerRequest) CallerRequest]

var callerRequestRows apitest.ModuleRows[CallerRequest]
