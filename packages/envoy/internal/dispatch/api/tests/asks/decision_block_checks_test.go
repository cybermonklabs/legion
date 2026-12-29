//go:build testhooks

package asks_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func suggestedOwnerKeys(suggestions *displaymodel.Suggestions) []string {
	if suggestions == nil {
		return nil
	}
	return apitest.RelatedOwnerKeys(suggestions.Related)
}

func TestDecisionBlockCheckAnswersTheEditsNewBlock(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held()})
	apitest.CreateSuggestionProject(t, handler, "DBLK")
	target := apitest.CreateSearchIssue(t, handler, "DBLK", "Dashboard ledger for zymurgy batches", "")
	spec := "# Spec\n\nPlanning notes.\n"
	issue := testserver.CreateAdviceIssue(t, handler, "DBLK", "Quarterly planning", &spec)
	testserver.RefreshTermStats(t, database, "DBLK")

	const question = "Should zymurgy ledger totals round down?"
	checks, present := apitest.DecisionBlockChecksOf(t, apitest.EditDocument(t, handler, issue.PrimaryArtifactID,
		apitest.InsertAtEnd(":::ask{#rounding}\n"+question+"\n:::")))
	if !present || len(checks) != 1 {
		t.Fatalf("decision_block_checks = %+v (present %t), want one", checks, present)
	}
	check := checks[0]
	if check.BlockID != "rounding" || check.Question != question {
		t.Fatalf("check = %+v, want the block rounding and its question", check)
	}
	if check.Suggestions == nil || check.Suggestions.Outcome != "found" || !slices.Contains(suggestedOwnerKeys(check.Suggestions), target) {
		t.Fatalf("check suggestions = %+v, want %s found", check.Suggestions, target)
	}
	if slices.Contains(suggestedOwnerKeys(check.Suggestions), issue.Key) {
		t.Fatalf("check suggestions = %+v, want the document's own issue %s left out", check.Suggestions, issue.Key)
	}
	rows := apitest.ReadDecisionBlockRows(t, database)
	if len(rows) != 1 || rows[0].BlockID != "rounding" || rows[0].IssueKey == nil || *rows[0].IssueKey != issue.Key ||
		rows[0].ArtifactID != nil || rows[0].Outcome != "found" || rows[0].ActorID != "alice" {
		t.Fatalf("ask block rows = %+v, want one found check of rounding on %s", rows, issue.Key)
	}

	for name, body := range map[string]map[string]any{
		"plain text": apitest.InsertAtEnd("A plain revision."),
		"a reworded block": {"ops": []map[string]any{{
			"op": "replace", "find": question, "with": "Should zymurgy ledger totals round up?",
		}}},
	} {
		checks, present := apitest.DecisionBlockChecksOf(t, apitest.EditDocument(t, handler, issue.PrimaryArtifactID, body))
		if present {
			t.Fatalf("%s: decision_block_checks = %+v, want the field absent", name, checks)
		}
	}
	if rows := apitest.ReadDecisionBlockRows(t, database); len(rows) != 1 {
		t.Fatalf("ask block rows = %+v, want only the first edit's check", rows)
	}
}

func TestDecisionBlockChecksPastFiveAreNotMade(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held()})
	apitest.CreateSuggestionProject(t, handler, "SIX")
	apitest.CreateSearchIssue(t, handler, "SIX", "Dashboard ledger for zymurgy batches", "")
	spec := "# Spec\n\nPlanning notes.\n"
	issue := testserver.CreateAdviceIssue(t, handler, "SIX", "Six decisions", &spec)
	testserver.RefreshTermStats(t, database, "SIX")

	var markdown []string
	for index := range 6 {
		markdown = append(markdown, fmt.Sprintf(":::ask{#choice%d}\nWhich zymurgy ledger layout %d?\n:::", index, index))
	}
	checks, present := apitest.DecisionBlockChecksOf(t, apitest.EditDocument(t, handler, issue.PrimaryArtifactID, apitest.InsertAtEnd(strings.Join(markdown, "\n\n"))))
	if !present || len(checks) != 6 {
		t.Fatalf("decision_block_checks = %+v (present %t), want six", checks, present)
	}
	for index, check := range checks {
		if check.BlockID != fmt.Sprintf("choice%d", index) || check.Question != fmt.Sprintf("Which zymurgy ledger layout %d?", index) {
			t.Fatalf("check %d = %+v, want block choice%d in document order", index, check, index)
		}
		if check.Suggestions == nil {
			t.Fatalf("check %d has no suggestions", index)
		}
		if index < 5 && check.Suggestions.Outcome == "not_made" {
			t.Fatalf("check %d = %+v, want it made", index, check.Suggestions)
		}
	}
	sixth := checks[5].Suggestions
	if sixth.Outcome != "not_made" || sixth.Missing != "more than five new ask blocks in one edit" ||
		sixth.Related == nil || len(sixth.Related) != 0 {
		t.Fatalf("sixth check = %+v, want not made for too many blocks", sixth)
	}
	rows := apitest.ReadDecisionBlockRows(t, database)
	if len(rows) != 6 {
		t.Fatalf("ask block rows = %+v, want six", rows)
	}
	var tooMany []string
	for _, row := range rows {
		if row.Reason != nil && *row.Reason == "too_many_blocks" {
			if row.Outcome != "not_made" {
				t.Fatalf("too_many_blocks row = %+v, want not made", row)
			}
			tooMany = append(tooMany, row.BlockID)
		}
	}
	if !slices.Equal(tooMany, []string{"choice5"}) {
		t.Fatalf("too_many_blocks rows = %v, want choice5 alone", tooMany)
	}
}

