//go:build testhooks

package issues_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestManagingParentParkAndResume(t *testing.T) {
	t.Parallel()
	for _, project := range testserver.ManagementProjects {
		t.Run(project.Name, func(t *testing.T) {
			rig := testserver.ProvenSessionsRigOn(t, project.Serving)
			parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
			rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
			architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
			for _, route := range childStatusRoutes {
				t.Run(route.name, func(t *testing.T) {
					child := rig.Issue(t, nil, parent, "in_progress")
					apitest.RequireTaken(t, "the managing parent parks its active child", route.Write(t, rig, architect, child, "backlog", false), http.StatusOK)
					(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, "backlog", parent)
					requireManagingParkHistory(t, rig, parent, child)
					apitest.RequireTaken(t, "a person edits the parked child's title", rig.AsPerson(t, http.MethodPatch,
						"/api/v2/issues/"+child, map[string]any{"title": "Renamed while parked"}), http.StatusOK)
					apitest.RequireTaken(t, "the managing parent resumes its own park", route.Write(t, rig, architect, child, "todo", false), http.StatusOK)
					(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, "todo", parent)
					(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, parent, "in_progress", "")
				})
			}
		})
	}
}

func requireManagingParkHistory(t *testing.T, rig *testserver.LegionStatusRig, parent, child string) {
	t.Helper()
	var actor, recordedParent, role string
	var proved bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select actor->>'id', actor->'proven' = 'true'::jsonb,
		payload->>'parent', payload->>'status_role' from events
		where issue_key = $1 and type = 'issue.updated' and payload->'changed' @> '["status"]'
		and payload->>'status' = 'backlog' order by seq desc limit 1`, child).
		Scan(&actor, &proved, &recordedParent, &role); err != nil || actor != apitest.ChildStatusArchitect || !proved || recordedParent != parent || role != "managing_parent" {
		t.Fatalf("child park event has actor %q (proven %v), parent %q, role %q: %v", actor, proved, recordedParent, role, err)
	}
	var from, to, parentActor string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select payload->>'from', payload->>'to', actor->>'id'
		from events where issue_key = $1 and type = 'child.status' and payload->>'child_key' = $2 order by seq desc limit 1`,
		parent, child).Scan(&from, &to, &parentActor); err != nil || from != "in_progress" || to != "backlog" || parentActor != actor {
		t.Fatalf("parent child.status event has %s to %s from actor %q, want in_progress to backlog from %q: %v", from, to, parentActor, actor, err)
	}
}

