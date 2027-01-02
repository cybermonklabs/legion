//go:build testhooks

package issues_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

const (
	cvReadingAsk      = "ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n"
	cvReadingWords    = "The agent reads the answer as **REST** for every service.\n\nA client that streams asks again."
	cvLensRequirement = "Every write is idempotent."
)

func reasonedConversation(t *testing.T, rig testserver.ReasoningRig) cvSeed {
	t.Helper()
	return cvSeed{t: t, handler: rig.Handler, database: rig.Database, project: "RSN", issue: rig.Issue}
}

func cvRisk(t *testing.T, rig testserver.ReasoningRig, lens, heading string, extra map[string]any) issues.RiskWrittenForTest {
	t.Helper()
	body := map[string]any{"lens": lens, "heading": heading, "early_warning": "Writes queue.", "prevention": "Build it concurrently."}
	for key, value := range extra {
		body[key] = value
	}
	response := rig.Post("/risks", body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("write the risk %q under %s: status=%d body=%s", heading, lens, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[issues.RiskWrittenForTest](t, response)
}

func cvNodeOf(t *testing.T, read displaymodel.IssueTreeRead, kind, id string) displaymodel.IssueTreeNode {
	t.Helper()
	for _, node := range read.Nodes {
		if node.Kind == kind && node.ID == id {
			return node
		}
	}
	t.Fatalf("the conversation read lists no %s %s: %s", kind, id, apitest.AsJSON(t, read))
	return displaymodel.IssueTreeNode{}
}

func cvLensAddresses(lenses []displaymodel.LensRead) []string {
	addresses := make([]string, len(lenses))
	for index, lens := range lenses {
		addresses[index] = lens.Address
	}
	return addresses
}

func TestALensStandsOnEachNodeTheConversationTreeDraws(t *testing.T) {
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
	gone := c.node(cvNode{kind: graphstore.KindRequirement, parentKind: graphstore.KindComment, parentID: comment, at: cvAt(6), text: "Writes are retried.", rank: "a1"})
	c.goneUnguarded(graphstore.KindRequirement, gone, cvAgentActor, cvAt(7))
	other := apitest.CreateSpecIssue(t, rig.Handler, "RSN", "Other words.\n")
	otherConversation := cvSeed{t: t, handler: rig.Handler, database: rig.Database, project: "RSN", issue: other.Key}
	otherComment := otherConversation.comment(cvPerson, "Another issue's remark.", cvAt(7), "")
	elsewhere := otherConversation.node(cvNode{kind: graphstore.KindRequirement, parentKind: graphstore.KindComment, parentID: otherComment, at: cvAt(8),
		text: "Another issue's requirement.", rank: "a0"})

	for _, row := range []struct{ name, kind, id, on string }{
		{"an ask", graphstore.KindAsk, ask.ID, "dispatch://" + rig.Issue + "/ask/" + ask.ID},
		{"a comment", graphstore.KindComment, comment, "dispatch://" + rig.Issue + "/comment/" + comment},
		{"a constraint", graphstore.KindConstraint, constraint, "dispatch://constraint/" + constraint},
		{"a requirement", graphstore.KindRequirement, requirement, "dispatch://requirement/" + requirement},
		{"a check", graphstore.KindCheck, check, "dispatch://check/" + check},
	} {
		t.Run(row.name, func(t *testing.T) {
			lens := rig.Invoke(row.on, "botec", "alice", nil)
			if lens.On != row.on {
				t.Errorf("the lens on %s answers it stands on %s", row.on, lens.On)
			}
			read := testserver.LensNamed(t, rig.Lenses(row.on, "alice").Lenses, lens.Address)
			if read.On == nil || *read.On != row.on {
				t.Errorf("GET /api/v2/lenses?on=%s answers the lens standing on %v, want %s", row.on, read.On, row.on)
			}
			itself := rig.Lenses(lens.Address, "alice")
			if itself.Lens == nil || itself.Lens.On == nil || *itself.Lens.On != row.on {
				t.Errorf("the read of the lens %s by its own address answers %v, want it standing on %s", lens.Address, itself.Lens, row.on)
			}
			node := cvNodeOf(t, c.read("alice", "", false), row.kind, row.id)
			if got := cvLensAddresses(node.Lenses); !slices.Equal(got, []string{lens.Address}) {
				t.Errorf("the conversation read lists the lenses %v on %s, want %v", got, row.on, []string{lens.Address})
			}
		})
	}

	for _, row := range []struct{ name, on string }{
		{"the web's form of an ask", "dispatch://ask/" + ask.ID},
		{"the web's form of a comment", "dispatch://comment/" + comment},
		{"a requirement of another issue", "dispatch://requirement/" + elsewhere},
		{"a requirement nobody holds", "dispatch://requirement/00000000-0000-4000-8000-000000000000"},
	} {
		t.Run("refused: "+row.name, func(t *testing.T) {
			apitest.RequireRefused(t, rig.PostLens(map[string]any{"on": row.on, "kind": "botec"}, "alice"), http.StatusNotFound, "NOT_FOUND", row.on)
		})
	}
	t.Run("refused: a gone requirement", func(t *testing.T) {
		on := "dispatch://requirement/" + gone
		apitest.RequireRefused(t, rig.PostLens(map[string]any{"on": on, "kind": "botec"}, "alice"), http.StatusConflict, "NODE_GONE", on)
	})

	t.Run("the parts of a lens on a requirement", func(t *testing.T) {
		on := "dispatch://requirement/" + requirement
		premortem := rig.Invoke(on, graphstore.LensKindPreMortem, "alice", map[string]any{"findings": []string{"A replay can double a write."}})
		risk := cvRisk(t, rig, premortem.Address, "A replayed write doubles.", map[string]any{"prevented_by": rig.Check})
		onLens := rig.Invoke(premortem.Address, "inversion", "alice", nil)
		onRisk := rig.Invoke(risk.Address, "botec", "alice", nil)
		onFinding := rig.Invoke(premortem.Findings[0].Address, "conway", "alice", nil)
		for _, lens := range []issues.LensInvokedForTest{onLens, onRisk, onFinding} {
			itself := rig.Lenses(lens.Address, "alice")
			if itself.Lens == nil || itself.Lens.On == nil || *itself.Lens.On != lens.On {
				t.Errorf("the lens %s reads as standing on %v, want %s", lens.Address, itself.Lens, lens.On)
			}
		}
	})
}

func TestTheConversationReadCarriesTheLensesOnEachNodeInInvocationOrder(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRigOn(t, testserver.TestServerOptions{LensesOnConversationNodes: true})
	c := reasonedConversation(t, rig)
	source := c.comment(cvPerson, "One region holds the store.", cvAt(1), "")
	requirement := c.node(cvNode{kind: graphstore.KindRequirement, parentKind: graphstore.KindComment, parentID: source, at: cvAt(2), text: cvLensRequirement, rank: "a0"})
	on := "dispatch://requirement/" + requirement

	tradeOff := rig.Invoke(on, "trade-off", "alice", map[string]any{
		"verdict": "Keep **one** region.", "findings": []string{"A second region *doubles* the cost.", "Failover takes minutes."},
	})
	premortem := rig.Invoke(on, graphstore.LensKindPreMortem, "alice", map[string]any{"verdict": "The *migration* is the risk."})
	risk := cvRisk(t, rig, premortem.Address, "The **migration** locks the table.", map[string]any{"prevented_by": rig.Check})
	onLens := rig.Invoke(tradeOff.Address, "inversion", "alice", map[string]any{"verdict": "Invert the cost."})
	onFinding := rig.Invoke(tradeOff.Findings[0].Address, "botec", "alice", nil)
	onRisk := rig.Invoke(risk.Address, "conway", "alice", nil)
	private := rig.Invoke(on, "second-order", "alice", map[string]any{"visibility": graphstore.VisibilityAuthor})
	taken := rig.Invoke(on, "botec", "alice", nil)
	if response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, apitest.StatePath(rig.Issue, taken.Address, "state"),
		map[string]any{"state": graphstore.StateGone}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("take the lens %s gone: status=%d body=%s", taken.Address, response.Code, response.Body.String())
	}
	onIssue := rig.Invoke("dispatch://"+rig.Issue, "trade-off", "alice", map[string]any{"verdict": "The issue is worth it.", "findings": []string{"It ships a read."}})

	read := c.read("bob", "", true)
	node := cvNodeOf(t, read, graphstore.KindRequirement, requirement)
	want := []string{tradeOff.Address, premortem.Address, onLens.Address, onFinding.Address, onRisk.Address}
	if got := cvLensAddresses(node.Lenses); !slices.Equal(got, want) {
		t.Fatalf("bob reads the lenses %v on the requirement, want in invocation order %v, without alice's own lens %s or the gone lens %s",
			got, want, private.Address, taken.Address)
	}
	lenses := node.Lenses
	if lenses[0].On == nil || *lenses[0].On != on || lenses[0].Kind == nil || lenses[0].Kind.ID != tradeOff.Kind || lenses[0].Verdict == nil ||
		*lenses[0].Verdict != "Keep **one** region." || len(lenses[0].VerdictTree) == 0 {
		t.Errorf("the trade-off reads %s, want it on %s with its kind, its verdict and the verdict's tree", apitest.AsJSON(t, lenses[0]), on)
	}
	if findings := lenses[0].Findings; len(findings) != 2 || findings[0].Text != "A second region *doubles* the cost." ||
		findings[1].Text != "Failover takes minutes." || len(findings[0].TextTree) == 0 {
		t.Errorf("the trade-off's findings read %s, want both in rank order with their trees", apitest.AsJSON(t, findings))
	}
	if risks := lenses[1].Risks; len(risks) != 1 || risks[0].Address != risk.Address || risks[0].Heading != "The **migration** locks the table." ||
		risks[0].EarlyWarning != "Writes queue." || risks[0].Prevention != "Build it concurrently." || len(risks[0].HeadingTree) == 0 ||
		!slices.Equal(risks[0].PreventedBy, []string{rig.Check}) {
		t.Errorf("the pre-mortem's risks read %s, want the risk with its heading, early warning, prevention, trees and prevented_by %s",
			apitest.AsJSON(t, risks), rig.Check)
	}
	for index, stands := range map[int]string{2: tradeOff.Address, 3: tradeOff.Findings[0].Address, 4: risk.Address} {
		if lenses[index].On == nil || *lenses[index].On != stands {
			t.Errorf("the lens %s reads as standing on %v, want %s", lenses[index].Address, lenses[index].On, stands)
		}
	}
	if got := cvLensAddresses(read.Lenses); !slices.Equal(got, []string{onIssue.Address}) {
		t.Errorf("the read lists the lenses %v on the issue, want %v", got, []string{onIssue.Address})
	} else if read.Lenses[0].On == nil || *read.Lenses[0].On != "dispatch://"+rig.Issue || len(read.Lenses[0].Findings) != 1 {
		t.Errorf("the lens on the issue reads %s, want it on dispatch://%s with its finding", apitest.AsJSON(t, read.Lenses[0]), rig.Issue)
	}

	alices := cvNodeOf(t, c.read("alice", "", false), graphstore.KindRequirement, requirement)
	if got := cvLensAddresses(alices.Lenses); !slices.Contains(got, private.Address) || slices.Contains(got, taken.Address) {
		t.Errorf("alice reads the lenses %v on the requirement, want her own lens %s and not the gone %s", got, private.Address, taken.Address)
	}
	plain := c.request("", asReader("bob", false))
	if strings.Contains(plain.Body.String(), "_tree") {
		t.Errorf("the read without Dispatch-Trees: 1 carries a tree: %s", plain.Body.String())
	}
}

func TestAnAnsweredAskInTheConversationCarriesItsReadings(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRigOn(t, testserver.TestServerOptions{Settle: time.Hour})
	documents := rig.Deps.Docs.(*docs.Service)
	c := reasonedConversation(t, rig)
	apitest.UploadAs(t, rig.Handler, rig.Issue, "asks.md", ":::"+cvReadingAsk+":::\n", "alice")
	apitest.SettleIssue(t, documents, rig.Issue)
	answered := apitest.BlockAskID(t, rig.Handler, rig.Issue, "a1")
	apitest.AnswerDecisionBlock(t, rig.Handler, answered, "bob", []string{"REST"}, "REST, until a client streams.", nil)
	apitest.AgentUploadAs(t, rig.Handler, rig.Issue, "asks.md", "::::"+cvReadingAsk+"\n:::reading{#g3}\n"+cvReadingWords+"\n:::\n::::\n", nil)
	apitest.SettleIssue(t, documents, rig.Issue)
	c.place(graphstore.KindAsk, answered, graphstore.KindIssue, rig.Issue)

	node := cvNodeOf(t, c.read("alice", "", true), graphstore.KindAsk, answered)
	if node.Answer == nil {
		t.Fatalf("the ask %s reads with no answer: %s", answered, apitest.AsJSON(t, node))
	}
	if len(node.Readings) != 1 {
		t.Fatalf("the answered ask carries the readings %s, want its one reading", apitest.AsJSON(t, node.Readings))
	}
	reading := node.Readings[0]
	if !strings.HasSuffix(reading.Address, "g3") || reading.Text != cvReadingWords || len(reading.TextTree) == 0 ||
		reading.Author == nil || reading.Author.Kind != graphstore.KindSession || reading.CreatedAt.IsZero() || reading.State == "" {
		t.Errorf("the reading reads %s, want its address, its own words %q with their tree, the agent as its author, when it was made and its state",
			apitest.AsJSON(t, reading), cvReadingWords)
	}
	var tree struct {
		Content []struct {
			Type    string `json:"type"`
			Content []struct {
				Marks []struct {
					Type string `json:"type"`
				} `json:"marks"`
			} `json:"content"`
		} `json:"content"`
	}
	if err := json.Unmarshal(reading.TextTree, &tree); err != nil {
		t.Fatalf("decode the reading's tree %s: %v", reading.TextTree, err)
	}
	strong := false
	for _, block := range tree.Content {
		for _, inline := range block.Content {
			for _, mark := range inline.Marks {
				strong = strong || mark.Type == "strong"
			}
		}
	}
	if len(tree.Content) != 2 || tree.Content[0].Type != "paragraph" || tree.Content[1].Type != "paragraph" || !strong ||
		strings.Contains(string(reading.TextTree), ":::") {
		t.Errorf("the reading's tree is %s, want two paragraphs with REST strong and no fence", reading.TextTree)
	}
	plain := cvNodeOf(t, c.read("alice", "", false), graphstore.KindAsk, answered)
	if len(plain.Readings) != 1 || plain.Readings[0].Text != cvReadingWords || plain.Readings[0].TextTree != nil {
		t.Errorf("without Dispatch-Trees the readings read %s, want the reading's own words %q and no tree", apitest.AsJSON(t, plain.Readings), cvReadingWords)
	}
}

func TestAConversationWithNoLensAndNoReadingCarriesNeitherMember(t *testing.T) {
	t.Parallel()
	c := newCVSeed(t, "CVNONE", "A quiet conversation")
	ask := c.ask("Which day ships?", cvAt(1), "Friday", "Monday")
	apitest.AnswerPartAsk(t, c.handler, ask, "alice", []string{"Friday"}, "Friday it is.")
	source := c.comment(cvPerson, "Friday suits.", cvAt(2), "")
	c.node(cvNode{kind: graphstore.KindRequirement, parentKind: graphstore.KindComment, parentID: source, at: cvAt(3), text: "It ships on Friday.", rank: "a0"})
	for _, trees := range []bool{false, true} {
		response := c.request("", asReader("alice", trees))
		if response.Code != http.StatusOK {
			t.Fatalf("read the conversation: status=%d body=%s", response.Code, response.Body.String())
		}
		for _, member := range []string{`"lenses"`, `"readings"`} {
			if strings.Contains(response.Body.String(), member) {
				t.Errorf("the read (trees %t) carries %s with no lens and no reading: %s", trees, member, response.Body.String())
			}
		}
	}
}