func TestDecisionBlockCheckDoesNotHoldTheConditionalEditGate(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held(), Settle: apitest.PastTheRun})
	apitest.CreateSuggestionProject(t, handler, "GATE")
	spec := "# Spec\n\nPlanning notes.\n"
	issue := testserver.CreateAdviceIssue(t, handler, "GATE", "Gated edits", &spec)
	testserver.AwaitTermStatsRefresh(t, served, "GATE")
	testserver.RefreshTermStats(t, database, "GATE")

	lockTx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin lock tx: %v", err)
	}
	testcleanup.Add(t, func() { _ = lockTx.Rollback(context.Background()) })
	if _, err := lockTx.Exec(context.Background(), "lock table search_term_stats in access exclusive mode"); err != nil {
		t.Fatalf("lock search_term_stats: %v", err)
	}

	const question = "Which zymurgy deployment window?"
	first := apitest.InsertAtEnd(":::ask{#window}\n" + question + "\n:::")
	first["precondition"] = map[string]string{"document": apitest.ReadDocumentPrecondition(t, handler, issue.PrimaryArtifactID).Token}
	ctx := testwait.Context(t)
	target := "/api/v1/artifacts/" + issue.PrimaryArtifactID + "/edits"
	firstDone := apitest.StartJSONRequest(t, ctx, handler, http.MethodPost, target, first)
	apitest.WaitForDatabaseLocks(t, lockTx, 1)
	if got := apitest.ReadDocumentPrecondition(t, handler, issue.PrimaryArtifactID).Markdown; !strings.Contains(got, question) {
		t.Fatalf("document while the first check is blocked = %q, want the committed question %q", got, question)
	}
	paragraph := apitest.ReadDocumentPreconditionBlocks(t, handler, issue.PrimaryArtifactID)[1]
	second := map[string]any{
		"ops":          []map[string]string{{"op": "replace", "find": "Planning notes.", "with": "Planning notes, revised."}},
		"precondition": map[string]any{"blocks": []map[string]string{{"id": paragraph.ID, "token": paragraph.Token}}},
	}

	secondResponse := testwait.Receive(t, "the second edit to answer while the first check is locked",
		apitest.StartJSONRequest(t, ctx, handler, http.MethodPost, target, second))
	select {
	case response := <-firstDone:
		t.Fatalf("the first edit answered (status %d) before the second, which waited on its gate", response.Code)
	default:
	}
	if secondResponse.Code != http.StatusOK {
		t.Fatalf("second edit: status=%d body=%s", secondResponse.Code, secondResponse.Body.String())
	}

	if err := lockTx.Rollback(context.Background()); err != nil {
		t.Fatalf("release the lock: %v", err)
	}
	checks, present := apitest.DecisionBlockChecksOf(t, testwait.Receive(t, "the first edit to answer after the lock was released", firstDone))
	if !present || len(checks) != 1 || checks[0].BlockID != "window" {
		t.Fatalf("first edit's decision_block_checks = %+v, want the block window", checks)
	}
}