func TestManagingParentResumeRefusals(t *testing.T) {
	t.Parallel()
	started := time.Now()
	markedAt, current := started, "other"
	phases := make(map[string]time.Duration)
	leaves := 0
	mark := func(next string) {
		now := time.Now()
		phases[current] += now.Sub(markedAt)
		markedAt, current = now, next
	}
	testcleanup.Add(t, func() {
		mark("other")
		t.Logf("phase wall time leaves=%d rig=%s parent=%s roles=%s child=%s scenario=%s snapshots=%s refusal=%s rig_cleanup=%s other=%s total=%s",
			leaves, phases["rig"], phases["parent"], phases["roles"], phases["child"], phases["scenario"], phases["snapshots"], phases["refusal"],
			phases["rig cleanup"], phases["other"], markedAt.Sub(started))
	})
	for _, project := range testserver.ManagementProjects {
		t.Run(project.Name, func(t *testing.T) {
			testcleanup.Add(t, func() { mark("other") })
			mark("rig")
			rig := testserver.ProvenSessionsRigOn(t, project.Serving)
			architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
			controller := rig.ProvenSession(t, apitest.ChildStatusController)
			testcleanup.Add(t, func() { mark("rig cleanup") })
			mark("other")
			const successor = "ses-r35-successor"
			for _, version := range []string{"v1", "v2"} {
				t.Run(version, func(t *testing.T) {
					patch := childStatusRoute{method: http.MethodPatch, version: version}
					for _, scenario := range []struct{ name, reason string }{
						{"person stop", "a person stopped"},
						{"controller stop", "controller stopped"},
						{"unknown prior actor", "cannot verify who parked"},
						{"older park without a recorded permission", "cannot verify the permission used"},
						{"changed parent", "the child's parent changed"},
						{"removed authority", "current managing architect"},
						{"replacement architect", "another session parked"},
						{"later person stop while parked", "a person stopped"},
						{"later controller stop while parked", "controller stopped"},
						{"later move to icebox while parked", "a person stopped"},
					} {
						t.Run(scenario.name, func(t *testing.T) {
							defer mark("other")
							leaves++
							mark("parent")
							parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
							mark("roles")
							rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
							mark("child")
							child := rig.Issue(t, nil, parent, "in_progress")
							mark("scenario")
							caller := architect
							switch scenario.name {
							case "person stop":
								testserver.SetChildStatusAsPerson(t, rig, child, "backlog")
							case "controller stop":
								apitest.RequireTaken(t, "the controller stops the child", patch.Write(t, rig, controller, child, "backlog", false), http.StatusOK)
							case "unknown prior actor":
								apitest.RequireTaken(t, "the managing parent parks the child", patch.Write(t, rig, architect, child, "backlog", false), http.StatusOK)
								apitest.SeedExec(t, rig.Database, "historical event without a proven stopping session", `update events
							set actor = jsonb_build_object('kind', 'session', 'id', $2::text)
							where issue_key = $1 and type = 'issue.updated'
							and payload->'changed' @> '["status"]' and payload->>'status' = 'backlog'`, child, apitest.ChildStatusArchitect)
							default:
								apitest.RequireTaken(t, "the managing parent parks the child", patch.Write(t, rig, architect, child, "backlog", false), http.StatusOK)
								switch scenario.name {
								case "older park without a recorded permission":
									apitest.SeedExec(t, rig.Database, "older park with actor proof only", `update events
										set payload = payload - 'status_role' - 'status_rights'
										where issue_key = $1 and type = 'issue.updated'
										and payload->'changed' @> '["status"]' and payload->>'status' = 'backlog'`, child)
								case "changed parent":
									replacement := rig.Issue(t, []string{"legion"}, "", "in_progress")
									rig.PublishRoles(t, replacement, testserver.ArchitectOf(apitest.ChildStatusArchitect))
									apitest.RequireTaken(t, "the person changes the parent", rig.AsPerson(t, http.MethodPatch,
										"/api/"+version+"/issues/"+child, map[string]any{"parent": replacement}), http.StatusOK)
								case "removed authority":
									rig.PublishRoles(t, parent)
								case "replacement architect":
									rig.PublishRoles(t, parent, testserver.ArchitectOf(successor))
									caller = rig.ProvenSession(t, successor)
								case "later person stop while parked":
									testserver.SetChildStatusAsPerson(t, rig, child, "backlog")
								case "later controller stop while parked":
									apitest.RequireTaken(t, "the controller stops the parked child while editing its title", controller.Send(t, http.MethodPatch,
										"/api/"+version+"/issues/"+child, map[string]any{"status": "backlog", "title": "Stopped by the controller"}), http.StatusOK)
								case "later move to icebox while parked":
									testserver.SetChildStatusAsPerson(t, rig, child, "icebox")
								}
							}
							mark("snapshots")
							before := childStatusSnapshotOf(t, rig, child)
							mark("refusal")
							requireChildStatusRefusal(t, patch.Write(t, rig, caller, child, "todo", false), "STATUS_WRITE_NOT_PERMITTED", scenario.reason)
							mark("snapshots")
							requireChildStatusUnchanged(t, rig, before, child)
						})
					}
				})
			}
		})
	}
}

