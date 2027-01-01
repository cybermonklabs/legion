//go:build testhooks

package callerfixture

import (
	"cmp"
	"context"
	"encoding/json"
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
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
	for name, drive := range testserver.ReadRowDrives {
		add(name, callerGET(drive))
	}
	for name, drive := range apitest.GetWriteDrives {
		add(name, callerGET(drive))
	}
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
		add(name, func(_ *testing.T, w *CallerWorld, mount CallerMount) func(*testing.T) CallerBuilt {
			return w.WritesBuild(mount, func(t *testing.T) CallerSend {
				signed, _ := w.ForCaller(t, mount, CapturedCaller{Id: "iap"})
				create := CallerSend{Method: http.MethodPost, Target: "/api/v2/going-runs",
					Body:   map[string]string{"words": "Review the caller's rename"},
					Header: http.Header{contracts.IdempotencyKeyHeader: {uuid.NewString()}}}
				created := httptest.NewRecorder()
				request := create.Request(t, "", "")
				request.Header.Set(identity.IAPAssertionHeader, signed.iapAssertion)
				signed.Handler.ServeHTTP(created, request)
				if created.Code != http.StatusCreated {
					t.Fatalf("create the signed-in caller's run: %d %s", created.Code, created.Body)
				}
				run := apitest.DecodeBody[struct{ ID string }](t, created).ID
				issue := w.Tour.Issue(t)
				person := model.Actor{Kind: "user", ID: "alice", Credential: core.PersonCredentialForTest, Proven: true}
				ctx := t.Context()
				tx, err := w.Database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				stored, err := goingrun.Read(ctx, tx, run, person)
				if err != nil {
					t.Fatal(err)
				}
				backend, err := api.ServerGoingPlanBackendForTest(w.Served, ctx, tx, person)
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
				send := CallerSend{Method: http.MethodPut, Target: "/api/v2/going-runs/" + run}
				if reversal {
					stop := CallerSend{Method: http.MethodPut, Target: send.Target + "/state", Body: map[string]string{"state": "stopped"},
						Header: http.Header{contracts.IdempotencyKeyHeader: {uuid.NewString()}}}.Request(t, "", "")
					stop.Header.Set(identity.IAPAssertionHeader, signed.iapAssertion)
					stopped := httptest.NewRecorder()
					signed.Handler.ServeHTTP(stopped, stop)
					if stopped.Code != http.StatusOK {
						t.Fatalf("finish the reversal's run: %d %s", stopped.Code, stopped.Body)
					}
					send.Target += "/reversal"
				} else {
					send.Target += "/plan-review"
					send.Body = apiMoveGoing.GoingReviewInputForTest{Decision: "approve", Plan: plan.Number, Version: plan.Version,
						Rows: []goingplan.Tick{{Row: 0, Tick: new(true)}}}
				}
				return send
			})
		})
		written[name] = nil
	}
	for name, request := range map[string]CallerRequest{
		"PUT /api/v2/issues/{key}/workflow/import":              callerWorkflowImport,
		"PUT /api/v2/issues/{key}/workflow/import/continuation": callerWorkflowImport,
	} {
		add(name, request)
		written[name] = nil
	}
	for name, step := range CallerTourWrites(testserver.TourSteps()) {
		if _, ok := written[name]; !ok {
			add(name, CallerTourWrite(step, name))
		}
	}
	add(http.MethodGet+" "+core.LiveSocketPatternForTest, func(_ *testing.T, w *CallerWorld, m CallerMount) func(t *testing.T) CallerBuilt {
		return w.readsBuild(m, func(*testing.T) CallerSend {
			return CallerSend{Method: http.MethodGet, Target: core.LiveSocketPatternForTest + "?" + contracts.LiveSocketWebBuildParam + "=dev"}
		})
	})
	add(http.MethodGet+" "+api.DocumentSocketPathForTest.Pattern(), func(_ *testing.T, w *CallerWorld, m CallerMount) func(t *testing.T) CallerBuilt {
		return w.readsBuild(m, func(*testing.T) CallerSend {
			return CallerSend{Method: http.MethodGet, Target: strings.Replace(api.DocumentSocketPathForTest.Pattern(), "{room}", w.Drive.Values["notes"], 1) +
				"?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())}
		})
	})
	for _, version := range []string{"/api/v1", "/api/v2"} {
		requests["GET "+version+"/request-keys/{key}/received"] = func(_ *testing.T, w *CallerWorld, m CallerMount) func(t *testing.T) CallerBuilt {
			return w.readsBuild(m, func(t *testing.T) CallerSend {
				return CallerSend{Method: http.MethodGet, Target: version + "/request-keys/" + apitest.ReceivingRequestKey(t, w.Set, "caller-") + "/received"}
			})
		}
	}
	if build, ok := requests["POST /api/v2/issues/{key}/parent-approvals"]; ok {
		requests["POST /api/v2/issues/{key}/parent-approvals"] = func(t *testing.T, w *CallerWorld, m CallerMount) func(t *testing.T) CallerBuilt {
			made := build(t, w, m)
			return func(t *testing.T) CallerBuilt {
				built := made(t)
				child := m.PathValue(built.Send.Target, "{key}")
				w.HoldParentArchitect(t, child, w.Session)
				return built
			}
		}
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		name := http.MethodPut + " " + version + apiaccess.ProjectPrivacyAckPatternForTest
		if build, ok := requests[name]; ok {
			requests[name] = func(t *testing.T, w *CallerWorld, m CallerMount) func(t *testing.T) CallerBuilt {
				made := build(t, w, m)
				return func(t *testing.T) CallerBuilt {
					built := made(t)
					w.reopenPrivacyPreparation(t, built.Target.Project)
					return built
				}
			}
		}
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		name := http.MethodPost + " " + version + "/broadcasts"
		if build, ok := requests[name]; ok {
			requests[name] = func(t *testing.T, w *CallerWorld, m CallerMount) func(t *testing.T) CallerBuilt {
				made := build(t, w, m)
				testcleanup.Add(t, w.SessionPlace(t, apitest.TourRecipient))
				return func(t *testing.T) CallerBuilt {
					w.Tour.Project(t)
					built := made(t)
					w.PlaceSession(t, apitest.TourRecipient, built.Target.Project)
					return built
				}
			}
		}
	}
	if build, ok := requests[CallerAgentMark]; ok {
		requests[CallerAgentMark] = func(t *testing.T, w *CallerWorld, m CallerMount) func(t *testing.T) CallerBuilt {
			made := build(t, w, m)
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

func (w *CallerWorld) readsBuild(mount CallerMount, make func(t *testing.T) CallerSend) func(t *testing.T) CallerBuilt {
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
		rig := testserver.TaskWorkflowRig{RouteTour: w.Tour, Issue: issue,
			Daemon: testserver.OutageByItsDaemon(t, w.Tour, core.LegionProjectOfForTest(issue.Key), nil).As}
		const task = "write-probe"
		rig.SetPlan(t, map[string]any{"id": task, "role": "implementer"})
		team := uuid.NewString()
		send := CallerSend{Method: mount.Method, Target: "/api/v2/issues/" + issue.Key, As: rig.Daemon}
		switch mount.Name() {
		case "POST /api/v2/issues/{key}/tasks/{task}/take":
			send.Target += "/tasks/" + task + "/take"
			send.Body = apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, task))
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
		case apitest.TaskTextReadRow:
			text := testserver.TaskTextRig{TaskWorkflowRig: rig, Attempt: rig.Take(t, task, team), Team: team, Binding: uuid.NewString(), Bound: testserver.TourCaller{Token: w.Session}}
			text.Saved(t, "save the probed task's text", w.Session, map[string]any{"text": "Work.", "plan_id": text.PlanID(t)})
			send.Target += "/runs/" + text.Attempt + "/launches/1/task-text"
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
		daemon := testserver.OutageByItsDaemon(t, w.Tour, core.LegionProjectOfForTest(issue.Key), nil).As
		send := CallerSend{Method: mount.Method, Target: "/api/v2/issues/" + issue.Key + "/workflow/import", As: daemon}
		switch mount.Name() {
		case "PUT /api/v2/issues/{key}/workflow/import":
			send.Body = map[string]any{
				"import_id": uuid.NewString(),
				"plan": map[string]any{"id": uuid.NewString(), "source": "default", "generation": 1,
					"tasks": []map[string]any{{"id": "check", "role": "tester", "merges": false}}},
				"attempts": []map[string]any{{"id": uuid.NewString(), "task": "check", "team_run": uuid.NewString(), "current": true}},
			}
		case "PUT /api/v2/issues/{key}/workflow/import/continuation":
			rig := testserver.TaskWorkflowRig{RouteTour: w.Tour, Issue: issue, Daemon: daemon}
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
			send.Target += "/continuation"
			send.Body = map[string]any{"import_id": imported, "plan_id": plan, "generation": 1, "start": 1, "attempt": map[string]any{
				"id": run.String(), "task": "default", "team_run": team, "current": true, "role": "tester", "type": "testing",
				"legacy_task": "default", "legacy_place": 2, "started_at": apitest.StepStart, "launches": []map[string]any{launch},
			}}
		default:
			t.Fatalf("no workflow import fixture for %s", mount.Name())
		}
		return send
	})
}

