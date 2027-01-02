//go:build testhooks

package issues_test

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const heldSpec = "# The held text\n\nIt is long to read.\n"

type heldPreparation struct {
	docs.API
	prepared        func(markdown string)
	reached, resume chan struct{}
}

func (held heldPreparation) SeedText(ctx context.Context, artifactID, markdown string, actor model.Actor) (docs.Stored, error) {
	held.prepared(markdown)
	return held.API.SeedText(ctx, artifactID, markdown, actor)
}

func (held heldPreparation) PrepareSeed(ctx context.Context, markdown string) (docs.PreparedSeed, error) {
	held.prepared(markdown)
	prepared, err := held.API.PrepareSeed(ctx, markdown)
	if markdown == heldSpec {
		held.reached <- struct{}{}
		<-held.resume
	}
	return prepared, err
}

func holdPreparation(t *testing.T, deps *core.Deps, prepared func(markdown string)) (reached <-chan struct{}, resume func()) {
	t.Helper()
	held := heldPreparation{API: deps.Docs, prepared: prepared, reached: make(chan struct{}, 1), resume: make(chan struct{})}
	deps.Docs = held
	resume = sync.OnceFunc(func() { close(held.resume) })
	t.Cleanup(resume)
	return held.reached, resume
}

func TestANewIssueWaitsForNoOtherNewIssuesText(t *testing.T) {
	t.Parallel()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.CreateTestProject(t, handler, "TEAM")
	parent := apitest.CreatedIssue(t, "create the parent", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "TEAM", "title": "The parent"}, "alice"))
	const quickSpec = "A short text.\n"
	preparations := make(chan string, 8)
	reached, resume := holdPreparation(t, api.ServerDepsForTest(served), func(markdown string) { preparations <- markdown })
	create := func(title, spec string) <-chan *httptest.ResponseRecorder {
		return apitest.ServeRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "TEAM", "title": title, "spec": spec, "parent": parent.Key, "force": true,
		}, "alice")
	}

	slow := create("The issue with a long text", heldSpec)
	testwait.Receive(t, "the first create to work on its text", reached)
	quick := apitest.CreatedIssue(t, "create an issue while the first create works on its text", apitest.AwaitResponse(t, create("The other issue", quickSpec)))
	resume()
	held := apitest.CreatedIssue(t, "the create that worked on its text", apitest.AwaitResponse(t, slow))
	if quick.Number != parent.Number+1 || held.Number != quick.Number+1 {
		t.Errorf("the issues under %s are %s and then %s, want the two numbers after it in the order that they were stored", parent.Key, quick.Key, held.Key)
	}
	if quick.Rank >= held.Rank {
		t.Errorf("%s has rank %q and %s, stored after it, rank %q, want it at the end of the board", quick.Key, quick.Rank, held.Key, held.Rank)
	}
	close(preparations)
	prepared := map[string]int{}
	for markdown := range preparations {
		prepared[markdown]++
	}
	if want := map[string]int{heldSpec: 1, quickSpec: 1}; !maps.Equal(prepared, want) {
		t.Errorf("the creates prepared their texts %v times, want each once: %v", prepared, want)
	}
}

func TestACreateRefusesItsTextWhileAnotherWriteHoldsItsProject(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "TEAM")
	holder := beginFeed(t, database)
	if err := store.LockOwner(t.Context(), holder, store.ProjectOwner("TEAM")); err != nil {
		t.Fatal(err)
	}
	for _, refused := range []struct{ name, spec, code, says string }{
		{"a question that holds code", ":::ask{#a1}\nWhich one?\n\n```\ncode\n```\n:::\n", apicode.InvalidAskBlock.V1Name(), "code"},
		{"a block of no declared type", ":::nosuch{#n1}\nA text.\n:::\n", apicode.InvalidMarkdown.V1Name(), "nosuch"},
		{"a check by CI with a surface", ":::check{#c1 ci_check=\"build\" surface=\"cli\" run=\"go test ./...\"}\nThe server builds.\n:::\n", apicode.InvalidCICheck.V1Name(), "c1"},
	} {
		t.Run(refused.name, func(t *testing.T) {
			answer := apitest.AwaitResponse(t, apitest.ServeRequest(t, handler, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": "TEAM", "title": "An issue with " + refused.name, "spec": refused.spec}, "alice"))
			apitest.RequireRefused(t, answer, http.StatusBadRequest, refused.code, refused.says)
		})
	}
}

func TestACreateOfAP0IssueReadsTheProjectsControllerAgainAfterItsText(t *testing.T) {
	t.Parallel()
	for _, create := range []struct {
		name  string
		under bool
	}{{"a priority of its own", false}, {"the priority of its parent", true}} {
		t.Run(create.name, func(t *testing.T) {
			t.Parallel()
			const project, controller = apitest.BrokerTestProject, "controller"
			rig := testserver.NewControllerAPIRig(t, testserver.TestServerOptions{})
			rig.SaySession(controller, project, apitest.BrokerTestSession)
			apitest.RequireTaken(t, "publish the controller", rig.Publish(t, project, new(apitest.BrokerTestSession), 1), http.StatusOK)
			fields := map[string]any{"spec": heldSpec, "priority": 0}
			if create.under {
				fields = map[string]any{"spec": heldSpec, "parent": rig.Issue(t, project, "The parent", map[string]any{"priority": 0}).Key}
			}
			before := apitest.CountRows(t, rig.Database, `select count(*) from issues`)
			reached, resume := holdPreparation(t, api.ServerDepsForTest(rig.Served), func(string) {})

			request := rig.Caller.Presenting(t, http.MethodPost, "/api/v2/issues", controller, apitest.ControllerIssueBody(project, "A P0 issue", fields))
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- rig.Serve(request) }()
			testwait.Receive(t, "the create to work on its text", reached)
			apitest.RequireTaken(t, "clear the controller", rig.AsPerson(t, http.MethodPut, apitest.ControllerAPIPath(project), map[string]any{"session": nil}), http.StatusOK)
			resume()
			apitest.RequireP0Refusal(t, apitest.AwaitResponse(t, answered))
			if after := apitest.CountRows(t, rig.Database, `select count(*) from issues`); after != before {
				t.Errorf("the refused create left %d issues, want %d", after, before)
			}
		})
	}
}