func TestR35PersonOrControllerStopFencesAnIntermediateStatus(t *testing.T) {
	t.Parallel()
	patch := childStatusRoute{method: http.MethodPatch, version: "v2"}
	for _, project := range testserver.ManagementProjects {
		t.Run(project.Name, func(t *testing.T) {
			rig := testserver.ProvenSessionsRigOn(t, project.Serving)
			stored := testserver.RuleRig{Database: rig.Database}
			parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
			rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
			architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
			controller := rig.ProvenSession(t, apitest.ChildStatusController)
			for _, stop := range []string{"person", "controller"} {
				t.Run(stop, func(t *testing.T) {
					child := rig.Issue(t, nil, parent, "in_progress")
					if stop == "person" {
						apitest.RequireTaken(t, "the person stops the child", rig.AsPerson(t, http.MethodPatch,
							"/api/v2/issues/"+child, map[string]any{"status": "backlog"}), http.StatusOK)
					} else {
						apitest.RequireTaken(t, "the controller stops the child", patch.Write(t, rig, controller, child, "backlog", false), http.StatusOK)
					}
					stored.RequireIssue(t, child, "backlog", parent)
					before := childStatusSnapshotOf(t, rig, child, parent)
					move := patch.Write(t, rig, architect, child, "in_progress", false)
					resume := patch.Write(t, rig, architect, child, "todo", false)
					if move.Code != http.StatusForbidden || resume.Code != http.StatusForbidden {
						t.Errorf("the %s stop: intermediate HTTP %d %s, resume HTTP %d %s", stop, move.Code, move.Body.String(), resume.Code, resume.Body.String())
					} else {
						requireChildStatusRefusal(t, move, "STATUS_WRITE_NOT_PERMITTED", "")
						requireChildStatusRefusal(t, resume, "STATUS_WRITE_NOT_PERMITTED", "")
					}
					requireChildStatusUnchanged(t, rig, before, child, parent)
				})
			}
		})
	}
}

