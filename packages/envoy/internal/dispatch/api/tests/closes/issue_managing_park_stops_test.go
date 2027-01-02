//go:build testhooks

package closes_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/issuestatetest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type heldIssuePatch struct {
	contract *testserver.TourContract
	route    core.ApiRouteForTest
}

func newHeldIssuePatch(t *testing.T) heldIssuePatch {
	t.Helper()
	return heldIssuePatch{testserver.NewTourContract(t), testserver.TableRoute(t, "PATCH /api/v2/issues/{key}")}
}

func (patch heldIssuePatch) Hold(t *testing.T, response *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	patch.contract.HoldStatusOrDefault(t, patch.route, response)
	return response
}

func (patch heldIssuePatch) Write(t *testing.T, rig *testserver.LegionStatusRig, as apitest.LegionCredential, key, status string, dryRun bool) *httptest.ResponseRecorder {
	t.Helper()
	return patch.Hold(t, issuestatetest.ChildStatusRoutes[1].Write(t, rig, as, key, status, dryRun))
}

// The rows of TestManagingArchitectCannotUndoAStopThatReachedItsChild run in managingStopParts
// parts, each on rigs of its own beside the others: part p takes each row whose count in the walk
// leaves p-1 over managingStopParts. On one rig for each project the rows ran one after another,
// for about 40 s on a four-CPU runner.
func TestManagingArchitectCannotUndoAStopThatReachedItsChildPart1(t *testing.T) {
	t.Parallel()
	requireManagingStopPart(t, 1)
}

func TestManagingArchitectCannotUndoAStopThatReachedItsChildPart2(t *testing.T) {
	t.Parallel()
	requireManagingStopPart(t, 2)
}

func TestManagingArchitectCannotUndoAStopThatReachedItsChildPart3(t *testing.T) {
	t.Parallel()
	requireManagingStopPart(t, 3)
}

// managingStopParts is the count of the functions
// TestManagingArchitectCannotUndoAStopThatReachedItsChildPartN above.
const managingStopParts = 3

func requireManagingStopPart(t *testing.T, part int) {
	t.Helper()
	patch := issuestatetest.ChildStatusRoutes[1]
	for _, project := range testserver.ManagementProjects {
		t.Run(project.Name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.ProvenSessionsRigOn(t, project.Serving)
			stored := testserver.RuleRig{Database: rig.Database}
			architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
			row := 0
			for _, stopper := range issuestatetest.ManagingStopWriters(t, rig) {
				for _, stop := range []struct {
					cause        string
					body         map[string]any
					resumeParent bool
				}{
					{contracts.DispatchStopCauseBacklog, map[string]any{"status": "backlog", "include_children": true}, false},
					{contracts.DispatchStopCauseBacklog, map[string]any{"status": "backlog", "include_children": true}, true},
					{contracts.DispatchStopCauseLabelRemoved, map[string]any{"labels": []string{}}, false},
				} {
					for _, route := range []issuestatetest.ChildStatusRoute{issuestatetest.ChildStatusRoutes[0], issuestatetest.ChildStatusRoutes[1], issuestatetest.ChildStatusRoutes[4]} {
						name := stopper.Name + "/" + stop.cause + "/" + route.Name
						if stop.resumeParent {
							if stopper.Name != "person" || route != patch {
								continue
							}
							name = "after the person resumes the parent"
						}
						row++
						if row%managingStopParts != part%managingStopParts {
							continue
						}
						t.Run(name, func(t *testing.T) {
							root := rig.Issue(t, []string{"legion"}, "", "in_progress")
							parent := rig.Issue(t, []string{"legion"}, root, "in_progress")
							rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
							parked := rig.Issue(t, nil, parent, "in_progress")
							apitest.RequireTaken(t, "the architect parks an active child",
								patch.Write(t, rig, architect, parked, "backlog", false), http.StatusOK)
							unstarted := rig.Issue(t, nil, parent, "backlog")
							beforeStop := map[string]int64{parked: rig.LastSeqOf(t, parked), unstarted: rig.LastSeqOf(t, unstarted)}
							apitest.RequireTaken(t, "the "+stopper.Name+" stops the parent",
								stopper.Send(t, http.MethodPatch, "/api/v2/issues/"+parent, stop.body), http.StatusOK)
							notices := stopNotices(t, rig)
							if stop.resumeParent {
								apitest.RequireTaken(t, "the person separately resumes the parent",
									patch.Write(t, rig, stopper, parent, "todo", false), http.StatusOK)
								stored.RequireIssue(t, parent, "todo", root)
							}
							for _, child := range []struct{ name, key string }{{"architect park", parked}, {"never started", unstarted}} {
								t.Run(child.name, func(t *testing.T) {
									stored.RequireIssue(t, child.key, "backlog", parent)
									var reached bool
									for _, notice := range notices {
										if notice.issue == child.key && notice.by == parent && notice.cause == stop.cause && notice.seq > beforeStop[child.key] {
											reached = true
										}
									}
									if !reached {
										t.Fatalf("the stop of %s did not reach %s with cause %q: %+v", parent, child.key, stop.cause, notices)
									}
									before := issuestatetest.ChildStatusSnapshotOf(t, rig, child.key, parent, root)
									resume := route.Write(t, rig, architect, child.key, "todo", false)
									issuestatetest.RequireChildStatusRefusal(t, resume, "STATUS_WRITE_NOT_PERMITTED", "ancestor")
									issuestatetest.RequireChildStatusUnchanged(t, rig, before, child.key, parent, root)
									apitest.RequireTaken(t, "the stopping "+stopper.Name+" can set the child to todo",
										route.Write(t, rig, stopper, child.key, "todo", false), http.StatusOK)
									stored.RequireIssue(t, child.key, "todo", parent)
								})
							}
						})
					}
				}
			}
		})
	}
}

