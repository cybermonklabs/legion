//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// R16 and v-work-disposition: the owner cancels a running implementation
// before its worker reports. Dispatch verifies the archival tag, then records
// it on the original slot only when it names the repository of the attempt's
// confirmed launch. The original slot, attempt and launch keep their identity,
// and a replay of the same cancellation changes nothing.
func TestRunningTaskCancellationRetainsVerifiedArchiveBeforeReport(t *testing.T) {
	t.Parallel()
	const otherRepo = "acme/other"
	for _, tc := range []struct {
		name, repo, refusal string
		placementOnly       bool
		unrelatedTask       bool
		wrongTag            bool
		withoutArchive      bool
	}{
		{name: "verified", repo: apitest.DispositionRepo},
		{name: "no-archive-submitted", repo: apitest.DispositionRepo, withoutArchive: true},
		{name: "wrong-repository", repo: otherRepo, refusal: "does not match the confirmed launch repository"},
		{name: "no-worker-bound", repo: apitest.DispositionRepo, placementOnly: true, refusal: "has no confirmed producing launch"},
		{name: "unrelated-task", repo: apitest.DispositionRepo, unrelatedTask: true, refusal: "does not name a task this plan removes"},
		{name: "wrong-tag", repo: apitest.DispositionRepo, wrongTag: true, refusal: "does not reach task"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), otherRepo)
			const gate = ":::plan_task{#gate}\nReview the remaining work.\n:::\n"
			const mayCancel = ":::plan_task{#obsolete}\nOriginal implementation.\n:::\n\n" + gate
			document := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", mayCancel, gate)
			plan := "/plans/" + uuid.NewString()
			kept := map[string]any{"id": "gate", "role": "reviewer"}
			original := map[string]any{"id": "obsolete", "role": "implementer", "merges": false}
			apitest.WantStatus(t, "select the plan with the original task", rig.Call(t, http.MethodPut, plan, rig.Daemon, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": document, "version": 1, "tasks": []map[string]any{original, kept},
			}), http.StatusOK)
			read := func() workflowstore.TaskWorkflow {
				t.Helper()
				return apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read the workflow",
					rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
			}
			task := apitest.TaskSlotIn(t, read(), "obsolete")
			team := uuid.NewString()
			attempt := testserver.TakeDispositionTask(t, rig, task, team)
			launch := report.Binding{TeamRun: team, BindingID: uuid.NewString(),
				Repository: apitest.DispositionRepo, Revision: apitest.TaskWorkflowHead, ReadinessRevision: rig.LaunchRevision(t, attempt)}
			if !tc.placementOnly {
				launch.Session = rig.Worker(t, "session-running-implementation-before-report").Token
			}
			apitest.WantStatus(t, "confirm placement for the original attempt", rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.Daemon, launch), http.StatusOK)
			before := read()
			active := apitest.TaskAttemptIn(t, before, attempt)
			if l := active.LatestLaunch(); !active.Current || active.Report != nil || l == nil || l.Session != launch.Session ||
				l.Placement == nil || l.Placement.Repository != apitest.DispositionRepo || l.Placement.Revision != apitest.TaskWorkflowHead {
				t.Fatalf("test needs the original unreported launch in %s: %+v", apitest.DispositionRepo, active)
			}
			const tag = "legion-cancelled/17a0e8ee92d9485b8a47abe19f441c21/" + apitest.LifecycleNextHead
			tip := apitest.LifecycleNextHead
			var comparisons atomic.Int32
			if tc.wrongTag {
				tip = apitest.TaskWorkflowHead
				rig.Github.Answer(http.MethodGet, "/repos/"+tc.repo+"/compare/"+apitest.LifecycleNextHead+"..."+tip, func(w http.ResponseWriter, _ *http.Request) {
					comparisons.Add(1)
					fmt.Fprintf(w, `{"merge_base_commit":{"sha":%q}}`, apitest.TaskWorkflowHead)
				})
			}
			reads := serveTaskArchiveTag(t, rig, tc.repo, tag, tip)
			archive := workflowstore.TaskArchive{Task: task.Key, Repository: tc.repo, Tag: tag, Commit: apitest.LifecycleNextHead}
			if tc.unrelatedTask {
				archive.Task = apitest.TaskSlotIn(t, before, "gate").Key
			}
			const reason = "Stop the obsolete implementation without losing its pushed changes."
			input := map[string]any{
				"source": "owner", "generation": 1, "artifact_id": document, "version": 2,
				"tasks":         []map[string]any{kept},
				"cancellations": []map[string]string{{"task": "obsolete", "reason": reason}},
			}
			var wantArchive *workflowstore.TaskArchive
			if !tc.withoutArchive {
				input["archives"] = []workflowstore.TaskArchive{archive}
				wantArchive = &archive
			}
			answer := rig.Call(t, http.MethodPut, plan, rig.Daemon, input)
			if (reads.Load() > 0) != !tc.withoutArchive {
				t.Fatalf("Dispatch made %d remote tag reads, archive submitted: %t", reads.Load(), !tc.withoutArchive)
			}
			if tc.wrongTag && comparisons.Load() == 0 {
				t.Fatal("Dispatch did not compare the retained revision with the remote tag")
			}
			after := read()
			if tc.refusal != "" {
				apitest.WantStatus(t, "refuse the submitted archive", answer, http.StatusBadRequest)
				if code, text := testserver.RefusalOf(t, answer); code != apicode.PlanInput.Name() || !strings.Contains(text, tc.refusal) {
					t.Fatalf("archive refusal = %s %q, want PlanInput with %q", code, text, tc.refusal)
				}
				selected, err := workflowstore.NewestPlan(t.Context(), rig.Database.Pool, rig.Issue.Key)
				if err != nil || selected == nil || selected.Document == nil || selected.Document.Version != 1 || !reflect.DeepEqual(before, after) {
					t.Fatalf("refusal changed the selected plan or workflow: selected=%+v, err=%v", selected, err)
				}
				return
			}
			first := apitest.WantStatus(t, "cancel the original task", answer, http.StatusOK).Body.String()
			selected := apitest.DecodeBody[model.PlanRecord](t, answer)
			if selected.Version == nil || *selected.Version != 2 || len(selected.Tasks) != 1 || selected.Tasks[0].ID != "gate" {
				t.Fatalf("selected plan = %+v, want version 2 with only the gate", selected)
			}
			tagReads := reads.Load()
			for _, label := range []string{"cancel the original task", "replay the same cancellation"} {
				if label != "cancel the original task" {
					again := apitest.WantStatus(t, label, rig.Call(t, http.MethodPut, plan, rig.Daemon, input), http.StatusOK).Body.String()
					if again != first || reads.Load() != tagReads {
						t.Fatalf("%s answered %s after %d more tag reads, want the original answer %s and no read",
							label, again, reads.Load()-tagReads, first)
					}
					after = read()
				}
				cancelled := apitest.TaskSlotIn(t, after, "obsolete")
				if !cancelled.Cancelled || cancelled.Key != task.Key || cancelled.Attempt != attempt || cancelled.CancelReason == nil || *cancelled.CancelReason != reason {
					t.Fatalf("%s: cancelled task lost its original identity or reason: %+v", label, cancelled)
				}
				if !reflect.DeepEqual(cancelled.Archive, wantArchive) {
					t.Fatalf("%s: cancelled running task recorded archive %+v, want %+v", label, cancelled.Archive, wantArchive)
				}
				var stored *workflowstore.TaskArchive
				var storedAttempt string
				var storedCancelled bool
				if err := rig.Database.Pool.QueryRow(t.Context(), `
					select archive, coalesce(attempt::text, ''), cancelled from workflow_task_slots
					where issue_key = $1 and task_key = $2`, rig.Issue.Key, task.Key).Scan(&stored, &storedAttempt, &storedCancelled); err != nil ||
					!reflect.DeepEqual(stored, wantArchive) || storedAttempt != attempt || !storedCancelled {
					t.Fatalf("%s: slot row of %s holds archive %+v, attempt %q, cancelled %t; want %+v, %q, true (%v)",
						label, task.Key, stored, storedAttempt, storedCancelled, wantArchive, attempt, err)
				}
				a := apitest.TaskAttemptIn(t, after, attempt)
				if a.Current || a.Report != nil || a.PassStands || a.Delivered || len(after.Attempts) != len(before.Attempts) {
					t.Fatalf("%s: cancellation replaced the original attempt or created result evidence: %+v", label, a)
				}
				l := a.LatestLaunch()
				if len(a.Launches) != 1 || l == nil || l.Number != 1 || l.Session != launch.Session || l.Placement == nil ||
					l.Placement.Repository != apitest.DispositionRepo || l.Placement.Revision != apitest.TaskWorkflowHead ||
					wantArchive != nil && !strings.EqualFold(wantArchive.Repository, l.Placement.Repository) {
					t.Fatalf("%s: the archived launch lost its identity: %+v, archive %+v", label, a.Launches, wantArchive)
				}
			}
		})
	}
}