func callerWorkflowWait(_ *testing.T, w *CallerWorld, mount CallerMount) func(*testing.T) CallerBuilt {
	return w.WritesBuild(mount, func(t *testing.T) CallerSend {
		t.Helper()
		issue := w.Tour.Issue(t)
		token := w.SessionCaller(w.Session, CallerTarget{Project: core.LegionProjectOfForTest(issue.Key)})
		worker := testserver.TourCaller{Token: token, Broker: w.Key}
		f := testserver.PeopleReviewFixtureFor(t, w.Tour, issue, w.Session, worker)
		if strings.HasSuffix(mount.Pattern, "/acknowledgement") {
			ask, wait := f.Wait(t)
			f.Answer(t, ask, f.Person, "Ship the release branch.", nil)
			answer := testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.answered")
			return CallerSend{Method: mount.Method, Target: f.Path + "/workflow/waits/" + wait + "/acknowledgement", As: worker,
				Body: legion.WorkflowWaitAcknowledgementForTest{AnswerEvent: answer.ID, Disposition: "received"}}
		}
		ask := f.Open(t)
		opened := testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.opened")
		return CallerSend{Method: mount.Method, Target: f.Path + "/workflow/waits/" + uuid.NewString(), As: worker,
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
		return w.readsBuild(mount, func(t *testing.T) CallerSend {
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
	w.Drive.SeedWorkflowReads(t)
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
			send := CallerSend{Method: method, Target: CallerFilled(t, pattern, request.Path, request.Query), Header: request.Header.Clone(), As: request.As}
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