func TestManagingArchitectCannotResumeItsParkAfterTheChildsLegionLabelIsRemoved(t *testing.T) {
	t.Parallel()
	patch := issuestatetest.ChildStatusRoutes[1]
	for _, project := range testserver.ManagementProjects {
		t.Run(project.Name, func(t *testing.T) {
			rig := testserver.ProvenSessionsRigOn(t, project.Serving)
			stored := testserver.RuleRig{Database: rig.Database}
			architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
			parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
			rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
			for _, stopper := range issuestatetest.ManagingStopWriters(t, rig) {
				for _, route := range []issuestatetest.ChildStatusRoute{issuestatetest.ChildStatusRoutes[0], issuestatetest.ChildStatusRoutes[1], issuestatetest.ChildStatusRoutes[4]} {
					for _, restore := range []bool{false, true} {
						if restore && route.Marked {
							continue
						}
						name := stopper.Name + "/" + route.Name
						if restore {
							name += "/restore label"
						} else {
							name += "/status only"
						}
						t.Run(name, func(t *testing.T) {
							child := rig.Issue(t, []string{"legion"}, parent, "in_progress")
							apitest.RequireTaken(t, "the architect parks its active child", patch.Write(t, rig, architect, child, "backlog", false), http.StatusOK)
							seq := apitest.IssueLastSeq(t, rig.Database, child)
							removed := stopper.Send(t, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"labels": []string{}})
							apitest.RequireTaken(t, "the "+stopper.Name+" removes only the child's Legion label", removed, http.StatusOK)
							if got := apitest.DecodeBody[model.Issue](t, removed).Labels; len(got) != 0 {
								t.Fatalf("the child still has labels %v", got)
							}
							stored.RequireIssue(t, child, "backlog", parent)
							var change string
							if err := rig.Database.Pool.QueryRow(t.Context(), `select payload->>'legion_label_change' from events
								where issue_key = $1 and type = 'issue.updated' and seq > $2 order by seq desc limit 1`, child, seq).Scan(&change); err != nil || change != "removed" {
								t.Fatalf("the label removal on %s recorded %q, want removed: %v", child, change, err)
							}
							before := issuestatetest.ChildStatusSnapshotOf(t, rig, child, parent)
							body := map[string]any{"status": "todo"}
							if restore {
								body["labels_add"] = []string{"legion"}
							}
							if route.Marked {
								body["expected_sequence"] = apitest.IssueLastSeq(t, rig.Database, child)
								body["write_id"] = uuid.NewString()
							}
							resume := architect.Send(t, route.Method, "/api/"+route.Version+"/issues/"+child+route.Suffix, body)
							issuestatetest.RequireChildStatusRefusal(t, resume, "STATUS_WRITE_NOT_PERMITTED", "legion label was removed")
							issuestatetest.RequireChildStatusUnchanged(t, rig, before, child, parent)
						})
					}
				}
			}
		})
	}
}

func TestManagingArchitectKeepsItsRefusalsInAnUnlistedProjectWhenItsTokenIsNotForTheProject(t *testing.T) {
	t.Parallel()
	rig := testserver.ProvenSessionsRigOn(t, testserver.UnlistedProject.Serving)
	parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	listing := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	lost := rig.BrokerCredential(t, "the token that lost the project", func(answer *ciphertoken.Introspection) {
		answer.Session, answer.IssuedProjects, answer.Projects = apitest.ChildStatusArchitect, answer.Projects, []string{}
	})
	elsewhere := rig.BrokerCredential(t, "the token for another project", func(answer *ciphertoken.Introspection) {
		answer.Session, answer.Projects = apitest.ChildStatusArchitect, []string{apitest.LegionOtherProject}
	})
	const byAPerson = "only a person or the project's controller"
	for _, scenario := range []struct{ name, start, from, to, listing, notListing string }{
		{"a paused child to todo", "todo", "triage", "todo", "paused", "paused"},
		{"a started child to todo", "in_progress", "in_progress", "todo", "already started", "already started"},
		{"a child in backlog to work", "backlog", "backlog", "in_progress", byAPerson, byAPerson},
		{"a child in icebox to work", "icebox", "icebox", "in_progress", byAPerson, byAPerson},
		{"a child at work to backlog", "in_progress", "in_progress", "backlog", "", byAPerson},
		{"a new child to todo", "triage", "triage", "todo", "", ""},
	} {
		for _, as := range []struct {
			name, refusal string
			token         apitest.LegionCredential
		}{
			{"listing", scenario.listing, listing}, {"lost", scenario.notListing, lost}, {"for another project", scenario.notListing, elsewhere},
		} {
			for _, route := range []issuestatetest.ChildStatusRoute{issuestatetest.ChildStatusRoutes[0], issuestatetest.ChildStatusRoutes[1], issuestatetest.ChildStatusRoutes[4]} {
				t.Run(scenario.name+"/"+as.name+"/"+route.Name, func(t *testing.T) {
					stored := testserver.RuleRig{Database: rig.Database}
					child := rig.Issue(t, nil, parent, scenario.start)
					if scenario.start != scenario.from {
						testserver.SetChildStatusAsPerson(t, rig, child, scenario.from)
					}
					stored.RequireIssue(t, child, scenario.from, parent)
					before := issuestatetest.ChildStatusSnapshotOf(t, rig, child, parent)
					answer := route.Write(t, rig, as.token, child, scenario.to, false)
					if as.refusal == "" {
						apitest.RequireTaken(t, scenario.name, answer, http.StatusOK)
						stored.RequireIssue(t, child, scenario.to, parent)
						return
					}
					issuestatetest.RequireChildStatusRefusal(t, answer, "STATUS_WRITE_NOT_PERMITTED", as.refusal)
					issuestatetest.RequireChildStatusUnchanged(t, rig, before, child, parent)
				})
			}
		}
	}
}