func TestR35UnlistedIntermediateStatusKeepsOtherWritersRights(t *testing.T) {
	t.Parallel()
	rig := testserver.ProvenSessionsRigOn(t, testserver.UnlistedProject.Serving)
	stored := testserver.RuleRig{Database: rig.Database}
	patch := childStatusRoute{method: http.MethodPatch, version: "v2"}
	const childArchitect = "ses-architect-of-the-parked-child"
	for _, writer := range []struct {
		name, session, parentArchitect, statusRole string
	}{
		{name: "child architect", session: childArchitect, parentArchitect: apitest.ChildStatusArchitect},
		{name: "project controller", session: apitest.ChildStatusController, parentArchitect: apitest.ChildStatusArchitect},
		{name: "controller who also manages the child", session: apitest.ChildStatusController, parentArchitect: apitest.ChildStatusController, statusRole: "controller"},
	} {
		t.Run(writer.name, func(t *testing.T) {
			parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
			rig.PublishRoles(t, parent, testserver.ArchitectOf(writer.parentArchitect))
			child := rig.Issue(t, nil, parent, "in_progress")
			rig.PublishRoles(t, child, testserver.ArchitectOf(childArchitect))
			apitest.RequireTaken(t, "the person stops the child", rig.AsPerson(t, http.MethodPatch,
				"/api/v2/issues/"+child, map[string]any{"status": "backlog"}), http.StatusOK)
			stored.RequireIssue(t, child, "backlog", parent)
			before := apitest.IssueLastSeq(t, rig.Database, child)
			as := rig.ProvenSession(t, writer.session)
			apitest.RequireTaken(t, "the writer moves the parked child to in_progress", patch.Write(t, rig, as, child, "in_progress", false), http.StatusOK)
			stored.RequireIssue(t, child, "in_progress", parent)
			var statusRole string
			var marked bool
			if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(payload->>'status_role', ''), payload ? 'status_rights'
				from events where issue_key = $1 and seq > $2 and type = 'issue.updated'
				and payload->'changed' ? 'status' and payload->>'status' = 'in_progress'
				order by seq desc limit 1`, child, before).Scan(&statusRole, &marked); err != nil {
				t.Fatalf("read the committed status event for %s: %v", child, err)
			}
			if statusRole != writer.statusRole || marked {
				t.Errorf("status event role = %q, status_rights present = %t, want role %q and no status_rights", statusRole, marked, writer.statusRole)
			}
		})
	}
}

func TestR35StoppedChildCannotResumeByReparenting(t *testing.T) {
	t.Parallel()
	for _, project := range []struct {
		name    string
		project testserver.ManagementProject
	}{
		{name: "listed", project: testserver.ListedProject},
		{name: "unlisted", project: testserver.UnlistedProject},
	} {
		t.Run(project.name, func(t *testing.T) {
			rig := testserver.ProvenSessionsRigOn(t, project.project.Serving)
			stored := testserver.RuleRig{Database: rig.Database}
			architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
			controller := rig.ProvenSession(t, apitest.ChildStatusController)
			for _, stop := range []string{"person", "controller"} {
				for _, departure := range []string{"clear_parent", "non_legion_parent"} {
					for _, status := range []string{"todo", "in_progress"} {
						t.Run(stop+"/"+departure+"/"+status, func(t *testing.T) {
							parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
							rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
							child := rig.Issue(t, nil, parent, "in_progress")
							path := "/api/v2/issues/" + child
							park := map[string]any{"status": "backlog"}
							if stop == "person" {
								apitest.RequireTaken(t, "the person parks the active child", rig.AsPerson(t, http.MethodPatch, path, park), http.StatusOK)
							} else {
								apitest.RequireTaken(t, "the controller parks the active child", controller.Send(t, http.MethodPatch, path, park), http.StatusOK)
							}
							stored.RequireIssue(t, child, "backlog", parent)

							var outside string
							var destination any
							keys := []string{child, parent}
							if departure == "non_legion_parent" {
								outside = rig.Issue(t, nil, "", "in_progress")
								destination = outside
								keys = append(keys, outside)
							}
							apitest.RequireTaken(t, "the person moves the parked child out of Legion's tree", rig.AsPerson(t, http.MethodPatch, path,
								map[string]any{"parent": destination}), http.StatusOK)
							stored.RequireIssue(t, child, "backlog", outside)
							before := childStatusSnapshotOf(t, rig, keys...)

							response := architect.Send(t, http.MethodPatch, path, map[string]any{"parent": parent, "status": status})
							if response.Code != http.StatusForbidden {
								t.Errorf("reparent and resume returned HTTP %d %s, want 403 STATUS_WRITE_NOT_PERMITTED", response.Code, response.Body.String())
							} else {
								requireChildStatusRefusal(t, response, "STATUS_WRITE_NOT_PERMITTED", "")
							}
							requireChildStatusUnchanged(t, rig, before, keys...)
						})
					}
				}
			}
		})
	}
}

func TestManagingParentCannotUndoARepeatStopBeforeFirstAdmission(t *testing.T) {
	t.Parallel()
	patch := childStatusRoute{method: http.MethodPatch, version: "v2"}
	for _, project := range testserver.ManagementProjects {
		t.Run(project.Name, func(t *testing.T) {
			rig := testserver.ProvenSessionsRigOn(t, project.Serving)
			stored := testserver.RuleRig{Database: rig.Database}
			parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
			rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
			architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
			controller := rig.ProvenSession(t, apitest.ChildStatusController)
			for _, stopper := range []struct {
				name string
				as   apitest.LegionCredential
			}{
				{"person", rig.Credential(t, apitest.LegionBrowserSignIn)},
				{"controller", controller},
			} {
				for _, move := range []bool{false, true} {
					name := stopper.name
					if move {
						name += " with an in-tree move"
					}
					t.Run(name, func(t *testing.T) {
						child := rig.Issue(t, nil, parent, "triage")
						apitest.RequireTaken(t, "the controller places the never-run child in backlog",
							patch.Write(t, rig, controller, child, "backlog", false), http.StatusOK)
						stored.RequireIssue(t, child, "backlog", parent)
						seq := apitest.IssueLastSeq(t, rig.Database, child)
						apitest.RequireTaken(t, "the "+stopper.name+" explicitly stops the backlogged child",
							patch.Write(t, rig, stopper.as, child, "backlog", false), http.StatusOK)
						stored.RequireIssue(t, child, "backlog", parent)
						var role string
						var statusChanged, marked bool
						if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(payload->>'status_role', ''),
							coalesce(payload->'changed' ? 'status', false), coalesce(payload->'status_rights' = 'true'::jsonb, false)
							from events where issue_key = $1 and seq > $2 and type = 'issue.updated' and payload->>'status' = 'backlog'
							order by seq desc limit 1`, child, seq).Scan(&role, &statusChanged, &marked); err != nil {
							t.Fatalf("read the committed repeat stop for %s: %v", child, err)
						}
						if role != stopper.name || statusChanged || !marked {
							t.Fatalf("repeat stop role = %q, status changed = %t, status rights = %t, want %q, false, true", role, statusChanged, marked, stopper.name)
						}

						keys := []string{child, parent}
						body := map[string]any{"status": "todo"}
						reason := stopper.name + " stopped"
						if move {
							sibling := rig.Issue(t, nil, parent, "in_progress")
							body["parent"] = sibling
							keys = append(keys, sibling)
							reason = "was stopped or paused"
						}
						before := childStatusSnapshotOf(t, rig, keys...)
						resume := architect.Send(t, http.MethodPatch, "/api/v2/issues/"+child, body)
						requireChildStatusRefusal(t, resume, "STATUS_WRITE_NOT_PERMITTED", reason)
						requireChildStatusUnchanged(t, rig, before, keys...)
						if !move {
							apitest.RequireTaken(t, "the "+stopper.name+" follows the refusal's remedy",
								patch.Write(t, rig, stopper.as, child, "todo", false), http.StatusOK)
							stored.RequireIssue(t, child, "todo", parent)
						}
					})
				}
			}
		})
	}
}

