//go:build testhooks

package routes_test

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type callerRequest func(t *testing.T, w *callerWorld, mount callerMount) func(t *testing.T) callerBuilt

func (built *callerBuilt) nameNewSession() string {
	session := "ses_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	built.send.target = strings.Replace(built.send.target, built.target.session, session, 1)
	built.target.session = session
	return session
}

func callerRequests(t *testing.T, mounts []callerMount) map[string]callerRequest {
	t.Helper()
	requests := map[string]callerRequest{}
	add := func(name string, request callerRequest) {
		if _, twice := requests[name]; twice {
			t.Fatalf("callerRequests holds two requests for %s", name)
		}
		requests[name] = request
	}
	for name, drive := range testserver.ReadRowDrives {
		add(name, callerGET(drive))
	}
	for name, drive := range apitest.GetWriteDrives {
		add(name, callerGET(drive))
	}
	requests["GET /api/v2/events/{id}"] = callerApprovalEvent
	written := callerWrites()
	for name, request := range written {
		add(name, request)
	}
	for _, name := range []string{
		"POST /api/v2/issues/{key}/tasks/{task}/take",
		"POST /api/v2/issues/{key}/tasks/{task}/release/close",
		"POST /api/v2/issues/{key}/tasks/{task}/release/open",
		"PUT /api/v2/issues/{key}/runs/{run}/launches/{number}/execution",
		apitest.TaskTextReadRow,
	} {
		add(name, callerTaskWrite)
		written[name] = nil
	}
	for _, name := range []string{
		"PUT /api/v2/issues/{key}/workflow/waits/{id}",
		"PUT /api/v2/issues/{key}/workflow/waits/{id}/acknowledgement",
	} {
		add(name, callerWorkflowWait)
		written[name] = nil
	}
	for _, reversal := range []bool{false, true} {
		name := "PUT /api/v2/going-runs/{id}/plan-review"
		if reversal {
			name = "PUT /api/v2/going-runs/{id}/reversal"
		}
		add(name, func(_ *testing.T, w *callerWorld, mount callerMount) func(*testing.T) callerBuilt {
			return w.writesBuild(mount, func(t *testing.T) callerSend {
				signed, _ := w.forCaller(t, mount, capturedCaller{id: "iap"})
				create := callerSend{method: http.MethodPost, target: "/api/v2/going-runs",
					body:   map[string]string{"words": "Review the caller's rename"},
					header: http.Header{contracts.IdempotencyKeyHeader: {uuid.NewString()}}}
				created := httptest.NewRecorder()
				request := create.Request(t, "", "")
				request.Header.Set(identity.IAPAssertionHeader, signed.iapAssertion)
				signed.handler.ServeHTTP(created, request)
				if created.Code != http.StatusCreated {
					t.Fatalf("create the signed-in caller's run: %d %s", created.Code, created.Body)
				}
				run := apitest.DecodeBody[struct{ ID string }](t, created).ID
				issue := w.tour.Issue(t)
				person := model.Actor{Kind: "user", ID: "alice", Credential: core.PersonCredentialForTest, Proven: true}
				ctx := t.Context()
				tx, err := w.database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				stored, err := goingrun.Read(ctx, tx, run, person)
				if err != nil {
					t.Fatal(err)
				}
				backend, err := api.ServerGoingPlanBackendForTest(w.served, ctx, tx, person)
				if err != nil {
					t.Fatal(err)
				}
				proposal := agentwire.PlanProposal{Summary: "Review the caller's rename", Changes: []agentwire.PlanChange{
					apitest.E4Rename(t, issue.Key, "Reviewed caller title"),
				}}
				plan, _, err := goingplan.KeepPlan(ctx, tx, run, "alice", 1, proposal, func() (goingplan.Plan, error) {
					return goingplan.Build(ctx, stored, proposal, backend)
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := goingrun.ResumePlan(ctx, tx, run, "waiting"); err != nil {
					t.Fatal(err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				send := callerSend{method: http.MethodPut, target: "/api/v2/going-runs/" + run}
				if reversal {
					stop := callerSend{method: http.MethodPut, target: send.target + "/state", body: map[string]string{"state": "stopped"},
						header: http.Header{contracts.IdempotencyKeyHeader: {uuid.NewString()}}}.Request(t, "", "")
					stop.Header.Set(identity.IAPAssertionHeader, signed.iapAssertion)
					stopped := httptest.NewRecorder()
					signed.handler.ServeHTTP(stopped, stop)
					if stopped.Code != http.StatusOK {
						t.Fatalf("finish the reversal's run: %d %s", stopped.Code, stopped.Body)
					}
					send.target += "/reversal"
				} else {
					send.target += "/plan-review"
					send.body = apigoing.GoingReviewInputForTest{Decision: "approve", Plan: plan.Number, Version: plan.Version,
						Rows: []goingplan.Tick{{Row: 0, Tick: new(true)}}}
				}
				return send
			})
		})
		written[name] = nil
	}
	for name, request := range map[string]callerRequest{
		"PUT /api/v2/issues/{key}/workflow/import":              callerWorkflowImport,
		"PUT /api/v2/issues/{key}/workflow/import/continuation": callerWorkflowImport,
	} {
		add(name, request)
		written[name] = nil
	}
	for name, step := range callerTourWrites(testserver.TourSteps()) {
		if _, ok := written[name]; !ok {
			add(name, callerTourWrite(step, name))
		}
	}
	add(http.MethodGet+" "+core.LiveSocketPatternForTest, func(_ *testing.T, w *callerWorld, m callerMount) func(t *testing.T) callerBuilt {
		return w.readsBuild(m, func(*testing.T) callerSend {
			return callerSend{method: http.MethodGet, target: core.LiveSocketPatternForTest + "?" + contracts.LiveSocketWebBuildParam + "=dev"}
		})
	})
	add(http.MethodGet+" "+api.DocumentSocketPathForTest.Pattern(), func(_ *testing.T, w *callerWorld, m callerMount) func(t *testing.T) callerBuilt {
		return w.readsBuild(m, func(*testing.T) callerSend {
			return callerSend{method: http.MethodGet, target: strings.Replace(api.DocumentSocketPathForTest.Pattern(), "{room}", w.drive.Values["notes"], 1) +
				"?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())}
		})
	})
	for _, version := range []string{"/api/v1", "/api/v2"} {
		requests["GET "+version+"/request-keys/{key}/received"] = func(_ *testing.T, w *callerWorld, m callerMount) func(t *testing.T) callerBuilt {
			return w.readsBuild(m, func(t *testing.T) callerSend {
				return callerSend{method: http.MethodGet, target: version + "/request-keys/" + apitest.ReceivingRequestKey(t, w.Set, "caller-") + "/received"}
			})
		}
	}
	if build, ok := requests["POST /api/v2/issues/{key}/parent-approvals"]; ok {
		requests["POST /api/v2/issues/{key}/parent-approvals"] = func(t *testing.T, w *callerWorld, m callerMount) func(t *testing.T) callerBuilt {
			made := build(t, w, m)
			return func(t *testing.T) callerBuilt {
				built := made(t)
				child := m.pathValue(built.send.target, "{key}")
				w.holdParentArchitect(t, child, w.session)
				return built
			}
		}
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		name := http.MethodPut + " " + version + apiaccess.ProjectPrivacyAckPatternForTest
		if build, ok := requests[name]; ok {
			requests[name] = func(t *testing.T, w *callerWorld, m callerMount) func(t *testing.T) callerBuilt {
				made := build(t, w, m)
				return func(t *testing.T) callerBuilt {
					built := made(t)
					w.reopenPrivacyPreparation(t, built.target.project)
					return built
				}
			}
		}
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		name := http.MethodPost + " " + version + "/broadcasts"
		if build, ok := requests[name]; ok {
			requests[name] = func(t *testing.T, w *callerWorld, m callerMount) func(t *testing.T) callerBuilt {
				made := build(t, w, m)
				testcleanup.Add(t, w.sessionPlace(t, apitest.TourRecipient))
				return func(t *testing.T) callerBuilt {
					w.tour.Project(t)
					built := made(t)
					w.placeSession(t, apitest.TourRecipient, built.target.project)
					return built
				}
			}
		}
	}
	if build, ok := requests[callerAgentMark]; ok {
		requests[callerAgentMark] = func(t *testing.T, w *callerWorld, m callerMount) func(t *testing.T) callerBuilt {
			made := build(t, w, m)
			takeBackFilledPairs(t, w)
			return func(t *testing.T) callerBuilt {
				w.tour.Project(t)
				built := made(t)
				session := built.nameNewSession()
				w.placeSession(t, session, built.target.project)
				return built
			}
		}
	}
	for _, name := range callerIssueCreateMounts {
		if build, ok := requests[name]; ok {
			requests[name] = func(t *testing.T, w *callerWorld, m callerMount) func(t *testing.T) callerBuilt {
				made := build(t, w, m)
				return func(t *testing.T) callerBuilt {
					built := made(t)
					built.send.bearerActor = true
					return built
				}
			}
		}
	}
	for _, name := range callerSessionAnswersMounts {
		if build, ok := requests[name]; ok {
			requests[name] = func(t *testing.T, w *callerWorld, m callerMount) func(t *testing.T) callerBuilt {
				made := build(t, w, m)
				return func(t *testing.T) callerBuilt {
					built := made(t)
					session := built.nameNewSession()
					if _, err := access.TieSession(t.Context(), w.database.Pool, session, apitest.DrivePerson, access.ProofHeld); err != nil {
						t.Fatalf("tie %s to a person who is no caller's: %v", session, err)
					}
					return built
				}
			}
		}
	}
	mounted := map[string]bool{}
	var missing []string
	for _, mount := range mounts {
		mounted[mount.Name()] = true
		if _, ok := requests[mount.Name()]; !ok {
			missing = append(missing, mount.Name())
		}
	}
	var stray []string
	for name := range requests {
		if !mounted[name] {
			stray = append(stray, name)
		}
	}
	if len(missing)+len(stray) > 0 {
		slices.Sort(missing)
		slices.Sort(stray)
		t.Fatalf("callerRequests holds no request for %d mounts:\n\t%s\nand requests for %d names no server mounts:\n\t%s",
			len(missing), strings.Join(missing, "\n\t"), len(stray), strings.Join(stray, "\n\t"))
	}
	return requests
}

func (w *callerWorld) holdParentArchitect(t *testing.T, child, session string) {
	t.Helper()
	ctx := context.Background()
	var parent string
	if err := w.database.Pool.QueryRow(ctx, `select parent_key from issues where key = $1`, child).Scan(&parent); err != nil {
		t.Fatalf("read the parent of %s: %v", child, err)
	}
	tx, err := w.database.Pool.Begin(ctx)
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

func (w *callerWorld) reopenPrivacyPreparation(t *testing.T, project string) {
	t.Helper()
	if _, err := w.database.Pool.Exec(context.Background(), `delete from project_privacy_preparations where project_key = $1 and state = 'committed'`, project); err != nil {
		t.Fatalf("take back each switch to private that closed the preparation of %s: %v", project, err)
	}
}

func (w *callerWorld) readsBuild(mount callerMount, make func(t *testing.T) callerSend) func(t *testing.T) callerBuilt {
	projects, person := []string(nil), mount.needsPerson()
	return func(t *testing.T) callerBuilt {
		t.Helper()
		if projects == nil {
			projects = w.projectsOf(t)
		}
		send := make(t)
		w.tieReadSession(t, mount, send.target)
		return callerBuilt{send: send, target: callerTarget{
			project: cmp.Or(callerPathProject(send.target), apitest.DriveProject), projects: projects, session: callerPathSession(send.target), person: person,
		}}
	}
}

func callerApprovalEvent(_ *testing.T, w *callerWorld, mount callerMount) func(t *testing.T) callerBuilt {
	return w.readsBuild(mount, func(t *testing.T) callerSend {
		t.Helper()
		// The caller matrix signs in as Alice. The shared read drive's approval is for Ada.
		issue := apitest.DecodeBody[model.Issue](t, w.drive.As(t, "alice", http.MethodPost, "/api/v2/issues", map[string]any{
			"project": apitest.DriveProject, "title": "Approval for the event caller", "spec": "# Spec\n\nA passage to approve.\n",
			"assignee": "alice", "force": true,
		}, http.StatusCreated))
		requested := w.drive.As(t, "alice", http.MethodPost, apitest.ApprovalRequestsAt("v2", issue.PrimaryArtifactID), nil, http.StatusCreated)
		approval := apitest.DecodeBody[apitest.OutsideApprovalAnswer](t, requested)
		if approval.Ask == nil || approval.Ask.OpenedEventID <= 0 {
			t.Fatalf("approval of %s has no opening event ID", issue.Key)
		}
		testserver.SettleServed(t, w.served)
		return callerSend{method: http.MethodGet, target: "/api/v2/events/" + strconv.FormatInt(approval.Ask.OpenedEventID, 10) +
			"?assignee=me&kind=approval&project=" + apitest.DriveProject}
	})
}

func callerTaskWrite(_ *testing.T, w *callerWorld, mount callerMount) func(*testing.T) callerBuilt {
	return w.writesBuild(mount, func(t *testing.T) callerSend {
		t.Helper()
		issue := w.tour.Issue(t)
		rig := testserver.TaskWorkflowRig{RouteTour: w.tour, Issue: issue,
			Daemon: testserver.OutageByItsDaemon(t, w.tour, core.LegionProjectOfForTest(issue.Key), nil).As}
		const task = "write-probe"
		rig.SetPlan(t, map[string]any{"id": task, "role": "implementer"})
		team := uuid.NewString()
		send := callerSend{method: mount.method, target: "/api/v2/issues/" + issue.Key}
		switch mount.Name() {
		case "POST /api/v2/issues/{key}/tasks/{task}/take":
			send.target += "/tasks/" + task + "/take"
			send.body = apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, task))
		case "POST /api/v2/issues/{key}/tasks/{task}/release/close":
			send.target += "/tasks/" + task + "/release/close"
			send.body = map[string]any{"team_run": team, "attempt": rig.Take(t, task, team)}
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
			send.target += "/tasks/" + task + "/release/open"
			send.body = map[string]any{"team_run": team, "release_id": release, "ended": []any{}}
		case "PUT /api/v2/issues/{key}/runs/{run}/launches/{number}/execution":
			attempt := rig.Take(t, task, team)
			binding := rig.Confirm(t, attempt, team, testserver.TourCaller{Token: w.session})
			send.target += "/runs/" + attempt + "/launches/1/execution"
			send.body = map[string]any{"team_run": team, "binding_id": binding, "execution_model": "observed-model"}
		case apitest.TaskTextReadRow:
			text := testserver.TaskTextRig{TaskWorkflowRig: rig, Attempt: rig.Take(t, task, team), Team: team, Binding: uuid.NewString(), Bound: testserver.TourCaller{Token: w.session}}
			text.Saved(t, "save the probed task's text", w.session, map[string]any{"text": "Work.", "plan_id": text.PlanID(t)})
			send.target += "/runs/" + text.Attempt + "/launches/1/task-text"
		default:
			t.Fatalf("no task write fixture for %s", mount.Name())
		}
		return send
	})
}

func callerReleaseProof(t *testing.T, mount callerMount, kind capturedCaller, send callerSend) callerSend {
	t.Helper()
	if mount.Name() != "POST /api/v2/issues/{key}/tasks/{task}/release/open" {
		return send
	}
	switch kind.id {
	case "cookie", "cookie-changed-login", "iap", "outsider", "restricted":
		return callerBodyEdited(t, send, func(body map[string]any) { body["verified_team_stop"] = true })
	default:
		return send
	}
}

func callerWorkflowImport(_ *testing.T, w *callerWorld, mount callerMount) func(*testing.T) callerBuilt {
	return w.writesBuild(mount, func(t *testing.T) callerSend {
		t.Helper()
		issue := w.tour.Issue(t)
		send := callerSend{method: mount.method, target: "/api/v2/issues/" + issue.Key + "/workflow/import"}
		switch mount.Name() {
		case "PUT /api/v2/issues/{key}/workflow/import":
			send.body = map[string]any{
				"import_id": uuid.NewString(),
				"plan": map[string]any{"id": uuid.NewString(), "source": "default", "generation": 1,
					"tasks": []map[string]any{{"id": "check", "role": "tester", "merges": false}}},
				"attempts": []map[string]any{{"id": uuid.NewString(), "task": "check", "team_run": uuid.NewString(), "current": true}},
			}
		case "PUT /api/v2/issues/{key}/workflow/import/continuation":
			rig := testserver.TaskWorkflowRig{RouteTour: w.tour, Issue: issue, Daemon: testserver.OutageByItsDaemon(t, w.tour, core.LegionProjectOfForTest(issue.Key), nil).As}
			team, plan, imported := uuid.NewString(), uuid.NewString(), uuid.NewString()
			apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
				"import_id": imported,
				"plan": map[string]any{"id": plan, "source": "default", "generation": 1,
					"tasks": []map[string]any{{"id": "build", "role": "implementer", "merges": false},
						{"id": "default", "role": "tester", "type": "testing", "merges": false}}},
				"attempts": []map[string]any{{"id": uuid.NewString(), "task": "build", "team_run": team, "current": true}},
			}), imported, plan, 1)
			worker := rig.Worker(t, "session-0123456789abcdef")
			const agent = "legion-leg-leg-1-tester"
			run := uuid.NewSHA1(uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record")), []byte(issue.Key+"/1/default/step/2/1"))
			rig.WriteStep(t, issue, run.String(), apitest.WithFields(apitest.ImplementerStart(apitest.DaemonSessionOf(core.LegionProjectOfForTest(issue.Key))),
				map[string]any{"role": "tester", "type": "testing", "agent": agent}))
			launch := map[string]any{"number": 1, "session": worker.Token, "binding_id": uuid.NewSHA1(run, []byte("launch/1")).String(),
				"agent_key": agent, "placement": map[string]any{"workspace": "issue", "place_key": "legion/" + issue.Key, "revision": apitest.TaskWorkflowHead}}
			send.target += "/continuation"
			send.body = map[string]any{"import_id": imported, "plan_id": plan, "generation": 1, "start": 1, "attempt": map[string]any{
				"id": run.String(), "task": "default", "team_run": team, "current": true, "role": "tester", "type": "testing",
				"legacy_task": "default", "legacy_place": 2, "started_at": apitest.StepStart, "launches": []map[string]any{launch},
			}}
		default:
			t.Fatalf("no workflow import fixture for %s", mount.Name())
		}
		return send
	})
}

func callerWorkflowWait(_ *testing.T, w *callerWorld, mount callerMount) func(*testing.T) callerBuilt {
	return w.writesBuild(mount, func(t *testing.T) callerSend {
		t.Helper()
		issue := w.tour.Issue(t)
		token := w.sessionCaller(w.session, callerTarget{project: core.LegionProjectOfForTest(issue.Key)})
		f := testserver.PeopleReviewFixtureFor(t, w.tour, issue, w.session, testserver.TourCaller{Token: token, Broker: w.key})
		if strings.HasSuffix(mount.pattern, "/acknowledgement") {
			ask, wait := f.Wait(t)
			f.Answer(t, ask, f.Person, "Ship the release branch.", nil)
			answer := testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.answered")
			return callerSend{method: mount.method, target: f.Path + "/workflow/waits/" + wait + "/acknowledgement",
				body: legion.WorkflowWaitAcknowledgementForTest{AnswerEvent: answer.ID, Disposition: "received"}}
		}
		ask := f.Open(t)
		opened := testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.opened")
		return callerSend{method: mount.method, target: f.Path + "/workflow/waits/" + uuid.NewString(),
			body: map[string]any{"ask_id": ask.ID, "ask_revision": opened.Seq}}
	})
}

func (w *callerWorld) writesBuild(mount callerMount, make func(t *testing.T) callerSend) func(t *testing.T) callerBuilt {
	person := mount.needsPerson()
	return func(t *testing.T) callerBuilt {
		t.Helper()
		send := make(t)
		if usecases.KeyedMethodForTest(mount.route) && send.header.Get(contracts.IdempotencyKeyHeader) == "" {
			send.header = send.header.Clone()
			if send.header == nil {
				send.header = http.Header{}
			}
			send.header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		}
		made := w.privatize(t)
		project := callerPathProject(send.target)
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
		return callerBuilt{send: send, target: callerTarget{
			project: project, projects: projects, session: cmp.Or(mount.sessionOf(send.target), callerBodySession(send.body)), person: person,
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

func callerPathProject(target string) string {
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

func (w *callerWorld) tieReadSession(t *testing.T, mount callerMount, target string) {
	t.Helper()
	session := mount.pathValue(target, "{session_id}")
	if session == "" {
		return
	}
	person := "alice"
	if slices.Contains(callerSessionAnswersMounts, mount.Name()) {
		person = apitest.DrivePerson
	}
	if _, err := access.TieSession(t.Context(), w.database.Pool, session, person, access.ProofHeld); err != nil {
		t.Fatalf("tie %s to %s: %v", session, person, err)
	}
}

func callerGET(drive apitest.RowDrive) callerRequest {
	return func(_ *testing.T, w *callerWorld, mount callerMount) func(t *testing.T) callerBuilt {
		return w.readsBuild(mount, func(t *testing.T) callerSend {
			target := cmp.Or(drive.StepReportTarget, drive.Target)
			if (strings.Contains(target, "$workflow") || strings.Contains(target, "$liveLaunch")) && w.drive.Values["workflowIssue"] == "" {
				w.seedWorkflowReads(t)
			}
			if strings.Contains(target, "$outsideExecutor") && w.drive.Values["outsideExecutor"] == "" {
				w.drive.SeedOutsideGrantRead(t)
			}
			t.Helper()
			values := w.drive.Values
			if drive.Stored != "" {
				values = maps.Clone(values)
				for _, name := range callerNamesOf(drive.Stored) {
					values[name] = w.freshGETValue(t, name)
				}
			}
			return callerSend{method: http.MethodGet, target: os.Expand(target, func(name string) string {
				value, ok := values[name]
				if !ok {
					t.Fatalf("the target %s names $%s, which the seeded store holds no value of", target, name)
				}
				return value
			})}
		})
	}
}

func (w *callerWorld) seedWorkflowReads(t *testing.T) {
	t.Helper()
	private := slices.Contains(w.strings(t, `select key from projects where visibility = $1`, model.ProjectPrivate), apitest.DriveProject)
	show := func(visibility string) {
		apitest.AccessWrite(t, w.database, "make "+apitest.DriveProject+" "+visibility, func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(t.Context(), tx, w.deps.Events, apitest.DriveProject, visibility, model.Actor{Kind: "user", ID: "alice"})
			return err
		})
	}
	if private {
		show(model.ProjectPublic)
	}
	w.drive.SeedWorkflowReads(t)
	if private {
		show(model.ProjectPrivate)
	}
}

func callerNamesOf(text string) []string {
	var names []string
	os.Expand(text, func(name string) string {
		names = append(names, name)
		return ""
	})
	return names
}

func (w *callerWorld) freshGETValue(t *testing.T, name string) string {
	t.Helper()
	if name == "going" {
		alice, _, err := api.ServerOptionalActorForTest(w.served, callerCookie("alice")(t, w, callerSend{method: http.MethodGet, target: "/api/v2/me"}, callerTarget{}))
		if err != nil {
			t.Fatalf("resolve alice's browser: %v", err)
		}
		author, err := json.Marshal(alice)
		if err != nil {
			t.Fatalf("encode alice's actor: %v", err)
		}
		var going string
		facts.Row(t, w.database.Pool, &going, `
			insert into going_requests (author, project, words, created_at, ends_at)
			values ($1::jsonb, '', 'what happened to the pod?', now() - interval '2 minutes', now() - interval '90 seconds')
			returning id::text
		`, author)
		return going
	}
	t.Fatalf("a GET that writes names an unsupported fresh value $%s", name)
	return ""
}

func callerTourWrites(tour []testserver.TourStep) map[string]testserver.TourStep {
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
		if !ok || route.Successor.Deleted || !slices.Equal(core.PatternWildcards(route.Pattern), core.PatternWildcards(route.Successor.Pattern)) {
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

func callerTourWrite(step testserver.TourStep, mount string) callerRequest {
	method, pattern, _ := strings.Cut(mount, " ")
	return func(_ *testing.T, w *callerWorld, m callerMount) func(t *testing.T) callerBuilt {
		return w.writesBuild(m, func(t *testing.T) callerSend {
			t.Helper()
			request := step.Setup(t, w.tour)
			send := callerSend{method: method, target: callerFilled(t, pattern, request.Path, request.Query), header: request.Header.Clone()}
			if request.Key != "" {
				if send.header == nil {
					send.header = http.Header{}
				}
				send.header.Set(contracts.IdempotencyKeyHeader, request.Key)
			}
			callerBody(t, &send, request.Body)
			return send
		})
	}
}

func callerFilled(t *testing.T, pattern string, path map[string]string, query url.Values) string {
	t.Helper()
	target := pattern
	for _, name := range core.PatternWildcards(pattern) {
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

func callerBody(t *testing.T, send *callerSend, body any) {
	t.Helper()
	upload, isUpload := body.(apitest.TourUpload)
	if !isUpload {
		send.body = body
		return
	}
	encoded, contentType, err := apitest.MultipartUpload(upload.Fields, upload.Filename, upload.ContentType, upload.Content)
	if err != nil {
		t.Fatalf("encode the upload %s: %v", upload.Filename, err)
	}
	send.raw, send.contentType = encoded.Bytes(), contentType
}