func TestManagingArchitectCanAdmitANeverRunChildAfterBacklogPlacement(t *testing.T) {
	t.Parallel()
	for _, project := range testserver.ManagementProjects {
		t.Run(project.Name, func(t *testing.T) {
			rig := testserver.ProvenSessionsRigOn(t, project.Serving)
			parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
			rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
			architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
			patch := issuestatetest.ChildStatusRoutes[1]
			stored := testserver.RuleRig{Database: rig.Database}
			for _, placer := range issuestatetest.ManagingStopWriters(t, rig) {
				t.Run(placer.Name, func(t *testing.T) {
					child := rig.Issue(t, nil, parent, "triage")
					for _, status := range []string{"icebox", "backlog"} {
						apitest.RequireTaken(t, "the "+placer.Name+" places the never-run child in "+status,
							patch.Write(t, rig, placer, child, status, false), http.StatusOK)
						stored.RequireIssue(t, child, status, parent)
					}
					if notices := stopNotices(t, rig); len(notices) != 0 {
						t.Fatalf("initial placement wrote stop notices: %+v", notices)
					}
					logStoredChildHistory(t, rig, child)
					apitest.RequireTaken(t, "the architect makes the first admission",
						patch.Write(t, rig, architect, child, "todo", false), http.StatusOK)
					stored.RequireIssue(t, child, "todo", parent)
				})
			}
		})
	}
}

// A child that a person or the project's controller placed in backlog before it ever ran, and that
// its managing architect then admitted to todo, launches its tasks: the task launch gate reads the
// admission as the end of the placement, as the status rules do. Before, the gate read the placement
// as a stop that only a person or the controller could end, so Dispatch refused every launch of the
// admitted child with RUN_REPORT_CONFLICT. A later stop by the placer holds the launches again, and
// the placer's own todo ends that stop. A person who writes through a session with the person's own
// token is a person here too: before, the gate saw neither that person's stop nor that resume.
// A listed project decides the architect's move without proven sessions too, as the rehearsal's
// Dispatch does; a project with neither names no managing architect, so it is not among them.
func TestAChildItsManagingArchitectAdmitsAfterBacklogPlacementLaunchesItsTasks(t *testing.T) {
	t.Parallel()
	type setting struct {
		name string
		rig  func(*testing.T) *testserver.LegionStatusRig
	}
	settings := []setting{{testserver.ListedProject.Name + ", without proven sessions", func(t *testing.T) *testserver.LegionStatusRig {
		serving := testserver.ListedProject.Serving
		serving.Settle = time.Hour
		rig := testserver.NewLegionStatusRigOn(t, serving)
		apitest.RequireTaken(t, "bind the status controller", rig.Credential(t, apitest.LegionDaemonToken).Send(t, http.MethodPut,
			apitest.ControllerAPIPath(apitest.BrokerTestProject), map[string]any{"session": nil, "status_session": apitest.ChildStatusController, "revision": 1}), http.StatusOK)
		return rig
	}}}
	for _, project := range testserver.ManagementProjects {
		settings = append(settings, setting{project.Name + ", with proven sessions", func(t *testing.T) *testserver.LegionStatusRig {
			return testserver.ProvenSessionsRigOn(t, project.Serving)
		}})
	}
	for _, setting := range settings {
		t.Run(setting.name, func(t *testing.T) {
			rig := setting.rig(t)
			parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
			rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
			architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
			patch := issuestatetest.ChildStatusRoutes[1]
			stored := testserver.RuleRig{Database: rig.Database}
			ownToken := rig.Credential(t, "a personal token holding person")
			ownToken.Name = "person's own token"
			for _, placer := range append(issuestatetest.ManagingStopWriters(t, rig), ownToken) {
				t.Run(placer.Name, func(t *testing.T) {
					child := rig.Issue(t, nil, parent, "triage")
					apitest.RequireTaken(t, "the "+placer.Name+" places the never-run child in backlog",
						patch.Write(t, rig, placer, child, "backlog", false), http.StatusOK)
					requireChildLaunchGate(t, rig, child, core.ErrReportStale, "the placement holds the child's task launches")
					apitest.RequireTaken(t, "the architect admits the child",
						patch.Write(t, rig, architect, child, "todo", false), http.StatusOK)
					stored.RequireIssue(t, child, "todo", parent)
					logStoredChildHistory(t, rig, child)
					if role := newestStatusRole(t, rig, child); role != "managing_architect" {
						t.Fatalf("the architect's admission names the status role %q, want managing_architect", role)
					}
					requireChildLaunchGate(t, rig, child, nil, "the architect's admission ends the placement's hold on the launches")
					apitest.RequireTaken(t, "the "+placer.Name+" stops the admitted child",
						patch.Write(t, rig, placer, child, "backlog", false), http.StatusOK)
					requireChildLaunchGate(t, rig, child, core.ErrReportStale, "the placer's later stop holds the launches again")
					apitest.RequireTaken(t, "the "+placer.Name+" resumes the child",
						patch.Write(t, rig, placer, child, "todo", false), http.StatusOK)
					requireChildLaunchGate(t, rig, child, nil, "the placer's todo ends its stop")
				})
			}
		})
	}
}

