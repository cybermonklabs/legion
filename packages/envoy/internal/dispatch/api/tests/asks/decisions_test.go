//go:build testhooks

package asks_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/decisionread"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func holdIt(body string) string {
	return ":::callout{#hold-it kind=\"note\" title=\"\"}\n" + body + "\n:::"
}

const footnotedDecision = ":::decision{#d-table}\nWe chose the table[^1] over the file[^zz].\n:::\n\n# Notes\n\n[^1]: The table is the simplest storage.\n"

func decisionEntryTree(t *testing.T, handler http.Handler, key, blockID string) (json.RawMessage, string) {
	t.Helper()
	view := testserver.ReadIssueDecisions(t, handler, key)
	for index, entry := range view.Entries {
		if entry.Document != nil && entry.Document.BlockID == blockID {
			return apitest.TreeAt(t, handler, "/api/v1/issues/"+key+"/decisions", fmt.Sprintf("entries.%d.text_tree", index)), entry.Text
		}
	}
	t.Fatalf("the Decisions read holds no entry of the block %q: %#v", blockID, view.Entries)
	return nil, ""
}

func TestTheDecisionsReadCarriesTheFootnoteReferencesTheDocumentHolds(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", footnotedDecision)
	tree, text := decisionEntryTree(t, handler, issue.Key, "d-table")
	if !strings.Contains(text, "[^1]") || strings.Contains(text, "]:") {
		t.Fatalf("the decision's text %q, want its call of the note and no footnote definition", text)
	}
	apitest.RequireFootnotedTree(t, "the decision's text_tree", tree,
		&apitest.FootnotedReference{Label: "1", Follows: "We chose the table"},
		"We chose the table", " over the file[^zz].")
}

const changeAnchorQuote = "We chose the table  over the file."

type decisionCardNode struct {
	Type    string             `json:"type"`
	Text    *string            `json:"text"`
	Content []decisionCardNode `json:"content"`
}

func decisionCardWords(node decisionCardNode) string {
	var words strings.Builder
	apart := false
	var read func(current decisionCardNode)
	read = func(current decisionCardNode) {
		if current.Text != nil {
			if apart && words.Len() > 0 {
				words.WriteByte(' ')
			}
			words.WriteString(*current.Text)
			apart = false
			return
		}
		apart = true
		for _, child := range current.Content {
			read(child)
		}
		apart = true
	}
	read(node)
	return words.String()
}

func decisionCardQuote(t *testing.T, tree json.RawMessage) string {
	t.Helper()
	var reading decisionCardNode
	if err := json.Unmarshal(tree, &reading); err != nil {
		t.Fatalf("decode the decision's text_tree %s: %v", tree, err)
	}
	for _, block := range reading.Content {
		if block.Type != "heading" {
			reading.Content = []decisionCardNode{block}
			return decisionCardWords(reading)
		}
	}
	t.Fatalf("the decision's text_tree holds no block, so the card quotes none:\n\t%s", tree)
	return ""
}

func TestAChangeQuotingADecisionThatCallsADefinedNoteAnchorsToIt(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	const paragraph = "We chose the table[^1] over the file."
	issue := apitest.CreateSpecIssue(t, handler, "CORE",
		":::decision{#d-table}\n"+paragraph+"\n:::\n\n# Notes\n\n[^1]: The table is the simplest storage.\n")
	tree, _ := decisionEntryTree(t, handler, issue.Key, "d-table")
	if got := decisionCardQuote(t, tree); got != changeAnchorQuote {
		t.Fatalf("the card quotes the decision's first block as %q, want %q:\n\t%s", got, changeAnchorQuote, tree)
	}
	ids := testserver.BlockIDsByText(t, handler, issue.PrimaryArtifactID)
	block, held := ids[paragraph]
	if !held {
		t.Fatalf("the spec holds no block %q; its blocks are %v", paragraph, ids)
	}
	anchor := map[string]string{"artifact": issue.PrimaryArtifactID, "quote": changeAnchorQuote}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"anchor": anchor,
		"body":   "Measure the file first.",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("the Change anchored to %q: status=%d body=%s", anchor["quote"], created.Code, created.Body.String())
	}
	if got := apitest.DecodeBody[apitest.AnchoredRecord](t, created).Anchor.BlockID; got != block {
		t.Fatalf("the Change's anchor block_id = %q, want the decision's paragraph, %q", got, block)
	}
}