func TestDecisionBlockCheckOnAProjectDocumentLeavesTheDocumentOut(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held()})
	apitest.CreateSuggestionProject(t, handler, "PDBL")
	target := apitest.CreateSearchIssue(t, handler, "PDBL", "Dashboard ledger for zymurgy batches", "")
	upload := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/PDBL/artifacts", map[string]string{
		"name": "zymurgy-notes.md", "content": "# Zymurgy ledger notes\n\nThe zymurgy ledger totals drift.\n",
	}, "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("project upload: status=%d body=%s", upload.Code, upload.Body.String())
	}
	document := apitest.DecodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, upload).Artifact.ID
	testserver.RefreshTermStats(t, database, "PDBL")

	checks, present := apitest.DecisionBlockChecksOf(t, apitest.EditDocument(t, handler, document,
		apitest.InsertAtEnd(":::ask{#rounding}\nShould zymurgy ledger totals round down?\n:::")))
	if !present || len(checks) != 1 || checks[0].BlockID != "rounding" || checks[0].Suggestions == nil {
		t.Fatalf("decision_block_checks = %+v (present %t), want the block rounding checked", checks, present)
	}
	suggestions := checks[0].Suggestions
	if suggestions.Outcome != "found" || !slices.Contains(suggestedOwnerKeys(suggestions), target) {
		t.Fatalf("suggestions = %+v, want %s found", suggestions, target)
	}
	for _, item := range suggestions.Related {
		if item.ID == document || item.Owner.ArtifactID == document {
			t.Fatalf("suggestions = %+v, want the document %s itself left out", suggestions, document)
		}
	}
	rows := apitest.ReadDecisionBlockRows(t, database)
	if len(rows) != 1 || rows[0].IssueKey != nil || rows[0].ArtifactID == nil || *rows[0].ArtifactID != document ||
		rows[0].BlockID != "rounding" || rows[0].Outcome != "found" {
		t.Fatalf("ask block rows = %+v, want one found check of rounding on the document %s", rows, document)
	}
}

func TestDecisionBlockChecksEachReadTheirAskStatesAndRecord(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held()})
	apitest.CreateSuggestionProject(t, handler, "RACE")
	const shared = " For the aerostat programme."
	blocks := []struct{ id, title, asked, restated string }{
		{"hangar", "Storage planning", "Which zeppelin hangar should store the blimps?", "Which zeppelin hangar stores the blimps?"},
		{"lacquer", "Paint planning", "Which lacquer coats the dirigible gondolas?", "Which lacquer should coat dirigible gondolas?"},
		{"pilot", "Crew planning", "Who pilots the airship on weekends?", "Who should pilot the airship at weekends?"},
		{"fjord", "Route planning", "Should the balloon cross the fjord at dawn?", "Does the balloon cross the fjord at dawn?"},
		{"harbour", "Dock planning", "Which harbour moors the hovercraft?", "Which harbour should moor the hovercraft?"},
	}
	titles := make([]string, len(blocks))
	questions := make([]string, len(blocks))
	for i, block := range blocks {
		titles[i], questions[i] = block.title, block.asked+shared
	}
	owners := apitest.SeedRelatedTitles(t, database, "RACE", titles)
	ids := apitest.OpenRelatedFixtureAsks(t, handler, owners, questions)
	asks := map[string]string{}
	for i, block := range blocks {
		asks[block.id] = ids[i]
		answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+asks[block.id]+"/answer",
			map[string]any{"selected": []string{"Brass"}, "text": strings.Repeat("ballast ", contracts.DispatchEventBodyMax/len("ballast "))}, "alice")
		if answered.Code != http.StatusOK {
			t.Fatalf("answer the %s ask: status=%d body=%s", block.id, answered.Code, answered.Body.String())
		}
	}
	spec := "# Spec\n\nPlanning notes.\n"
	issue := testserver.CreateAdviceIssue(t, handler, "RACE", "Fleet decisions", &spec)
	testserver.RefreshTermStats(t, database, "RACE")

	var markdown []string
	for _, block := range blocks {
		markdown = append(markdown, ":::ask{#"+block.id+"}\n"+block.restated+shared+"\n:::")
	}
	checks, present := apitest.DecisionBlockChecksOf(t, apitest.EditDocument(t, handler, issue.PrimaryArtifactID, apitest.InsertAtEnd(strings.Join(markdown, "\n\n"))))
	if !present || len(checks) != len(blocks) {
		t.Fatalf("decision_block_checks = %+v (present %t), want %d", checks, present, len(blocks))
	}
	for index, check := range checks {
		block := blocks[index]
		if check.BlockID != block.id || check.Suggestions == nil {
			t.Fatalf("check %d = %+v, want block %s checked", index, check, block.id)
		}
		listed := false
		for _, item := range check.Suggestions.Related {
			if item.Kind == "ask" && item.ID == asks[block.id] {
				listed = item.Ask != nil && item.Ask.State == "answered"
			}
		}
		if !listed {
			t.Fatalf("block %s: related = %+v, want the ask %s listed with its answered state", block.id, check.Suggestions.Related, asks[block.id])
		}
	}
	var recorded []string
	for _, row := range apitest.ReadDecisionBlockRows(t, database) {
		recorded = append(recorded, row.BlockID)
	}
	slices.Sort(recorded)
	if want := []string{"fjord", "hangar", "harbour", "lacquer", "pilot"}; !slices.Equal(recorded, want) {
		t.Fatalf("recorded ask blocks = %v, want %v", recorded, want)
	}
}