func TestManagingParentResumeRetriesCommitOneMove(t *testing.T) {
	t.Parallel()
	rig := testserver.ProvenSessionsRigOn(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	caller := testserver.NewBrokerCaller(t)
	token := apitest.LiveNamedToken(caller.Jkt)
	token.Session = apitest.ChildStatusArchitect
	rig.Broker.Says("r35-architect", token)
	for _, route := range []childStatusRoute{childStatusRoutes[0], childStatusRoutes[1], childStatusRoutes[4], childStatusRoutes[5]} {
		t.Run(route.name, func(t *testing.T) {
			child := rig.Issue(t, nil, parent, "in_progress")
			architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
			path := "/api/" + route.version + "/issues/" + child + route.suffix
			for _, status := range []string{"backlog", "todo"} {
				body := map[string]any{"status": status}
				var key string
				if route.marked {
					writeID := uuid.NewString()
					seq := apitest.IssueLastSeq(t, rig.Database, child)
					body["write_id"], body["expected_sequence"] = writeID, seq
					key = apitest.MarkedStatusWriteKey(writeID, seq, 0)
				}
				send := func() int {
					request := caller.Presenting(t, route.method, path, "r35-architect", body)
					if route.marked {
						request.Header.Set(contracts.IdempotencyKeyHeader, key)
					}
					return rig.Serve(request).Code
				}
				_ = send()
				(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, status, parent)
				committed := childStatusSnapshotOf(t, rig, child, parent)
				if got := send(); got != http.StatusOK {
					t.Fatalf("retry of %s after losing the reply returned %d, want 200", status, got)
				}
				requireChildStatusUnchanged(t, rig, committed, child, parent)
			}
			committed := childStatusSnapshotOf(t, rig, child, parent)
			apitest.RequireTaken(t, "an exact duplicate todo succeeds", childStatusRoutes[0].Write(t, rig, architect, child, "todo", false), http.StatusOK)
			requireChildStatusUnchanged(t, rig, committed, child, parent)
			var resumes int
			if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from events
				where issue_key = $1 and type = $2 and payload->>'child_key' = $3 and payload->>'to' = 'todo'`,
				parent, contracts.DispatchChildStatus, child).Scan(&resumes); err != nil || resumes != 1 {
				t.Fatalf("child %s has %d parent events moving to todo, want the one resume: %v", child, resumes, err)
			}
		})
	}
}