// newestStatusRole is the status_role of child's newest status change.
func newestStatusRole(t *testing.T, rig *testserver.LegionStatusRig, child string) string {
	t.Helper()
	var role string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(payload->>'status_role', '') from events
		where issue_key = $1 and type = 'issue.updated' and payload->'changed' ? 'status'
		order by seq desc limit 1`, child).Scan(&role); err != nil {
		t.Fatalf("read the newest status change of %s: %v", child, err)
	}
	return role
}

// requireChildLaunchGate asks the gate that every task launch of child passes
// (legionkit.RequireUnstoppedTaskLaunch, as bindTaskLaunch calls it for a local team) for a launch
// that has no binding yet.
func requireChildLaunchGate(t *testing.T, rig *testserver.LegionStatusRig, child string, want error, what string) {
	t.Helper()
	tx, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("%s: begin: %v", what, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	got := legionkit.RequireUnstoppedTaskLaunch(t.Context(), tx, core.RunReportTarget{Issue: child, Run: uuid.NewString()}, 1, child)
	if want == nil && got != nil || want != nil && !errors.Is(got, want) {
		t.Fatalf("%s: the launch gate of %s answered %v, want %v", what, child, got, want)
	}
}

func TestAnInheritedStopKeepsAnotherTeamsExactTaskLaunch(t *testing.T) {
	t.Parallel()
	source, taker, team, take := testserver.ManualOutsideTask(t)
	contract := testserver.NewTourContract(t)
	issuePatch := source.RequireMounted(t, http.MethodPatch, "/issues/{key}")
	launchConfirm := source.RequireMounted(t, http.MethodPut, "/issues/{key}/runs/{run}/launches/{number}")
	launchRead := source.RequireMounted(t, http.MethodGet, "/issues/{key}/runs/{run}/launches/{number}")
	parent := apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "create the ancestor in the source project",
		apitest.DispatchRequest(t, source.Handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": core.LegionProjectOfForTest(source.Issue.Key), "title": "Parent of the task source", "labels": []string{"legion"}, "force": true}, "alice"),
		http.StatusCreated))
	apitest.SetIssueStatus(t, source.Handler, parent.Key, "in_progress")
	contract.Hold(t, issuePatch, apitest.WantStatus(t, "place the backlogged source under the ancestor",
		source.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{"parent": parent.Key}), http.StatusOK))
	attempt := take()
	worker := taker.Worker(t, "session-working-outside-before-inherited-stop")
	binding := uuid.NewString()
	launch := "/runs/" + attempt + "/launches/1"
	contract.Hold(t, launchConfirm, apitest.WantStatus(t, "confirm the exact outside launch",
		source.Call(t, http.MethodPut, launch, taker.Daemon, map[string]any{
			"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": source.LaunchRevision(t, attempt),
		}), http.StatusOK))
	contract.Hold(t, launchRead, apitest.WantStatus(t, "the outside worker reads the launch before the stop",
		source.Call(t, http.MethodGet, launch+"?task=work", worker, nil), http.StatusOK))

	contract.Hold(t, issuePatch, apitest.WantStatus(t, "a person stops the ancestor",
		apitest.DispatchRequest(t, source.Handler, http.MethodPatch, "/api/v2/issues/"+parent.Key,
			map[string]any{"status": "backlog", "include_children": true}, "alice"), http.StatusOK))
	notice := apitest.NewestEventPayload[model.IssueStoppedEventPayload](t, source.Database, contracts.DispatchIssueStopped, source.Issue.Key)
	if notice.By != parent.Key || notice.Cause != contracts.DispatchStopCauseBacklog {
		t.Fatalf("the source did not receive its ancestor's backlog stop: %+v", notice)
	}
	workflow := source.HeldWorkflow(t, contract)
	slot := apitest.TaskSlotIn(t, workflow, "work")
	held := apitest.TaskAttemptIn(t, workflow, attempt)
	if slot.Attempt != attempt || slot.TeamRun != team || slot.ClosedAt != nil || slot.ReleaseRequired ||
		!held.Current || held.TeamIssue != taker.Issue.Key || held.LatestLaunch() == nil || held.LatestLaunch().Session != worker.Token {
		t.Fatalf("the ancestor stop changed the other team's task or launch: slot=%+v attempt=%+v", slot, held)
	}
	contract.Hold(t, launchRead, apitest.WantStatus(t, "the outside worker still reads the exact launch after the inherited stop",
		source.Call(t, http.MethodGet, launch+"?task=work", worker, nil), http.StatusOK))
	contract.Hold(t, issuePatch, apitest.WantStatus(t, "a person stops the executing team's own issue",
		taker.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{"status": "backlog"}), http.StatusOK))
	refused := source.Call(t, http.MethodGet, launch+"?task=work", worker, nil)
	contract.HoldStatusOrDefault(t, launchRead, refused)
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, refused); refused.Code != http.StatusConflict || refusal.Code != "RUN_REPORT_CONFLICT" {
		t.Errorf("status=%d body=%s, want 409 RUN_REPORT_CONFLICT", refused.Code, refused.Body.String())
	}
}

func TestAnArchitectsLaterParkCannotClearARecordedStop(t *testing.T) {
	t.Parallel()
	patch := newHeldIssuePatch(t)
	for _, project := range testserver.ManagementProjects {
		t.Run(project.Name, func(t *testing.T) {
			rig := testserver.ProvenSessionsRigOn(t, project.Serving)
			stored := testserver.RuleRig{Database: rig.Database}
			architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
			for _, stopper := range issuestatetest.ManagingStopWriters(t, rig) {
				for _, cause := range []string{"ancestor", "child label", "own status", "repeat backlog"} {
					t.Run(stopper.Name+"/"+cause, func(t *testing.T) {
						parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
						rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
						initial := "in_progress"
						if cause == "repeat backlog" {
							initial = "backlog"
						}
						child := rig.Issue(t, []string{"legion"}, parent, initial)
						reason := stopper.Name + " stopped"
						switch cause {
						case "ancestor":
							apitest.RequireTaken(t, "stop the parent without rewriting the child's status",
								patch.Write(t, rig, stopper, parent, "backlog", false), http.StatusOK)
							if notice := apitest.NewestEventPayload[model.IssueStoppedEventPayload](t, rig.Database, contracts.DispatchIssueStopped, child); notice.By != parent {
								t.Fatalf("the stop of %s did not reach %s: %+v", parent, child, notice)
							}
							reason = "ancestor"
						case "child label":
							apitest.RequireTaken(t, "remove the active child's Legion label",
								patch.Hold(t, stopper.Send(t, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"labels": []string{}})), http.StatusOK)
							reason = "legion label was removed"
						default:
							apitest.RequireTaken(t, "stop the child in backlog", patch.Write(t, rig, stopper, child, "backlog", false), http.StatusOK)
							apitest.RequireTaken(t, "the stopping writer makes a status change other than Todo",
								patch.Write(t, rig, stopper, child, "in_progress", false), http.StatusOK)
						}
						logStoredChildHistory(t, rig, child)
						stored.RequireIssue(t, child, "in_progress", parent)
						apitest.RequireTaken(t, "the architect parks the child after the stop",
							patch.Write(t, rig, architect, child, "backlog", false), http.StatusOK)
						before := issuestatetest.ChildStatusSnapshotOf(t, rig, child, parent)
						issuestatetest.RequireChildStatusRefusal(t, patch.Write(t, rig, architect, child, "todo", false),
							"STATUS_WRITE_NOT_PERMITTED", reason)
						issuestatetest.RequireChildStatusUnchanged(t, rig, before, child, parent)

						apitest.RequireTaken(t, "the stopping writer sets the child to todo", patch.Write(t, rig, stopper, child, "todo", false), http.StatusOK)
						apitest.RequireTaken(t, "the authorized writer makes the child active again", patch.Write(t, rig, stopper, child, "in_progress", false), http.StatusOK)
						apitest.RequireTaken(t, "the architect parks the new work", patch.Write(t, rig, architect, child, "backlog", false), http.StatusOK)
						apitest.RequireTaken(t, "the architect resumes its new park", patch.Write(t, rig, architect, child, "todo", false), http.StatusOK)
						stored.RequireIssue(t, child, "todo", parent)
					})
				}
			}
		})
	}
}

func TestAManagingArchitectCannotStartAPersonOrControllerStoppedChildFromTriage(t *testing.T) {
	t.Parallel()
	patch := issuestatetest.ChildStatusRoutes[1]
	for _, project := range testserver.ManagementProjects {
		t.Run(project.Name, func(t *testing.T) {
			rig := testserver.ProvenSessionsRigOn(t, project.Serving)
			parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
			rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
			architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
			for _, stopper := range issuestatetest.ManagingStopWriters(t, rig) {
				for _, status := range model.IssueStatusesInFlight {
					t.Run(stopper.Name+"/"+status, func(t *testing.T) {
						child := rig.Issue(t, nil, parent, "todo")
						apitest.RequireTaken(t, "the "+stopper.Name+" stops the waiting child in triage",
							patch.Write(t, rig, stopper, child, "triage", false), http.StatusOK)
						(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, "triage", parent)
						before := issuestatetest.ChildStatusSnapshotOf(t, rig, child, parent)
						issuestatetest.RequireChildStatusRefusal(t, patch.Write(t, rig, architect, child, status, false), "STATUS_WRITE_NOT_PERMITTED", "")
						issuestatetest.RequireChildStatusUnchanged(t, rig, before, child, parent)
					})
				}
			}
		})
	}
}

func TestChildHistoryRecordsAReasonedCancellation(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	f.foldChild(t)
	logStoredChildHistory(t, f.rig, f.child)
	stopped, err := legion.UnclearedChildStop(t.Context(), f.rig.Database.Pool, f.child, apitest.ChildStatusArchitect,
		append([]string{model.IssueStatusTriage}, model.IssueStatusesParked...))
	if err != nil || stopped != "The child was closed as cancelled." {
		t.Fatalf("the cancelled child has stop %q: %v", stopped, err)
	}
	started, paused, err := legion.ChildStartHistory(t.Context(), f.rig.Database.Pool, apitest.BrokerTestProject, f.child, model.IssueStatusesInFlight)
	if err != nil || !started || !paused {
		t.Fatalf("the cancelled child has started=%v paused=%v, want both true: %v", started, paused, err)
	}
}

func TestAControllersTodoFromAnActiveStatusClearsTheChildStop(t *testing.T) {
	t.Parallel()
	rig := testserver.ProvenSessionsRigOn(t, testserver.UnlistedProject.Serving)
	patch := issuestatetest.ChildStatusRoutes[1]
	parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	child := rig.Issue(t, nil, parent, "in_progress")
	architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	controller := rig.ProvenSession(t, apitest.ChildStatusController)
	apitest.RequireTaken(t, "a person stops the parent without changing the child's status", rig.AsPerson(t, http.MethodPatch,
		"/api/v2/issues/"+parent, map[string]any{"status": "backlog"}), http.StatusOK)
	(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, "in_progress", parent)
	apitest.RequireTaken(t, "the controller resumes the still-in-progress child",
		patch.Write(t, rig, controller, child, "todo", false), http.StatusOK)
	var role string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(payload->>'status_role', '') from events
		where issue_key = $1 and type = 'issue.updated' and payload->'changed' ? 'status'
		order by seq desc limit 1`, child).Scan(&role); err != nil || role != "controller" {
		t.Fatalf("the controller's Todo recorded status_role=%q, want controller: %v", role, err)
	}
	apitest.RequireTaken(t, "the controller marks the resumed child active",
		patch.Write(t, rig, controller, child, "in_progress", false), http.StatusOK)
	apitest.RequireTaken(t, "the architect parks the newly authorized work",
		patch.Write(t, rig, architect, child, "backlog", false), http.StatusOK)
	apitest.RequireTaken(t, "the architect can resume its new park",
		patch.Write(t, rig, architect, child, "todo", false), http.StatusOK)
}