func keepBlock(t *testing.T, handler http.Handler, artifactID, blockID, sum string) model.DecisionKeep {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+artifactID+"/blocks/"+blockID+"/keep",
		map[string]any{"text_sha256": sum}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("keep %s: status=%d body=%s", blockID, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[model.DecisionKeep](t, response)
}

const oldMembersSpec = ":::requirement{#r1}\nThe service answers over one transport.\n:::\n\n" +
	":::ask{#a1 urgency=\"med\" multiple=\"false\" shaped=\"dispatch://CORE-1/spec#b-r1\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n\n" +
	":::ask{#a2 urgency=\"low\" multiple=\"false\"}\nWhich region first?\n\n- East: Near the team\n- West: Near the users\n:::\n"

// If this test fails because it is brittle, delete it.
func TestTheOldDecisionsMembersAnswerFromTheStore(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", oldMembersSpec)
	if issue.Key != "CORE-1" {
		t.Fatalf("the seeded issue is %s, want CORE-1, which the answered ask's shaped link names", issue.Key)
	}
	spec := apitest.ReadDecisionDocument(t, database, issue.Key, "spec")
	apitest.SettleIssue(t, documents, issue.Key)
	answered, open := apitest.BlockAskID(t, handler, issue.Key, "a1"), apitest.BlockAskID(t, handler, issue.Key, "a2")
	apitest.AnswerDecisionBlock(t, handler, answered, "bob", []string{"REST"}, "REST, plain HTTP.", nil)
	testserver.AgentEdit(t, handler, spec.Id, apitest.LatestVersion(t, database, spec.Id).Number+1, map[string]string{
		"op": "insert", "after": "end",
		"markdown": ":::decision{#d1 shaped=\"dispatch://CORE-1/spec#b-r1\"}\nWe ship one region first.\n:::\n",
	})

	byRef := func(view issues.IssueDecisionsForTest) map[string]displaymodel.Decision {
		decisions := make(map[string]displaymodel.Decision, len(view.Decisions))
		for _, decision := range view.Decisions {
			decisions[decision.Ref] = decision
		}
		return decisions
	}
	agentRef, personRef := "dispatch://CORE-1/spec#b-d1", "dispatch://CORE-1/ask/"+answered
	requireOld := func(when string, view issues.IssueDecisionsForTest) {
		t.Helper()
		decisions := byRef(view)
		agent, person := decisions[agentRef], decisions[personRef]
		if len(view.Decisions) != 2 || agent.Kind != "agent" || person.Kind != "person" {
			t.Fatalf("%s the old decisions member = %s, want the decision %s (agent) and the answered ask %s (person) and nothing else",
				when, apitest.AsJSON(t, view.Decisions), agentRef, personRef)
		}
		if _, listed := decisions["dispatch://CORE-1/ask/"+open]; listed {
			t.Fatalf("%s the old decisions member lists the open ask %s", when, open)
		}
		for _, decision := range []displaymodel.Decision{agent, person} {
			if len(decision.Links) != 1 || decision.Links[0].To.ID != spec.Address("r1") {
				t.Errorf("%s %s answers the links %s, want one, to %s, from its shaped tuple",
					when, decision.Ref, apitest.AsJSON(t, decision.Links), spec.Address("r1"))
			}
		}
		if !agent.WaitingReview || person.WaitingReview || agent.TextSHA256 != decisionread.TextSum(agent.Text) {
			t.Errorf("%s the decision waits %t and the answered ask %t, want true and false, and the decision's sum is its words'",
				when, agent.WaitingReview, person.WaitingReview)
		}
		for _, entry := range view.Entries {
			if entry.Node.Kind == graphstore.KindAsk && entry.Node.ID == open {
				return
			}
		}
		t.Errorf("%s the entries hold no open ask %s: the old member leaves out what entries keep", when, open)
	}

	view := testserver.ReadIssueDecisions(t, handler, issue.Key)
	requireOld("with no decisions document", view)
	if view.Document != nil {
		t.Fatalf("the old document member = %q with no decisions document, want null", *view.Document)
	}
	apitest.RequireDisplayTree(t, handler, "/api/v1/issues/"+issue.Key+"/decisions", "decisions.0.text", "decisions.0.text_tree")

	standing := apitest.SeedDecisionsDocument(t, database, documents, issue.Key,
		"# Decisions\n\n## Transport\n\nHTTP it is.\n\n## Regions\n\nOne region first. This shapes dispatch://CORE-1/spec#b-r1.\n")
	if _, err := database.Pool.Exec(ctx, `update artifacts set role = null where id = $1`, standing); err != nil {
		t.Fatalf("clear the stored role: %v", err)
	}
	view = testserver.ReadIssueDecisions(t, handler, issue.Key)
	requireOld("while a decisions document stands", view)
	if want := "dispatch://CORE-1/artifact/decisions-md"; view.Document == nil || *view.Document != want {
		t.Fatalf("the old document member = %v while the decisions document stands, want %s", view.Document, want)
	}
	if named := apitest.ReadIssueRoleDocuments(t, handler, issue.Key); named.DecisionsArtifactID != standing {
		t.Fatalf("the issue read names decisions_artifact_id %q while the roleless decisions document stands, want %s, found by its slug",
			named.DecisionsArtifactID, standing)
	}

	apitest.RetireTestDocument(t, database, standing)
	view = testserver.ReadIssueDecisions(t, handler, issue.Key)
	requireOld("once the decisions document is retired", view)
	if view.Document != nil {
		t.Fatalf("the old document member = %q once the decisions document is retired, want null", *view.Document)
	}
	if named := apitest.ReadIssueRoleDocuments(t, handler, issue.Key); named.DecisionsArtifactID != "" {
		t.Fatalf("the issue read names decisions_artifact_id %q once the decisions document is retired, want \"\"", named.DecisionsArtifactID)
	}
}

func TestTheOldDecisionsMemberAnswersAPersonsUnkeptDecisionAsAPersons(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", ":::decision{#p1}\nAlice's spec decides.\n:::\n")
	apitest.AgentUploadAs(t, handler, issue.Key, "agent.md", ":::decision{#a1}\nThe agent decides.\n:::\n", nil)
	spec := apitest.ReadDecisionDocument(t, database, issue.Key, "spec")
	requireDecidedBy(t, database, "the person's decision", spec.Address("p1"), "alice")
	read := func() (map[string]displaymodel.Decision, map[string]issues.DecisionEntryForTest) {
		t.Helper()
		view := testserver.ReadIssueDecisions(t, handler, issue.Key)
		decisions := make(map[string]displaymodel.Decision, len(view.Decisions))
		for _, decision := range view.Decisions {
			decisions[decision.BlockID] = decision
		}
		entries := make(map[string]issues.DecisionEntryForTest, len(view.Entries))
		for _, entry := range view.Entries {
			entries[entry.Node.ID] = entry
		}
		return decisions, entries
	}

	decisions, entries := read()
	person, agent := decisions["p1"], decisions["a1"]
	if len(decisions) != 2 || person.Kind != "person" || person.WaitingReview || person.Kept != nil ||
		agent.Kind != "agent" || !agent.WaitingReview || agent.Kept != nil {
		t.Fatalf("the old decisions member = %s, want alice's p1 of kind person waiting for nobody and the agent's a1 of kind agent waiting for review, neither kept",
			apitest.AsJSON(t, decisions))
	}
	if entry, found := entries[spec.Address("p1")]; !found || entry.Kind != "agent" || entry.DecidedBy == nil || entry.DecidedBy.Kind != graphstore.KindPerson {
		t.Errorf("the entry of p1 reads %s (found %t), want kind agent, the node's shape, decided by a person", apitest.AsJSON(t, entry), found)
	}

	keepBlock(t, handler, spec.Id, "p1", person.TextSHA256)
	decisions, _ = read()
	if kept := decisions["p1"]; kept.Kind != "agent" || kept.Kept == nil || kept.Kept.KeptBy != "alice" || kept.WaitingReview {
		t.Errorf("after alice's Keep the old decisions member answers p1 as %s, want kind agent with alice's Keep, waiting for nobody", apitest.AsJSON(t, kept))
	}
}

func TestBothOldMembersNameTheOldestOfAnIssuesTwoDecisionsDocuments(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
	const older, younger = "ffffffff-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002"
	if _, err := database.Pool.Exec(ctx, `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, role, created_by, created_at)
		select v.id::uuid, i.key, i.project_key, v.slug, v.name, 'doc', false, v.role,
		       '{"kind":"session","id":"`+apitest.DecidingSession+`"}', v.at
		from issues i, (values ($2, 'decided-md', 'decided.md', 'decisions', now() - interval '1 hour'),
		                       ($3, 'decisions-md', 'decisions.md', null, now())) v (id, slug, name, role, at)
		where i.key = $1
	`, issue.Key, older, younger); err != nil {
		t.Fatalf("store the issue's two decisions documents: %v", err)
	}
	if named := apitest.ReadIssueRoleDocuments(t, handler, issue.Key); named.DecisionsArtifactID != older {
		t.Fatalf("the issue read names decisions_artifact_id %q, want %s, the older of its two decisions documents", named.DecisionsArtifactID, older)
	}
	if view := testserver.ReadIssueDecisions(t, handler, issue.Key); view.Document == nil || !strings.HasSuffix(*view.Document, "/artifact/decided-md") {
		t.Fatalf("the Decisions read's document = %v, want the address of decided-md, the document decisions_artifact_id names", view.Document)
	}
}

func TestAHeadingOfAStandingDecisionsDocumentIsKeptUntilItIsRetired(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
	decisions := apitest.SeedDecisionsDocument(t, database, deps.Docs.(*docs.Service), issue.Key,
		"# Decisions\n\n## Transport\n\nHTTP it is.\n\n## Replaced\n\n### Files\n\nReplaced by HTTP.\n")
	blocks := testserver.BlockIDsByText(t, handler, decisions)
	transport, files, paragraph := blocks["## Transport"], blocks["### Files"], blocks["HTTP it is."]
	if transport == "" || files == "" || paragraph == "" {
		t.Fatalf("the decisions document's blocks = %v, want the two headings and the paragraph", blocks)
	}
	keepPath := func(block string) string { return "/api/v1/artifacts/" + decisions + "/blocks/" + block + "/keep" }
	keeps := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(ctx, `select count(*) from decision_keeps where artifact_id = $1`, decisions).Scan(&count); err != nil {
			t.Fatalf("count the Keeps: %v", err)
		}
		return count
	}
	sum := decisionread.TextSum("## Transport\n\nHTTP it is.")

	changed := apitest.DispatchRequest(t, handler, http.MethodPost, keepPath(transport), map[string]any{"text_sha256": decisionread.TextSum("## Transport\n\nHTTP/2 it is.")}, "alice")
	if changed.Code != http.StatusConflict || apitest.DecodeBody[core.ErrorBodyForTest](t, changed).Code != "DECISION_CHANGED" || keeps() != 0 {
		t.Fatalf("a Keep of words the section does not hold: status=%d body=%s, %d Keeps; want 409 DECISION_CHANGED and none written",
			changed.Code, changed.Body.String(), keeps())
	}
	keep := keepBlock(t, handler, decisions, transport, sum)
	var keptSum string
	if err := database.Pool.QueryRow(ctx, `select text_sha256 from decision_keeps where artifact_id = $1 and block_id = $2`,
		decisions, transport).Scan(&keptSum); err != nil {
		t.Fatalf("read the Keep's row: %v", err)
	}
	if keep.BlockID != transport || keptSum != sum || keep.KeptBy != "alice" || keeps() != 1 {
		t.Fatalf("the Keep of the heading = %#v with the row's sum %q, %d Keeps; want %s kept by alice at %s, one decision_keeps row",
			keep, keptSum, keeps(), transport, sum)
	}
	var payload string
	var whole bool
	if err := database.Pool.QueryRow(ctx, `
		select payload::text, payload = jsonb_build_object('artifact_id', $2::text, 'block_id', $3::text, 'changed_version', $4::int)
		from events where issue_key = $1 and type = 'decision.kept'
	`, issue.Key, decisions, transport, keep.ChangedVersion).Scan(&payload, &whole); err != nil || !whole {
		t.Fatalf("the Keep of the heading recorded the decision.kept %s (%v), want %s of %s at the version %d alone",
			payload, err, transport, decisions, keep.ChangedVersion)
	}
	for _, refusal := range []struct{ what, block string }{
		{"a heading under `## Replaced`", files},
		{"a block that opens no section", paragraph},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, keepPath(refusal.block), map[string]any{"text_sha256": sum}, "alice")
		if response.Code != http.StatusNotFound || apitest.DecodeBody[core.ErrorBodyForTest](t, response).Code != "TARGET_NOT_FOUND" {
			t.Fatalf("a Keep on %s: status=%d body=%s, want 404 TARGET_NOT_FOUND", refusal.what, response.Code, response.Body.String())
		}
	}
	bearer := apitest.SessionRequest(t, handler, http.MethodPost, keepPath(transport), map[string]any{"text_sha256": sum, "actor": apitest.SessionActor()})
	if bearer.Code != http.StatusForbidden || apitest.DecodeBody[core.ErrorBodyForTest](t, bearer).Code != apicode.OAuthScopeRequired.V1Name() {
		t.Fatalf("a bearer's Keep: status=%d body=%s, want 403 %s", bearer.Code, bearer.Body.String(), apicode.OAuthScopeRequired.V1Name())
	}

	apitest.RetireTestDocument(t, database, decisions)
	retired := apitest.DispatchRequest(t, handler, http.MethodPost, keepPath(transport), map[string]any{"text_sha256": sum}, "alice")
	if retired.Code != http.StatusNotFound || apitest.DecodeBody[core.ErrorBodyForTest](t, retired).Code != "TARGET_NOT_FOUND" {
		t.Fatalf("a Keep on a heading of the retired document: status=%d body=%s, want 404 TARGET_NOT_FOUND",
			retired.Code, retired.Body.String())
	}
}

