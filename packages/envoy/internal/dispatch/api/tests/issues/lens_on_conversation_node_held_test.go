//go:build testhooks

package issues_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// TestNoLensIsInvokedOnARequirementOrACheckYet reads one store through two servers: one that
// invokes a lens on a requirement or a check of the conversation tree, as a test server may, and one
// of this release, which answers such an invocation as the release before does until every server of
// a rolling release reads whose issue such a lens stands under. The second answers a lens on a
// requirement, on a check and on the address of a requirement nobody holds as it answers a lens on a
// comment nobody holds, 404 NOT_FOUND with the same words but the address, and stores no lens. It
// still reads the lenses the first server invoked on the requirement and the check, with GET
// /api/v2/lenses and in the conversation read, and still writes a finding and a risk on the lens on
// the requirement. It still invokes a lens on each node a lens stood on before: the issue, its spec, a
// block, a requirement and a check of its documents, an ask, a comment, a message, a constraint, a
// recorded result, a lens, a finding and a risk.
func TestNoLensIsInvokedOnARequirementOrACheckYet(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRigOn(t, testserver.TestServerOptions{LensesOnConversationNodes: true})
	c := reasonedConversation(t, rig)
	ask := c.ask("Which region holds the store?", cvAt(1), "One", "Two")
	c.place(graphstore.KindAsk, ask.ID, graphstore.KindIssue, rig.Issue)
	comment := c.comment(cvPerson, "One region holds the store.", cvAt(2), "")
	constraint := c.constraint("RFC 3339", cvAt(3))
	requirement := c.node(cvNode{kind: graphstore.KindRequirement, parentKind: graphstore.KindComment, parentID: comment, at: cvAt(4), text: cvLensRequirement, rank: "a0"})
	check := c.node(cvNode{kind: graphstore.KindCheck, parentKind: graphstore.KindRequirement, parentID: requirement, at: cvAt(5), text: "Replay a write twice.", rank: "a0",
		serves: []string{requirement}})
	onRequirement, onCheck := "dispatch://requirement/"+requirement, "dispatch://check/"+check
	premortem := rig.Invoke(onRequirement, graphstore.LensKindPreMortem, "alice", nil)
	botec := rig.Invoke(onCheck, "botec", "alice", nil)
	posted := apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/messages", map[string]any{
		"body": "The region is settled.", "actor": apitest.SessionActor(),
	})
	if posted.Code != http.StatusCreated {
		t.Fatalf("post a message: status=%d body=%s", posted.Code, posted.Body.String())
	}
	message := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, posted)
	recorded := testserver.RecordResult(t, rig.Handler, rig.Issue, apitest.ResultBody(rig.Check, "pass", apitest.HeadCommit, nil))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	result := apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result

	held := rig
	held.Handler, _, _ = testserver.NewTestServer(t, testserver.TestServerOptions{Store: rig.Database})
	lenses := func() int64 {
		t.Helper()
		return apitest.CountRows(t, rig.Database, `select count(*) from graph_nodes where kind = $1`, graphstore.KindLens)
	}
	invoke := func(on string) *httptest.ResponseRecorder {
		t.Helper()
		return held.PostLens(map[string]any{"on": on, "kind": "botec", "findings": []string{"A replay doubles a write."}}, "alice")
	}
	nobodys := "dispatch://" + rig.Issue + "/comment/00000000-0000-4000-8000-000000000000"
	unheld := invoke(nobodys)
	apitest.RequireRefused(t, unheld, http.StatusNotFound, "NOT_FOUND", nobodys)
	want := strings.ReplaceAll(unheld.Body.String(), nobodys, "<on>")
	before := lenses()
	for name, on := range map[string]string{
		"a requirement":              onRequirement,
		"a check":                    onCheck,
		"a requirement nobody holds": "dispatch://requirement/00000000-0000-4000-8000-000000000000",
	} {
		response := invoke(on)
		t.Logf("the held server answers a lens on %s with %d %s", on, response.Code, strings.TrimSpace(response.Body.String()))
		apitest.RequireRefused(t, response, http.StatusNotFound, "NOT_FOUND", on)
		if got := strings.ReplaceAll(response.Body.String(), on, "<on>"); got != want {
			t.Errorf("a lens on %s is answered %s, want the answer of a comment nobody holds, %s", name, got, want)
		}
	}
	if after := lenses(); after != before {
		t.Errorf("the held invocations leave %d lenses, want %d", after, before)
	}

	for on, lens := range map[string]string{onRequirement: premortem.Address, onCheck: botec.Address} {
		if read := testserver.LensNamed(t, held.Lenses(on, "alice").Lenses, lens); read.On == nil || *read.On != on {
			t.Errorf("GET /api/v2/lenses?on=%s on the held server answers the lens %s standing on %v, want %s", on, lens, read.On, on)
		}
	}
	read := reasonedConversation(t, held).read("alice", "", false)
	for id, lens := range map[string]string{requirement: premortem.Address, check: botec.Address} {
		kind := graphstore.KindRequirement
		if id == check {
			kind = graphstore.KindCheck
		}
		if got := cvLensAddresses(cvNodeOf(t, read, kind, id).Lenses); !slices.Equal(got, []string{lens}) {
			t.Errorf("the held server's conversation read lists the lenses %v on the %s %s, want %v", got, kind, id, []string{lens})
		}
	}
	if found := held.Post(apitest.NodePath(premortem.Address, "findings"), map[string]any{"text": "A replay can double a write."}, "alice"); found.Code != http.StatusCreated {
		t.Errorf("a finding on the lens %s on the held server: status=%d body=%s, want 201", premortem.Address, found.Code, found.Body.String())
	}
	cvRisk(t, held, premortem.Address, "A replayed write doubles.", nil)

	lens := held.Invoke(rig.Spec, graphstore.LensKindPreMortem, "alice", map[string]any{"findings": []string{"A region can fail."}})
	risk := cvRisk(t, held, lens.Address, "The region fails.", nil)
	for name, on := range map[string]string{
		"the issue":                   "dispatch://" + rig.Issue,
		"the spec":                    rig.Spec,
		"a block of the spec":         rig.Paragraph,
		"a requirement of the spec":   rig.Requirement,
		"a check of the verification": rig.Check,
		"an ask":                      "dispatch://" + rig.Issue + "/ask/" + ask.ID,
		"a comment":                   "dispatch://" + rig.Issue + "/comment/" + comment,
		"a message":                   "dispatch://" + rig.Issue + "/message/" + message.ID,
		"a constraint":                "dispatch://constraint/" + constraint,
		"a recorded result":           refs.StoreRef(refs.ResultNodeKind, result.ID),
		"a lens":                      lens.Address,
		"a finding":                   lens.Findings[0].Address,
		"a risk":                      risk.Address,
	} {
		if response := held.PostLens(map[string]any{"on": on, "kind": "botec"}, "alice"); response.Code != http.StatusCreated {
			t.Errorf("a lens on %s (%s) on the held server: status=%d body=%s, want 201", name, on, response.Code, response.Body.String())
		}
	}
}