func TestAPersonsBearerTodoClearsTheChildStop(t *testing.T) {
	t.Parallel()
	for _, project := range testserver.ManagementProjects {
		t.Run(project.Name, func(t *testing.T) {
			rig := testserver.ProvenSessionsRigOn(t, project.Serving)
			patch := issuestatetest.ChildStatusRoutes[1]
			parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
			rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
			child := rig.Issue(t, nil, parent, "in_progress")
			stored := testserver.RuleRig{Database: rig.Database}
			person := rig.Credential(t, "a personal token holding person")
			architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
			apitest.RequireTaken(t, "the person using a bearer token stops the child in triage",
				patch.Write(t, rig, person, child, "triage", false), http.StatusOK)
			stored.RequireIssue(t, child, "triage", parent)
			before := issuestatetest.ChildStatusSnapshotOf(t, rig, child, parent)
			issuestatetest.RequireChildStatusRefusal(t, patch.Write(t, rig, architect, child, "in_progress", false),
				"STATUS_WRITE_NOT_PERMITTED", "")
			issuestatetest.RequireChildStatusUnchanged(t, rig, before, child, parent)
			apitest.RequireTaken(t, "the same person sets the child to Todo",
				patch.Write(t, rig, person, child, "todo", false), http.StatusOK)
			apitest.RequireTaken(t, "the person marks the resumed child active",
				patch.Write(t, rig, person, child, "in_progress", false), http.StatusOK)
			apitest.RequireTaken(t, "the architect parks the newly authorized work",
				patch.Write(t, rig, architect, child, "backlog", false), http.StatusOK)
			apitest.RequireTaken(t, "the architect can resume its new park",
				patch.Write(t, rig, architect, child, "todo", false), http.StatusOK)
			stored.RequireIssue(t, child, "todo", parent)
		})
	}
}