func TestDocumentReadRecordsEachPersonsLastReadVersion(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", apitest.ShipIt("Ship it.")+"\n\n"+holdIt("Hold it.")+"\n")
	path := "/api/v1/me/documents/" + issue.PrimaryArtifactID + "/read"

	first := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if first.Code != http.StatusOK {
		t.Fatalf("read the read mark: status=%d body=%s", first.Code, first.Body.String())
	}
	if read := apitest.DecodeBody[model.DocumentRead](t, first); read.Version != nil || read.ReadAt != nil {
		t.Fatalf("before any read the mark = %#v, want a null version", read)
	}

	stored := apitest.DispatchRequest(t, handler, http.MethodPut, path, map[string]any{"version": 1}, "alice")
	if stored.Code != http.StatusOK {
		t.Fatalf("record the read mark: status=%d body=%s", stored.Code, stored.Body.String())
	}
	if read := apitest.DecodeBody[model.DocumentRead](t, stored); read.Version == nil || *read.Version != 1 {
		t.Fatalf("the recorded mark = %#v, want version 1", read)
	}
	again := apitest.DecodeBody[model.DocumentRead](t, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"))
	if again.Version == nil || *again.Version != 1 || again.ReadAt == nil {
		t.Fatalf("the stored mark = %#v, want version 1 with its time", again)
	}
	if bob := apitest.DecodeBody[model.DocumentRead](t, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "bob")); bob.Version != nil {
		t.Fatalf("another person's mark = %#v, want null: the mark is one person's", bob)
	}

	for _, probe := range []struct {
		method string
		body   any
	}{
		{http.MethodGet, nil},
		{http.MethodPut, map[string]any{"version": 2, "actor": apitest.SessionActor()}},
	} {
		response := apitest.SessionRequest(t, handler, probe.method, path, probe.body)
		if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), apicode.OAuthScopeRequired.V1Name()) {
			t.Fatalf("a bearer's %s: status=%d body=%s, want 403 %s", probe.method, response.Code, response.Body.String(), apicode.OAuthScopeRequired.V1Name())
		}
	}
}