func TestACreateUnderAP0IssueReadsTheProjectsProvenSessionsAgainAfterItsText(t *testing.T) {
	t.Parallel()
	const project, architect = apitest.BrokerTestProject, "the-architect"
	rig := testserver.NewControllerAPIRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, project, "The parent", map[string]any{"priority": 0}).Key
	apitest.RequireTaken(t, "publish the architect", rig.Send(t, "daemon-"+project, http.MethodPut, "/api/v2/issues/"+parent+"/role-holder-set",
		map[string]any{"holders": []map[string]any{{"role": "architect", "session": architect}}}), http.StatusOK)
	create := func(title, spec string) <-chan *httptest.ResponseRecorder {
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answered <- apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": project, "title": title, "spec": spec, "parent": parent, "force": true,
				"actor": map[string]any{"kind": "session", "id": architect},
			})
		}()
		return answered
	}
	reached, resume := holdPreparation(t, api.ServerDepsForTest(rig.Served), func(string) {})
	apitest.CreatedIssue(t, "create a child as the architect, on a claim", apitest.AwaitResponse(t, create("The first child", "A short text.\n")))

	held := create("The second child", heldSpec)
	testwait.Receive(t, "the create to work on its text", reached)
	apitest.RequireTaken(t, "turn proven sessions on", rig.AsPerson(t, http.MethodPatch, "/api/v2/projects/"+project, map[string]any{"proven_sessions": true}), http.StatusOK)
	resume()
	apitest.RequireP0Refusal(t, apitest.AwaitResponse(t, held))
	if children := apitest.CountRows(t, rig.Database, `select count(*) from issues where parent_key = $1`, parent); children != 1 {
		t.Errorf("%s has %d children after the refused create, want 1", parent, children)
	}
}

func TestEachTypedBlockOfANewSpecIsIndexedWhenItsIssueIsStored(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateTestProject(t, handler, "TEAM")
	const requirement = "dispatch://TEAM-1/spec#b-r1"
	issue := apitest.CreatedIssue(t, "create an issue with a typed spec", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "TEAM", "title": "A typed spec",
		"spec": ":::requirement{#r1}\nEvery read answers.\n:::\n\n" +
			apitest.CheckServing("c1", requirement) + "\n" + apitest.PlanTaskServing("t1", requirement) + "\n" +
			":::decision{#d1 uncertainty=\"low\"}\nUse Postgres.\n:::\n\n" +
			":::ask{#a1}\nWho owns it?\n:::\n",
	}, "alice"))
	for block, kind := range map[string]string{"r1": "requirement", "c1": "check", "t1": "plan_task", "d1": "decision", "a1": "ask"} {
		var indexed string
		if err := database.Pool.QueryRow(t.Context(), `
			select b.type from document_blocks b join graph_nodes n on n.kind = 'block' and n.id = b.node_id
			where b.artifact_id = $1::text::uuid and b.block_id = $2 and n.state <> $3
		`, issue.PrimaryArtifactID, block, graphstore.StateGone).Scan(&indexed); err != nil || indexed != kind {
			t.Errorf("the index of the new spec holds the block %s as %q (%v), want a live %s", block, indexed, err, kind)
		}
	}
	for _, serving := range []string{"c1", "t1"} {
		if ties := apitest.CountRows(t, database, `select count(*) from block_refs where artifact_id = $1::text::uuid and block_id = $2 and kind = $3 and to_id = $4`,
			issue.PrimaryArtifactID, serving, graphstore.TupleServes, issue.Key+"/spec#r1"); ties != 1 {
			t.Errorf("the index of the new spec holds %d ties of %s to the requirement, want 1", ties, serving)
		}
	}
	apitest.RequireIndexedAt(t, database, issue.PrimaryArtifactID, 1)
}