func serveTaskArchiveTag(t *testing.T, rig testserver.TaskWorkflowRig, repository, tag, tip string) *atomic.Int32 {
	t.Helper()
	const credential = "example-task-archive-tag-fixture"
	rig.Github.Answer(http.MethodGet, "/repos/"+repository+"/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-tour","permissions":{"contents":"read"}}`)
	})
	rig.Github.Answer(http.MethodGet, "/repos/"+repository, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"id":170,"full_name":%q}`, repository)
	})
	rig.Github.Answer(http.MethodPost, "/app/installations/77/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":%q,"expires_at":%q,"permissions":{"contents":"read"},"repository_selection":"selected","repositories":[{"id":170,"full_name":%q}]}`,
			credential, time.Now().Add(time.Hour).Format(time.RFC3339), repository)
	})
	reads := new(atomic.Int32)
	rig.Github.Answer(http.MethodGet, "/repos/"+repository+"/git/ref/tags/"+tag, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+credential {
			t.Error("the archive read did not use the repository installation token")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		reads.Add(1)
		fmt.Fprintf(w, `{"ref":%q,"object":{"type":"commit","sha":%q}}`, "refs/tags/"+tag, tip)
	})
	return reads
}

// TestAPlanWhoseArchiveReadOutlastsItsCredentialWritesNothing holds the remote tag answer after
// the request body has arrived. Removing the credential check before the write transaction permits
// the revoked daemon to cancel the task and replace the selected plan.
func TestAPlanWhoseArchiveReadOutlastsItsCredentialWritesNothing(t *testing.T) {
	t.Parallel()
	for _, revoked := range []bool{false, true} {
		t.Run(fmt.Sprintf("revoked=%t", revoked), func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			const keptText = ":::plan_task{#gate}\nReview the work.\n:::\n"
			document := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md",
				":::plan_task{#obsolete}\nBuild the work.\n:::\n\n"+keptText, keptText)
			path := "/plans/" + uuid.NewString()
			kept := map[string]any{"id": "gate", "role": "reviewer"}
			apitest.WantStatus(t, "select the original plan", rig.Call(t, http.MethodPut, path, rig.Daemon, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": document, "version": 1,
				"tasks": []map[string]any{{"id": "obsolete", "role": "implementer", "merges": false}, kept},
			}), http.StatusOK)
			read := func() workflowstore.TaskWorkflow {
				return apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read the workflow",
					rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
			}
			task := apitest.TaskSlotIn(t, read(), "obsolete")
			team := uuid.NewString()
			attempt := testserver.TakeDispositionTask(t, rig, task, team)
			apitest.WantStatus(t, "confirm the running task", rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.Daemon, report.Binding{
				TeamRun: team, BindingID: uuid.NewString(), Repository: apitest.DispositionRepo, Revision: apitest.TaskWorkflowHead,
				ReadinessRevision: rig.LaunchRevision(t, attempt), Session: rig.Worker(t, "session-archive-wait").Token,
			}), http.StatusOK)
			before := read()
			const tag = "retained/task-work"
			serveTaskArchiveTag(t, rig, apitest.DispositionRepo, tag, apitest.LifecycleNextHead)
			asked, release := testserver.HoldPlanGitHubRead(t, rig, "/repos/"+apitest.DispositionRepo+"/git/ref/tags/"+tag)
			response := planWriteAfterGitHubWait(t, rig, path, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": document, "version": 2, "tasks": []map[string]any{kept},
				"cancellations": []map[string]string{{"task": "obsolete", "reason": "Retain the pushed work."}},
				"archives":      []workflowstore.TaskArchive{{Task: task.Key, Repository: apitest.DispositionRepo, Tag: tag, Commit: apitest.LifecycleNextHead}},
			}, "archive", asked, release, revoked)
			selected, err := workflowstore.NewestPlan(t.Context(), rig.Database.Pool, rig.Issue.Key)
			if err != nil || selected == nil || selected.Document == nil {
				t.Fatalf("read the selected plan: %+v, %v", selected, err)
			}
			if revoked {
				apitest.WantStatus(t, "refuse the revoked credential", response, http.StatusUnauthorized)
				if code, _ := testserver.RefusalOf(t, response); code != apicode.BrokerTokenNotActive.Name() {
					t.Errorf("the archive wait's refusal is %s, want BROKER_TOKEN_NOT_ACTIVE", code)
				}
				if after := read(); selected.Document.Version != 1 || !reflect.DeepEqual(before, after) {
					t.Errorf("the refused archive write changed the plan or workflow: version=%d, before=%+v, after=%+v", selected.Document.Version, before, after)
				}
			} else {
				apitest.WantStatus(t, "accept the live credential after the same wait", response, http.StatusOK)
				if selected.Document.Version != 2 || !apitest.TaskSlotIn(t, read(), "obsolete").Cancelled {
					t.Error("the live credential did not replace the plan and cancel the original task")
				}
			}
		})
	}
}

// TestAPlanWhosePullReadOutlastsItsCredentialWritesNothing names no archive and holds the
// pull-request read after body admission. An archive-only recheck still lets this revoked write
// replace the selected plan and bind the pull request.
func TestAPlanWhosePullReadOutlastsItsCredentialWritesNothing(t *testing.T) {
	t.Parallel()
	for _, revoked := range []bool{false, true} {
		t.Run(fmt.Sprintf("revoked=%t", revoked), func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			const repo = "acme/widgets"
			rig.ServeRepositoryRead(repo)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
			document := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md",
				":::plan_task{#check}\nReview the work.\n:::\n",
				":::plan_task{#check}\nReview the original pull request.\n:::\n")
			path := "/plans/" + uuid.NewString()
			apitest.WantStatus(t, "select the plan before its pull is bound", rig.Call(t, http.MethodPut, path, rig.Daemon, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": document, "version": 1,
				"tasks": []map[string]any{{"id": "check", "role": "reviewer"}},
			}), http.StatusOK)
			read := func() workflowstore.TaskWorkflow {
				return apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read the workflow",
					rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
			}
			before := read()
			testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
			asked, release := testserver.HoldPlanGitHubRead(t, rig, "/repos/"+repo+"/pulls/73")
			response := planWriteAfterGitHubWait(t, rig, path, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": document, "version": 2,
				"tasks": []map[string]any{{"id": "check", "role": "reviewer", "repository": repo, "pull_request": 73}},
			}, "pull request without archives", asked, release, revoked)
			selected, err := workflowstore.NewestPlan(t.Context(), rig.Database.Pool, rig.Issue.Key)
			if err != nil || selected == nil || selected.Document == nil {
				t.Fatalf("read the selected plan: %+v, %v", selected, err)
			}
			if revoked {
				apitest.WantStatus(t, "refuse the revoked credential", response, http.StatusUnauthorized)
				if code, _ := testserver.RefusalOf(t, response); code != apicode.BrokerTokenNotActive.Name() {
					t.Errorf("the pull wait's refusal is %s, want BROKER_TOKEN_NOT_ACTIVE", code)
				}
				if after := read(); selected.Document.Version != 1 || !reflect.DeepEqual(before, after) {
					t.Errorf("the refused pull write changed the plan or workflow: version=%d, before=%+v, after=%+v", selected.Document.Version, before, after)
				}
			} else {
				apitest.WantStatus(t, "accept the live credential after the same wait", response, http.StatusOK)
				if selected.Document.Version != 2 || len(selected.Tasks) != 1 || selected.Tasks[0].PullRequest != 73 {
					t.Fatalf("the live credential did not select version 2 with its pull request: %+v", selected)
				}
				pulls := testserver.ReadOriginalPullWorkflow(t, rig).PullRequests
				if len(pulls) != 1 || pulls[0].Repository != repo || pulls[0].Number != 73 {
					t.Errorf("the live credential did not bind the pull request: %+v", pulls)
				}
			}
		})
	}
}

func planWriteAfterGitHubWait(t *testing.T, rig testserver.TaskWorkflowRig, path string, input map[string]any, wait string, asked <-chan struct{}, release func(), revoked bool) *httptest.ResponseRecorder {
	t.Helper()
	fake := clocktest.New(time.Now())
	var checking atomic.Bool
	var timed atomic.Pointer[core.AuthTimeForTest]
	api.ServerDepsForTest(rig.Served).BrokerTokens = apitest.StubBrokerTokens(t, rig.BrokerTokens, func(options *ciphertoken.Options) {
		options.Now = fake.Now
		options.HTTP = &http.Client{Transport: apitest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if checking.Load() {
				current := timed.Load()
				core.AuthTimeMuForTest(current).Lock()
				open, observed := core.AuthTimeOpenForTest(current), core.AuthTimeObservedForTest(current)
				core.AuthTimeMuForTest(current).Unlock()
				if open == 0 || observed {
					t.Errorf("the %s wait's late credential check has %d open spans and observed=%t on the original auth timer", wait, open, observed)
				}
				testwait.Span(t, apitest.AccessHeld, apitest.WhyAccessIsHeld)
			}
			return http.DefaultTransport.RoundTrip(r)
		})}
	})(rig.Database)
	registry := metrics.New()
	(*api.ServerAuthSecondsForTest(rig.Served)) = api.RegisterAuthSecondsForTest(registry)
	handler := api.ServerTimeAuthForTest(rig.Served, func(w http.ResponseWriter, r *http.Request) {
		timed.Store(core.AuthTimeOfForTest(r.Context()))
		rig.Handler.ServeHTTP(w, r)
	})
	answered := apitest.StartResultRequest(handler, rig.RequestFor(t, http.MethodPut, path, rig.Daemon, input))
	testwait.Receive(t, "the remote "+wait+" read after the body ended", asked)
	current := timed.Load()
	core.AuthTimeMuForTest(current).Lock()
	spent, open, observed := core.AuthTimeSpentForTest(current), core.AuthTimeOpenForTest(current), core.AuthTimeObservedForTest(current)
	core.AuthTimeMuForTest(current).Unlock()
	if open != 0 || observed {
		t.Errorf("the held %s read has %d open auth spans and observed=%t, want an idle, unobserved request timer", wait, open, observed)
	}
	if revoked {
		rig.BrokerTokens.Says(rig.Daemon.Token, ciphertoken.Introspection{Active: false})
	}
	fake.Advance(apitest.RevokedWithin)
	testwait.Span(t, access.DefaultCredentialCheckForTest+time.Millisecond, "the server's credential resolution must be older than one second")
	checking.Store(true)
	released := time.Now()
	release()
	response := testwait.Receive(t, "the plan write after the "+wait+" read", answered)
	took := time.Since(released)
	checking.Store(false)
	testserver.RequireAuthMoved(t, "the plan write", nil, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthBrokerTokenForTest: 1})
	if observed := testserver.AuthSum(t, registry, core.AuthBrokerTokenForTest) - spent.Seconds(); observed < apitest.AccessHeld.Seconds() || observed > took.Seconds() {
		t.Errorf("the plan write added %.3f s of auth time after the %s read began, want the %s second broker answer in it and none of the held GitHub wait; the response took %s after release",
			observed, wait, apitest.AccessHeld, took)
	}
	return response
}