const firstIndexingSpec = ":::requirement{#r1}\nOne.\n:::\n\n:::requirement{#r2}\nTwo.\n:::\n\n" +
	":::decision{#d1 shaped=\"dispatch://CORE-1/spec#b-r1 dispatch://CORE-1/spec#b-r2\"}\nOne transport for both.\n:::\n\n" +
	":::decision{#d2 shaped=\"dispatch://CORE-1/spec#b-r2\"}\nThe second ships first.\n:::\n"

func TestAFirstIndexingMarksNothingOutOfDate(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "A first indexing", "actor": apitest.SessionActor(), "spec": firstIndexingSpec,
	})
	apitest.RequireAgentWrite(t, "the agent's issue", created, http.StatusCreated)
	issue := apitest.DecodeBody[model.Issue](t, created)
	if issue.Key != "CORE-1" {
		t.Fatalf("the seeded issue is %s, want CORE-1, which the decisions' shaped links name", issue.Key)
	}
	spec := apitest.ReadDecisionDocument(t, database, issue.Key, "spec")
	ties := map[string][]string{
		"d1": {spec.Address("r1"), spec.Address("r2")},
		"d2": {spec.Address("r2")},
	}
	judge := func(when string) {
		t.Helper()
		entries := testserver.ReadEntries(t, handler, issue.Key)
		for _, block := range []string{"d1", "d2"} {
			entry := testserver.RequireEntry(t, entries, "the decision "+block, refs.BlockNodeKind+":"+spec.Address(block))
			if targets := testserver.ShapedTargets(entry); !slices.Equal(targets, ties[block]) {
				t.Fatalf("%s the decision %s answers the links %v, want %v", when, block, targets, ties[block])
			}
			for _, link := range entry.Shaped {
				if link.TextChangedAt == nil || link.ChangedSinceTie || link.Stale {
					t.Errorf("%s the link %s of %s reads %s, want its requirement's change recorded, changed_since_tie false and stale false",
						when, link.To.ID, block, apitest.AsJSON(t, link))
				}
			}
		}
	}

	apitest.RequireIndexedAt(t, database, spec.Id, 1)
	judge("at the first version,")
	testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "insert", "after": "end", "markdown": "A paragraph no decision shapes."}})

	for _, statement := range []string{
		`delete from block_refs where artifact_id = $1`,
		`delete from document_blocks where artifact_id = $1`,
		`delete from document_block_texts where artifact_id = $1`,
		`delete from document_indexed_versions where artifact_id = $1`,
		`update document_block_versions set version = null where artifact_id = $1`,
	} {
		if _, err := database.Pool.Exec(ctx, statement, spec.Id); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if _, err := deps.Docs.(*docs.Service).ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil); err != nil {
		t.Fatalf("reconcile the block index: %v", err)
	}
	apitest.RequireIndexedAt(t, database, spec.Id, 2)
	judge("after the backfill,")
}