func TestAnUnlistedCancelledChildNeedsAnAuthorizedTodo(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	f.foldChild(t)
	patch := issuestatetest.ChildStatusRoutes[1]
	rig := f.rig
	architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	controller := rig.ProvenSession(t, apitest.ChildStatusController)
	before := issuestatetest.ChildStatusSnapshotOf(t, rig, f.child, f.parent)
	issuestatetest.RequireChildStatusRefusal(t, patch.Write(t, rig, architect, f.child, "todo", false),
		"STATUS_WRITE_NOT_PERMITTED", "closed as cancelled")
	issuestatetest.RequireChildStatusUnchanged(t, rig, before, f.child, f.parent)
	apitest.RequireTaken(t, "the controller reopens the cancelled child to Todo",
		patch.Write(t, rig, controller, f.child, "todo", false), http.StatusOK)
	apitest.RequireTaken(t, "the controller marks the resumed child active",
		patch.Write(t, rig, controller, f.child, "in_progress", false), http.StatusOK)
	apitest.RequireTaken(t, "the architect parks the newly authorized work",
		patch.Write(t, rig, architect, f.child, "backlog", false), http.StatusOK)
	apitest.RequireTaken(t, "the architect can resume its new park",
		patch.Write(t, rig, architect, f.child, "todo", false), http.StatusOK)
	(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, f.child, "todo", f.parent)
}