func TestIssueDecisionsListTheSpecsOpenQuestions(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: 20 * time.Millisecond})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", ":::ask{#decide_first}\nWhich store?\n:::\n\nA paragraph.\n")
	view, _ := waitForOpenQuestions(t, handler, issue.Key, 1)
	if view.Document != nil || len(view.Decisions) != 0 {
		t.Fatalf("an issue with no decisions document and no decision = %#v, want a null document and no decisions", view)
	}

	testserver.EditSpec(t, handler, issue.Key, []map[string]any{
		{"op": "insert", "after": "end", "markdown": ":::ask{#decide_second}\nWhich name?\n:::"},
	})
	_, questions := waitForOpenQuestions(t, handler, issue.Key, 2)
	if fmt.Sprint(questions) != "[Which store? Which name?]" {
		t.Fatalf("open_questions = %v, want the spec's two asks oldest first", questions)
	}
	apitest.RequireDisplayTree(t, handler, "/api/v2/issues/"+issue.Key+"/decisions?include=open_questions",
		"open_questions.0.question", "open_questions.0.question_tree")

	if tag, err := database.Pool.Exec(context.Background(), `update asks set block_id = 'decide_gone' where issue_key = $1 and block_id = 'decide_second'`, issue.Key); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("point the second ask's row at a block the spec does not hold: %v", err)
	}
	if _, questions := waitForOpenQuestions(t, handler, issue.Key, 1); fmt.Sprint(questions) != "[Which store?]" {
		t.Fatalf("open_questions = %v once the second ask's block is none the spec holds, want the first ask alone", questions)
	}
}