func TestManagingArchitectCascadeParkKeepsItsProvenance(t *testing.T) {
	t.Parallel()
	patch := newHeldIssuePatch(t)
	for _, project := range testserver.ManagementProjects {
		t.Run(project.Name, func(t *testing.T) {
			rig := testserver.ProvenSessionsRigOn(t, project.Serving)
			stored := testserver.RuleRig{Database: rig.Database}
			architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
			const successor = "ses-successor-of-cascade-architect"
			for _, scenario := range []struct {
				name, childStatus, refusal string
				includeChildren            bool
			}{
				{"same architect resumes its cascade", "in_progress", "", true},
				{"another managing session cannot resume the notice", "backlog", "another session parked this child", true},
				{"a later person stop supersedes the cascade", "in_progress", "ancestor stopped this child", true},
				{"same architect parks a descendant that stayed active", "in_progress", "", false},
			} {
				t.Run(scenario.name, func(t *testing.T) {
					root := rig.Issue(t, []string{"legion"}, "", "in_progress")
					parent := rig.Issue(t, nil, root, "in_progress")
					child := rig.Issue(t, nil, parent, scenario.childStatus)
					rig.PublishRoles(t, root, testserver.ArchitectOf(apitest.ChildStatusArchitect))
					apitest.RequireTaken(t, "the managing architect parks the parent",
						patch.Hold(t, architect.Send(t, http.MethodPatch, "/api/v2/issues/"+parent,
							map[string]any{"status": "backlog", "include_children": scenario.includeChildren})), http.StatusOK)
					stored.RequireIssue(t, parent, "backlog", root)
					notice := apitest.NewestEventPayload[model.IssueStoppedEventPayload](t, rig.Database, contracts.DispatchIssueStopped, child)
					if notice.By != parent || notice.Cause != contracts.DispatchStopCauseBacklog {
						t.Fatalf("the child's stop notice is %+v, want the parent's backlog stop", notice)
					}
					if !scenario.includeChildren {
						stored.RequireIssue(t, child, "in_progress", parent)
						apitest.RequireTaken(t, "the architect parks the child itself",
							patch.Write(t, rig, architect, child, "backlog", false), http.StatusOK)
					}
					stored.RequireIssue(t, child, "backlog", parent)

					writer := architect
					switch scenario.refusal {
					case "another session parked this child":
						rig.PublishRoles(t, root, testserver.ArchitectOf(successor))
						writer = rig.ProvenSession(t, successor)
					case "ancestor stopped this child":
						for _, status := range []string{"todo", "backlog"} {
							apitest.RequireTaken(t, "the person moves the parent to "+status, patch.Hold(t, rig.AsPerson(t, http.MethodPatch,
								"/api/v2/issues/"+parent, map[string]any{"status": status})), http.StatusOK)
							stored.RequireIssue(t, child, "backlog", parent)
						}
						stop := apitest.NewestEventPayload[model.IssueStoppedEventPayload](t, rig.Database, contracts.DispatchIssueStopped, child)
						if stop.By != parent || stop.BySeq <= notice.BySeq {
							t.Fatalf("the later person stop %+v did not supersede the architect's %+v", stop, notice)
						}
					}
					before := issuestatetest.ChildStatusSnapshotOf(t, rig, child, parent, root)
					resume := patch.Write(t, rig, writer, child, "todo", false)
					if scenario.refusal != "" {
						issuestatetest.RequireChildStatusRefusal(t, resume, "STATUS_WRITE_NOT_PERMITTED", scenario.refusal)
						issuestatetest.RequireChildStatusUnchanged(t, rig, before, child, parent, root)
						return
					}
					apitest.RequireTaken(t, "the same architect resumes the child", resume, http.StatusOK)
					stored.RequireIssue(t, child, "todo", parent)
					stored.RequireIssue(t, parent, "backlog", root)
				})
			}
		})
	}
}

func TestRemovingTheChildsLegionLabelAndSettingTodoStillStopsIt(t *testing.T) {
	t.Parallel()
	patch := issuestatetest.ChildStatusRoutes[1]
	for _, project := range testserver.ManagementProjects {
		t.Run(project.Name, func(t *testing.T) {
			rig := testserver.ProvenSessionsRigOn(t, project.Serving)
			stored := testserver.RuleRig{Database: rig.Database}
			parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
			rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
			architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
			for _, stopper := range issuestatetest.ManagingStopWriters(t, rig) {
				for _, remedy := range []bool{false, true} {
					name := stopper.Name + "/same_write_stops"
					if remedy {
						name = stopper.Name + "/later_todo_clears_stop"
					}
					t.Run(name, func(t *testing.T) {
						child := rig.Issue(t, []string{"legion", "keep"}, parent, "in_progress")
						apitest.RequireTaken(t, "the writer removes only the Legion label and sets Todo",
							stopper.Send(t, http.MethodPatch, "/api/v2/issues/"+child,
								map[string]any{"labels": []string{"keep"}, "status": "todo"}), http.StatusOK)
						stored.RequireIssue(t, child, "todo", parent)
						event := apitest.NewestEventPayload[model.IssueEventPayload](t, rig.Database, "issue.updated", child)
						if event.Status != "todo" || event.LegionLabelChange != "removed" ||
							!slices.Equal(event.Labels, []string{"keep"}) || !slices.Contains(event.Changed, "status") {
							t.Fatalf("the same issue event must record both the Todo and label removal: status=%q label_change=%q labels=%v changed=%v",
								event.Status, event.LegionLabelChange, event.Labels, event.Changed)
						}
						logStoredChildHistory(t, rig, child)
						apitest.RequireTaken(t, "the writer marks the child active", patch.Write(t, rig, stopper, child, "in_progress", false), http.StatusOK)
						apitest.RequireTaken(t, "the architect parks the active child", patch.Write(t, rig, architect, child, "backlog", false), http.StatusOK)
						stored.RequireIssue(t, child, "backlog", parent)
						if !remedy {
							before := issuestatetest.ChildStatusSnapshotOf(t, rig, child, parent)
							issuestatetest.RequireChildStatusRefusal(t, patch.Write(t, rig, architect, child, "todo", false),
								"STATUS_WRITE_NOT_PERMITTED", "legion label was removed")
							issuestatetest.RequireChildStatusUnchanged(t, rig, before, child, parent)
							return
						}
						apitest.RequireTaken(t, "the same writer clears the stop with a later Todo", patch.Write(t, rig, stopper, child, "todo", false), http.StatusOK)
						apitest.RequireTaken(t, "the writer marks the resumed child active", patch.Write(t, rig, stopper, child, "in_progress", false), http.StatusOK)
						apitest.RequireTaken(t, "the architect parks the resumed child", patch.Write(t, rig, architect, child, "backlog", false), http.StatusOK)
						apitest.RequireTaken(t, "the architect resumes its new park", patch.Write(t, rig, architect, child, "todo", false), http.StatusOK)
						stored.RequireIssue(t, child, "todo", parent)
					})
				}
			}
		})
	}
}