func TestAnAskWhoseNodeHoldsAValueThatDoesNotParseIsLeftOutOfTheDecisionsRead(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: 20 * time.Millisecond})
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE",
		":::ask{#fine}\nWhich store?\n:::\n\n:::ask{#late}\nWhich name?\n:::\n\n:::ask{#listed}\nWhich port?\n:::\n")
	waitForOpenQuestions(t, handler, issue.Key, 3)
	fine, late, listed := apitest.BlockAskID(t, handler, issue.Key, "fine"), apitest.BlockAskID(t, handler, issue.Key, "late"), apitest.BlockAskID(t, handler, issue.Key, "listed")
	for ask, written := range map[string][2]string{
		late:   {graphstore.TupleAnsweredAt, "next Tuesday"},
		listed: {graphstore.TupleSelected, "Yes, No"},
	} {
		if _, err := database.Pool.Exec(ctx, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ($1, $2, $3, $4, $5, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, true)
		`, graphstore.KindAsk, ask, written[0], graphstore.KindValue, written[1]); err != nil {
			t.Fatalf("state %s %q on the node of ask %s: %v", written[0], written[1], ask, err)
		}
	}

	view := testserver.ReadIssueDecisions(t, handler, issue.Key)
	if len(view.OpenQuestions) != 1 || view.OpenQuestions[0].ID != fine {
		ids := []string{}
		for _, question := range view.OpenQuestions {
			ids = append(ids, question.ID)
		}
		t.Errorf("open_questions = %v, want the one ask whose node parses, %s", ids, fine)
	}
	entries := testserver.EntriesByNode(view.Entries)
	if _, held := entries[graphstore.KindAsk+":"+fine]; !held {
		t.Errorf("the entries hold no entry for the ask %s whose node parses: %s", fine, apitest.AsJSON(t, view.Entries))
	}
	for _, dropped := range []string{late, listed} {
		if _, held := entries[graphstore.KindAsk+":"+dropped]; held {
			t.Errorf("the entries hold an entry for the ask %s, whose node holds a value that does not parse", dropped)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestASpecAskWhoseRowDoesNotDecodeIsLeftOutOfTheOpenQuestions(t *testing.T) {
	t.Parallel()
	logs, logger := apitest.ServerLog()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: 20 * time.Millisecond, Logger: logger})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	noAuthor, authorless := issueOfThreeQuestions(t, handler, "CORE")
	facts.SetAuthor(t, database.Pool, "ask", authorless[1], `"mallory"`)
	apitest.CreateReferenceAPIProject(t, handler, "TIME")
	noTime, timeless := issueOfThreeQuestions(t, handler, "TIME")
	damageQuestion(t, database.Pool, unreadableAnswerTime, timeless[1])

	for _, read := range []struct {
		name, target, issue string
		asked               []string
		logged, stored      string
	}{
		{"author on v1", "/api/v1/issues/" + noAuthor + "/decisions", noAuthor, authorless, "value=author", "mallory"},
		{"author on v2", "/api/v2/issues/" + noAuthor + "/decisions?include=open_questions", noAuthor, authorless, "value=author", "mallory"},
		{"answer time on v1", "/api/v1/issues/" + noTime + "/decisions", noTime, timeless, `value="node's answer"`, "next Tuesday"},
		{"answer time on v2", "/api/v2/issues/" + noTime + "/decisions?include=open_questions", noTime, timeless, `value="node's answer"`, "next Tuesday"},
	} {
		t.Run(read.name, func(t *testing.T) {
			before := len(logs.String())
			shown := readShownQuestions(t, handler, read.target).OpenQuestions
			if got, want := idsOfQuestions(shown), []string{read.asked[0], read.asked[2]}; !slices.Equal(got, want) {
				t.Errorf("open_questions = %v, want the two asks that decode, oldest first, %v", got, want)
			}
			requireOneWarningOfAsk(t, logs.String()[before:], read.asked[1], read.issue, "is left out of the issue's open questions", read.logged, read.stored)
		})
	}
}

func TestASpecAskWhoseRewordingDoesNotDecodeStaysInTheOpenQuestionsWithoutIt(t *testing.T) {
	t.Parallel()
	logs, logger := apitest.ServerLog()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: 20 * time.Millisecond, Logger: logger})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue, asked := issueOfThreeQuestions(t, handler, "CORE")
	damageQuestion(t, database.Pool, unreadableRewording, asked[1])

	before := len(logs.String())
	shown := readShownQuestions(t, handler, "/api/v2/issues/"+issue+"/decisions?include=open_questions").OpenQuestions
	if got := idsOfQuestions(shown); !slices.Equal(got, asked) {
		t.Fatalf("open_questions = %v, want the three asks, oldest first, %v", got, asked)
	}
	if shown[1].Rewrite != nil {
		t.Errorf("the ask whose rewording does not decode shows the rewrite %s, want none", shown[1].Rewrite)
	}
	requireOneWarningOfAsk(t, logs.String()[before:], asked[1], issue, "is shown without a stored value", "value=rewording", "misworded")
}

func TestAnOpenAskStaysInTheListWithoutAStoredValueThatDoesNotDecode(t *testing.T) {
	t.Parallel()
	logs, logger := apitest.ServerLog()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: 20 * time.Millisecond, Logger: logger})
	for _, damage := range []struct {
		name, project, logged, stored, statement string
	}{
		{"author", "AUTHOR", "value=author", "mallory", ""},
		{"anchor", "ANCHOR", "value=anchor", "misplaced", unreadableAnchor},
		{"answer time", "ANSWER", `value="node's answer"`, "next Tuesday", unreadableAnswerTime},
		{"rewording", "REWORD", "value=rewording", "misworded", unreadableRewording},
	} {
		t.Run(damage.name, func(t *testing.T) {
			apitest.CreateReferenceAPIProject(t, handler, damage.project)
			issue, asked := issueOfThreeQuestions(t, handler, damage.project)
			if damage.statement == "" {
				facts.SetAuthor(t, database.Pool, "ask", asked[1], `"mallory"`)
			} else {
				damageQuestion(t, database.Pool, damage.statement, asked[1])
			}
			if old := idsOfQuestions(readShownQuestions(t, handler, "/api/v1/asks/open?project="+damage.project).Asks); !slices.Equal(old, asked) {
				t.Fatalf("control: GET /api/v1/asks/open lists %v, want the three asks %v", old, asked)
			}

			before := len(logs.String())
			page := readShownQuestions(t, handler, "/api/v2/asks?state=open&sort=created_at&project="+damage.project)
			if got := idsOfQuestions(page.Items); !slices.Equal(got, asked) || page.Total != len(asked) {
				t.Fatalf("GET /api/v2/asks lists %v of a total of %d, want the three asks that the old route lists, %v", got, page.Total, asked)
			}
			whole, shown := page.Items[0], page.Items[1]
			author := whole.Author
			if damage.name == "author" {
				author = model.Actor{Kind: "system", ID: "unknown"}
			}
			if shown.Author.Kind != author.Kind || shown.Author.ID != author.ID {
				t.Errorf("the ask's author = %s %s, want %s %s", shown.Author.Kind, shown.Author.ID, author.Kind, author.ID)
			}
			if string(shown.Answer) != "null" || shown.Rewrite != nil || shown.State != "open" {
				t.Errorf("the ask is %s with the answer %s and the rewrite %s, want it open with neither", shown.State, shown.Answer, shown.Rewrite)
			}
			if string(shown.Anchor) != "null" || shown.AnchorArtifact != nil {
				t.Errorf("the ask's anchor = %s in the document %s, want neither", shown.Anchor, shown.AnchorArtifact)
			}
			requireOneWarningOfAsk(t, logs.String()[before:], asked[1], issue, "is shown without a stored value", damage.logged, damage.stored)
		})
	}
}

const (
	unreadableAnchor = `
		update asks set anchor = jsonb_build_object('artifact_id', block_artifact_id, 'version', 'misplaced')
		where id = $1::text::uuid`
	unreadableAnswerTime = `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('` + graphstore.KindAsk + `', $1, '` + graphstore.TupleAnsweredAt + `', '` + graphstore.KindValue + `', 'next Tuesday', now(),
			'{"kind":"user","id":"alice"}'::jsonb, 0, true)`
	unreadableRewording = `
		insert into ask_rewrites (ask_id, run, state, asked_by, original)
		values ($1::text::uuid, gen_random_uuid(), 'rewriting', '{"kind":"user","id":"alice"}'::jsonb, '"misworded"'::jsonb)`
)

func damageQuestion(t *testing.T, pool *store.Pool, statement, ask string) {
	t.Helper()
	if stored, err := pool.Exec(t.Context(), statement, ask); err != nil || stored.RowsAffected() != 1 {
		t.Fatalf("store a value that does not decode for the ask %s: %d rows, %v", ask, stored.RowsAffected(), err)
	}
}

func issueOfThreeQuestions(t *testing.T, handler http.Handler, project string) (string, []string) {
	t.Helper()
	issue := apitest.CreateSpecIssue(t, handler, project,
		":::ask{#store}\nWhich store?\n:::\n\n:::ask{#name}\nWhich name?\n:::\n\n:::ask{#port}\nWhich port?\n:::\n")
	view, _ := waitForOpenQuestions(t, handler, issue.Key, 3)
	return issue.Key, []string{view.OpenQuestions[0].ID, view.OpenQuestions[1].ID, view.OpenQuestions[2].ID}
}

type shownQuestion struct {
	ID             string          `json:"id"`
	State          string          `json:"state"`
	Author         model.Actor     `json:"author"`
	Anchor         json.RawMessage `json:"anchor"`
	AnchorArtifact json.RawMessage `json:"anchor_artifact"`
	Answer         json.RawMessage `json:"answer"`
	Rewrite        json.RawMessage `json:"rewrite"`
}

type shownQuestions struct {
	OpenQuestions []shownQuestion `json:"open_questions"`
	Asks          []shownQuestion `json:"asks"`
	Items         []shownQuestion `json:"items"`
	Total         int             `json:"total"`
}

func readShownQuestions(t *testing.T, handler http.Handler, target string) shownQuestions {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s, want 200", target, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[shownQuestions](t, response)
}

func idsOfQuestions(shown []shownQuestion) []string {
	ids := []string{}
	for _, question := range shown {
		ids = append(ids, question.ID)
	}
	return ids
}

func requireOneWarningOfAsk(t *testing.T, logged, ask, issue, message, value, stored string) {
	t.Helper()
	warned := []string{}
	for line := range strings.Lines(logged) {
		if strings.Contains(line, "level=WARN") && strings.Contains(line, "ask="+ask) {
			warned = append(warned, line)
		}
	}
	if len(warned) != 1 || !strings.Contains(warned[0], message) || !strings.Contains(warned[0], "issue="+issue) || !strings.Contains(warned[0], value) {
		t.Errorf("the read logged %q of the ask %s, want one WARN that it %s, with issue=%s and %s", warned, ask, message, issue, value)
	}
	if strings.Contains(logged, stored) {
		t.Errorf("the log holds the stored words %q:\n%s", stored, logged)
	}
}

func waitForOpenQuestions(t *testing.T, handler http.Handler, key string, want int) (issues.IssueDecisionsForTest, []string) {
	t.Helper()
	var view issues.IssueDecisionsForTest
	questions := testwait.Until(t, fmt.Sprintf("the issue's decisions to hold %d open questions (the questions last read)", want), func() ([]string, bool) {
		view = testserver.ReadIssueDecisions(t, handler, key)
		questions := []string{}
		for _, question := range view.OpenQuestions {
			questions = append(questions, question.Question)
		}
		return questions, len(questions) == want
	})
	return view, questions
}