func TestAnArchitectCannotMaskAnEarlierParkByAnotherWriter(t *testing.T) {
	t.Parallel()
	patch := newHeldIssuePatch(t)
	for _, project := range testserver.ManagementProjects {
		t.Run(project.Name, func(t *testing.T) {
			rig := testserver.ProvenSessionsRigOn(t, project.Serving)
			stored := testserver.RuleRig{Database: rig.Database}
			original := rig.ProvenSession(t, apitest.ChildStatusArchitect)
			const nextSession = "ses-architect-after-an-earlier-park"
			for _, scenario := range []struct{ name, reason string }{
				{"inherited park", "another session parked this child. the stop came from an ancestor"},
				{"direct park", "another session parked"},
				{"unknown actor", "cannot verify who parked"},
			} {
				t.Run(scenario.name, func(t *testing.T) {
					root := rig.Issue(t, []string{"legion"}, "", "in_progress")
					parent := rig.Issue(t, nil, root, "in_progress")
					child := rig.Issue(t, nil, parent, "in_progress")
					rig.PublishRoles(t, root, testserver.ArchitectOf(apitest.ChildStatusArchitect))
					person := rig.Credential(t, apitest.LegionBrowserSignIn)
					if scenario.name == "inherited park" {
						apitest.RequireTaken(t, "the original architect parks the parent without moving the child",
							patch.Write(t, rig, original, parent, "backlog", false), http.StatusOK)
						if notice := apitest.NewestEventPayload[model.IssueStoppedEventPayload](t, rig.Database, contracts.DispatchIssueStopped, child); notice.By != parent {
							t.Fatalf("the child received %+v, want a notice from %s", notice, parent)
						}
					} else {
						apitest.RequireTaken(t, "the original architect parks the child directly",
							patch.Write(t, rig, original, child, "backlog", false), http.StatusOK)
						if scenario.name == "unknown actor" {
							apitest.SeedExec(t, rig.Database, "keep the older park without actor proof", `update events
								set actor = actor - 'proven' where issue_key = $1 and type = 'issue.updated'
								and payload->>'status' = 'backlog' and payload->'changed' ? 'status'`, child)
						}
						apitest.RequireTaken(t, "the person moves the child to In Progress without a Todo",
							patch.Write(t, rig, person, child, "in_progress", false), http.StatusOK)
					}
					stored.RequireIssue(t, child, "in_progress", parent)
					rig.PublishRoles(t, root, testserver.ArchitectOf(nextSession))
					successor := rig.ProvenSession(t, nextSession)
					apitest.RequireTaken(t, "the current architect parks the active child",
						patch.Write(t, rig, successor, child, "backlog", false), http.StatusOK)
					before := issuestatetest.ChildStatusSnapshotOf(t, rig, child, parent, root)
					resume := patch.Write(t, rig, successor, child, "todo", false)
					issuestatetest.RequireChildStatusRefusal(t, resume, "STATUS_WRITE_NOT_PERMITTED", scenario.reason)
					issuestatetest.RequireChildStatusUnchanged(t, rig, before, child, parent, root)

					apitest.RequireTaken(t, "the person sets the child to Todo later",
						patch.Write(t, rig, person, child, "todo", false), http.StatusOK)
					apitest.RequireTaken(t, "the person marks the resumed child active",
						patch.Write(t, rig, person, child, "in_progress", false), http.StatusOK)
					apitest.RequireTaken(t, "the current architect parks the resumed child",
						patch.Write(t, rig, successor, child, "backlog", false), http.StatusOK)
					apitest.RequireTaken(t, "the current architect resumes its new park",
						patch.Write(t, rig, successor, child, "todo", false), http.StatusOK)
					stored.RequireIssue(t, child, "todo", parent)
				})
			}
		})
	}
}

func TestAPersonsBearerTodoClearsTheChildStopWithProofOff(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRigOn(t, testserver.ListedProject.Serving)
	patch := issuestatetest.ChildStatusRoutes[1]
	parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
	child := rig.Issue(t, nil, parent, "in_progress")
	rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	person := rig.Credential(t, "a personal token holding person")
	architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	stored := testserver.RuleRig{Database: rig.Database}
	for _, status := range []string{"backlog", "todo", "in_progress"} {
		apitest.RequireTaken(t, "the person uses a personal token to move the child to "+status,
			patch.Write(t, rig, person, child, status, false), http.StatusOK)
		stored.RequireIssue(t, child, status, parent)
	}
	logStoredChildHistory(t, rig, child)
	apitest.RequireTaken(t, "the architect parks the resumed child",
		patch.Write(t, rig, architect, child, "backlog", false), http.StatusOK)
	apitest.RequireTaken(t, "the architect resumes its own park",
		patch.Write(t, rig, architect, child, "todo", false), http.StatusOK)
	stored.RequireIssue(t, child, "todo", parent)
}

func logStoredChildHistory(t *testing.T, rig *testserver.LegionStatusRig, child string) {
	t.Helper()
	rows, err := rig.Database.Pool.Query(t.Context(), `select jsonb_build_object(
		'seq', seq, 'type', type, 'status', payload->'status', 'changed', payload->'changed',
		'status_role', payload->'status_role', 'status_rights', payload->'status_rights',
		'actor_kind', actor->'kind', 'cause', payload->'cause', 'label_change', payload->'legion_label_change',
		'disposition', payload->'close'->'disposition')::text
		from events where issue_key = $1 and type in ('issue.created', 'issue.updated', 'issue.closed', $2)
		order by seq`, child, contracts.DispatchIssueStopped)
	if err != nil {
		t.Fatalf("read stored history for %s: %v", child, err)
	}
	defer rows.Close()
	for rows.Next() {
		var event string
		if err := rows.Scan(&event); err != nil {
			t.Fatalf("read an event for %s: %v", child, err)
		}
		t.Logf("stored child event %s", event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read stored history for %s: %v", child, err)
	}
}
