//go:build testhooks

package asks_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/nodes"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func decisionMemberLink(t *testing.T, read nodes.IssueDecisionsForTest, ref, target string) displaymodel.DecisionLink {
	t.Helper()
	for _, decision := range read.Decisions {
		if decision.Ref != ref {
			continue
		}
		for _, link := range decision.Links {
			if link.To.ID == target {
				return link
			}
		}
		t.Fatalf("the decisions member's %s answers no link to %s; it answers %s", ref, target, apitest.AsJSON(t, decision.Links))
	}
	t.Fatalf("the decisions member answers no decision %s; it answers %s", ref, apitest.AsJSON(t, read.Decisions))
	return displaymodel.DecisionLink{}
}

func requireV2ReadsTheSameDecisions(t *testing.T, handler http.Handler, key string) {
	t.Helper()
	read := func(target string) map[string]any {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[map[string]any](t, response)
	}
	v1, v2 := "/api/v1/issues/"+key+"/decisions", "/api/v2/issues/"+key+"/decisions"
	old := read(v1)
	entries, decisions := old["entries"].([]any), old["decisions"].([]any)
	marks := read(v1 + "?view=spec-marks")["entries"].([]any)
	marked := []any{}
	for _, decision := range decisions {
		if slices.ContainsFunc(marks, func(entry any) bool { return entry.(map[string]any)["ref"] == decision.(map[string]any)["ref"] }) {
			marked = append(marked, decision)
		}
	}
	for _, row := range []struct {
		query          string
		entries, items []any
		total          int
	}{
		{"", nil, decisions, len(decisions)},
		{"?include=entries", entries, decisions, len(decisions)},
		{"?include=entries&limit=1", entries, decisions[:min(1, len(decisions))], len(decisions)},
		{"?include=entries&offset=100", entries, []any{}, len(decisions)},
		{"?view=spec-marks", nil, marked, len(marked)},
		{"?view=spec-marks&include=entries&limit=1", marks, marked[:min(1, len(marked))], len(marked)},
	} {
		answer := read(v2 + row.query)
		held, _ := answer["entries"].([]any)
		if _, answered := answer["entries"]; answered != (row.entries != nil) || !reflect.DeepEqual(held, row.entries) {
			t.Errorf("GET %s%s answers the entries %s, want those of GET %s: %s", v2, row.query, apitest.AsJSON(t, held), v1, apitest.AsJSON(t, row.entries))
		}
		if answer["total"] != float64(row.total) || !reflect.DeepEqual(answer["items"], row.items) {
			t.Errorf("GET %s%s answers %v items %s, want %d in all and %s", v2, row.query, answer["total"], apitest.AsJSON(t, answer["items"]), row.total, apitest.AsJSON(t, row.items))
		}
		if !reflect.DeepEqual(answer["document"], old["document"]) {
			t.Errorf("GET %s%s answers the document %v, want %v", v2, row.query, answer["document"], old["document"])
		}
	}
}

func versionCreatedAt(t *testing.T, database *store.Store, artifactID string, number int) time.Time {
	t.Helper()
	var at time.Time
	if err := database.Pool.QueryRow(context.Background(),
		`select created_at from artifact_versions where artifact_id = $1::uuid and number = $2`, artifactID, number).Scan(&at); err != nil {
		t.Fatalf("read when version %d of %s was written: %v", number, artifactID, err)
	}
	return at
}

const (
	viewAnswer      = "Plain HTTP until a client streams."
	viewDeclineNote = "Not mine to choose: ask the design lead."
	viewD1Words     = "REST for every service this quarter."
	viewD1Reason    = "A client that needs streaming would change it."
	viewAskA1       = ":::ask{#a1 urgency=\"med\" multiple=\"false\" shaped=\"dispatch://CORE-1/spec#b-r1\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n"
	viewSpec        = ":::requirement{#r1}\nOne.\n:::\n\n:::requirement{#r2}\nTwo.\n:::\n\n:::requirement{#r3}\nThree.\n:::\n\n" +
		":::requirement{#r4}\nFour.\n:::\n\n" + viewAskA1 + "\n" +
		":::ask{#a3 urgency=\"low\" multiple=\"false\"}\nWhich logo?\n\n- Blue: The old one\n- Red: A new one\n:::\n\n" +
		":::ask{#a4 urgency=\"high\" multiple=\"false\"}\nWho owns the rollout?\n\n- Ops: The ops team\n- Dev: The service team\n:::\n"
)

func requireEntriesReadOwnDocuments(t *testing.T, database *store.Store, key string) {
	t.Helper()
	ctx := context.Background()
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze artifacts, asks, graph_nodes, graph_tuples, document_blocks, block_refs, document_block_versions`); err != nil {
		t.Fatalf("analyze the tables the plan reads: %v", err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the transaction the plan is read in: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, setting := range []string{"enable_seqscan", "enable_bitmapscan", "enable_hashjoin", "enable_mergejoin"} {
		if _, err := tx.Exec(ctx, `set local `+setting+` = off`); err != nil {
			t.Fatalf("turn %s off: %v", setting, err)
		}
	}
	rows, err := tx.Query(ctx, `explain (costs off) `+nodes.DecisionEntriesReadForTest(), key,
		refs.VisibilityArg(model.Actor{Kind: "user", ID: "alice"}), nodes.EntryFactKindsForTest, pmdoc.WaitingTypes(), access.VisibilityArgument(*model.ServerViewer))
	if err != nil {
		t.Fatalf("read the plan of the entries statement: %v", err)
	}
	var plan []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatalf("scan a line of the plan: %v", err)
		}
		plan = append(plan, line)
	}
	rows.Close()
	text := strings.Join(plan, "\n")
	t.Logf("the plan of the entries statement:\n%s", text)
	if strings.Contains(text, "Seq Scan") {
		t.Errorf("the entries statement scans a table past the issue's own rows:\n%s", text)
	}
	for index, line := range plan {
		if !strings.Contains(line, " on graph_nodes") && !strings.Contains(line, " on graph_tuples") {
			continue
		}
		condition := ""
		if index+1 < len(plan) {
			condition = plan[index+1]
		}
		if !strings.Contains(condition, "Index Cond:") ||
			!strings.Contains(condition, "(id = ") && !strings.Contains(condition, "(from_id = ") && !strings.Contains(condition, "(to_id = ") {
			t.Errorf("the plan reads %q with %q, which binds no node's id", strings.TrimSpace(line), strings.TrimSpace(condition))
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheDecisionsReadAnswersEveryDecisionInOrder(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", viewSpec)
	if issue.Key != "CORE-1" {
		t.Fatalf("the seeded issue is %s, want CORE-1, which the answered ask's shaped link names", issue.Key)
	}
	spec := apitest.ReadDecisionDocument(t, database, issue.Key, "spec")
	pointer := func(block string) string { return "dispatch://" + issue.Key + "/spec#b-" + block }
	apitest.SettleIssue(t, documents, issue.Key)
	answered, declined, openInSpec := apitest.BlockAskID(t, handler, issue.Key, "a1"), apitest.BlockAskID(t, handler, issue.Key, "a3"), apitest.BlockAskID(t, handler, issue.Key, "a4")
	apitest.AnswerDecisionBlock(t, handler, answered, "bob", []string{"REST"}, viewAnswer, nil)
	if response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+declined+"/state", map[string]any{"state": "declined", "reason": viewDeclineNote}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("alice declines a3: status=%d body=%s", response.Code, response.Body.String())
	}
	testserver.AgentEdit(t, handler, spec.Id, apitest.LatestVersion(t, database, spec.Id).Number+1,
		map[string]string{"op": "insert", "after": "end", "markdown": ":::decision{#d9}\nThe spec's own choice: one region.\n:::\n"})
	apitest.AgentUploadAs(t, handler, issue.Key, "notes.md",
		":::ask{#a2 urgency=\"high\" multiple=\"false\"}\nShip on Friday?\n\n- Yes: Ship it\n- No: Wait a week\n:::\n\n"+viewAskA1+"\n"+
			":::decision{#d9 uncertainty=\"medium\" uncertainty_reason=\"A second region's cost would change it.\"}\nThe notes' own choice: two regions.\n:::\n", nil)
	apitest.SettleIssue(t, documents, issue.Key)
	notes := apitest.ReadDecisionDocument(t, database, issue.Key, "notes-md")
	openInNotes := apitest.BlockAskID(t, handler, issue.Key, "a2")
	choicesText := func(words, readings string) string {
		return "::::decision{#d1 shaped=\"" + pointer("r1") + " " + pointer("r2") + " " + pointer("r3") +
			"\" uncertainty=\"low\" uncertainty_reason=\"" + viewD1Reason + "\"}\n" + words + "\n" + readings + "::::\n"
	}
	apitest.AgentUploadAs(t, handler, issue.Key, "choices.md", choicesText(viewD1Words, ""), nil)
	choices := apitest.ReadDecisionDocument(t, database, issue.Key, "choices-md")

	if copied := apitest.CurrentTies(t, database, notes.Address("a1"), graphstore.TupleCopiedFrom); len(copied) != 1 || copied[0].ToKind != graphstore.KindAsk || copied[0].ToID != answered {
		t.Fatalf("notes.md's a1 states the copied_from %s, want one, to the answered ask %s: the copy this case reads", apitest.TuplesText(copied), answered)
	}

	onlyNotes := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks?document="+notes.Id, nil, "alice")
	if onlyNotes.Code != http.StatusOK {
		t.Fatalf("read asks on the notes: %d %s", onlyNotes.Code, onlyNotes.Body)
	}
	var noteAsks []string
	for _, row := range apitest.DecodeBody[[]displaymodel.IssueAskRow](t, onlyNotes) {
		noteAsks = append(noteAsks, row.ID)
	}
	if !slices.Equal(noteAsks, []string{answered, openInNotes}) {
		t.Errorf("notes asks %v, want the copied answered ask and the notes' own open ask", noteAsks)
	}

	requireV2ReadsTheSameDecisions(t, handler, issue.Key)
	requireV2ReadsTheSameDecisions(t, handler, apitest.CreateReferenceAPIIssue(t, handler, "CORE").Key)

	entries := testserver.ReadEntries(t, handler, issue.Key)
	byNode := testserver.EntriesByNode(entries)
	t.Logf("the Decisions read answers %d entries, keyed by node id: %v", len(entries), slices.Collect(func(yield func(string) bool) {
		for _, entry := range entries {
			if !yield(testserver.EntryKey(entry)) {
				return
			}
		}
	}))

	opens := map[string]bool{graphstore.KindAsk + ":" + openInSpec: true, graphstore.KindAsk + ":" + openInNotes: true}
	closedSeen := ""
	for _, entry := range entries {
		if opens[testserver.EntryKey(entry)] {
			if closedSeen != "" {
				t.Errorf("the open ask %s comes after %s, which is no open ask: every open ask comes first", testserver.EntryKey(entry), closedSeen)
			}
			continue
		}
		if closedSeen == "" {
			closedSeen = testserver.EntryKey(entry)
		}
	}
	for node := range opens {
		if entry := testserver.RequireEntry(t, entries, "an open ask", node); entry.AnswerState == nil || *entry.AnswerState != "open" {
			t.Errorf("the open ask %s reads the answer state %v, want open", node, entry.AnswerState)
		}
	}

	ask := testserver.RequireEntry(t, entries, "the answered ask", graphstore.KindAsk+":"+answered)
	if targets := testserver.ShapedTargets(ask); !slices.Equal(targets, []string{spec.Address("r1")}) || ask.Shaped[0].FromBlock != "a1" ||
		ask.Shaped[0].Event == nil {
		t.Errorf("the answered ask's entry answers the shaped links %s, want one, to %s, from its block a1, with the tuple's event",
			apitest.AsJSON(t, ask.Shaped), spec.Address("r1"))
	}
	wantOptions := []model.AskOption{{Label: "REST", Description: "Plain HTTP"}, {Label: "gRPC", Description: "Streaming"}}
	var question string
	if err := database.Pool.QueryRow(ctx, `select question from asks where id = $1::uuid`, answered).Scan(&question); err != nil {
		t.Fatalf("read the answered ask's row: %v", err)
	}
	storedAnswer, stated, err := graphstoretest.CurrentValue(ctx, database.Pool, graphstore.KindAsk, answered, graphstore.TupleAnswer)
	if err != nil || !stated {
		t.Fatalf("read the answered ask's answer off its node: stated %t, %v", stated, err)
	}
	if ask.Question == nil || *ask.Question != question || question != "Which transport?" || !reflect.DeepEqual(ask.Options, texttrees.AskOptions(wantOptions)) ||
		ask.Answer == nil || *ask.Answer != storedAnswer || storedAnswer != viewAnswer {
		t.Errorf("the answered ask's entry = %s, want the question %q as the store holds it, the options %+v the fixture wrote and the answer %q",
			apitest.AsJSON(t, ask), question, wantOptions, storedAnswer)
	}
	if held := strings.Count(apitest.AsJSON(t, entries), viewAnswer); held != 1 {
		t.Errorf("the read holds the answer %q %d times, want once, in the answered ask's answer:\n%s", viewAnswer, held, apitest.AsJSON(t, entries))
	}
	askEntries := 0
	for _, entry := range entries {
		if entry.Node == (nodes.DecisionEntryNodeForTest{Kind: graphstore.KindAsk, ID: answered}) {
			askEntries++
		}
		if entry.Document != nil && entry.Document.ArtifactID == notes.Id && entry.Document.BlockID == "a1" {
			t.Errorf("the copy of the answered ask in notes.md is an entry of its own: %s", apitest.AsJSON(t, entry))
		}
	}
	if askEntries != 1 {
		t.Errorf("the answered ask is %d entries, want one: its copy is none", askEntries)
	}

	refusal, found := byNode[graphstore.KindAsk+":"+declined]
	if !found || !refusal.Declined || refusal.Kind != "declined" || refusal.DeclinedNote == nil || *refusal.DeclinedNote != viewDeclineNote ||
		refusal.Answer != nil || refusal.Selected != nil || refusal.AnsweredBy != nil || refusal.AnsweredAt != nil || refusal.DecidedBy != nil {
		t.Errorf("the declined ask's entry (found %t) = %s, want one marked declined with the note %q and no answer",
			found, apitest.AsJSON(t, refusal), viewDeclineNote)
	}
	t.Logf("the declined ask's entry as the read answers it: %s", apitest.AsJSON(t, refusal))

	d1 := testserver.RequireEntry(t, entries, "the agent's decision", refs.BlockNodeKind+":"+choices.Address("d1"))
	decidedBy := apitest.RequireDecidedByNode(t, database, "the agent's decision", choices.Address("d1"), graphstore.KindSession, apitest.DecidingSession)
	if !strings.Contains(d1.Text, viewD1Words) || d1.Kind != "agent" || d1.Uncertainty == nil || *d1.Uncertainty != "low" ||
		d1.UncertaintyReason == nil || *d1.UncertaintyReason != viewD1Reason || d1.DecidedBy == nil ||
		*d1.DecidedBy != (nodes.DecisionDeciderForTest{Kind: decidedBy.ToKind, ID: decidedBy.ToID}) {
		t.Errorf("the agent's decision's entry = %s, want its words %q, uncertainty low, the reason %q and the author %s:%s",
			apitest.AsJSON(t, d1), viewD1Words, viewD1Reason, decidedBy.ToKind, decidedBy.ToID)
	}

	for _, entry := range entries {
		switch entry.Node.Kind {
		case graphstore.KindAsk:
			if !strings.HasSuffix(entry.Ref, "/ask/"+entry.Node.ID) {
				t.Errorf("the ask entry %s links %q, want the ask's own address", testserver.EntryKey(entry), entry.Ref)
			}
		case refs.BlockNodeKind:
			if entry.Document == nil || entry.Document.Block != entry.Node.ID {
				t.Errorf("the decision entry %s names the place %s, want its own node", testserver.EntryKey(entry), apitest.AsJSON(t, entry.Document))
			}
		default:
			t.Errorf("the entry %s is held by a node of kind %q, want an ask or a decision's block", testserver.EntryKey(entry), entry.Node.Kind)
		}
	}
	inNotes := testserver.RequireEntry(t, entries, "the ask notes.md holds", graphstore.KindAsk+":"+openInNotes)
	if inNotes.Document == nil || inNotes.Document.ArtifactID != notes.Id || inNotes.Document.Block != notes.Address("a2") {
		t.Errorf("the ask whose block is in notes.md names the place %s, want notes.md's block %s and not the spec's", apitest.AsJSON(t, inNotes.Document), notes.Address("a2"))
	}

	specD9 := testserver.RequireEntry(t, entries, "the spec's d9", refs.BlockNodeKind+":"+spec.Address("d9"))
	notesD9 := testserver.RequireEntry(t, entries, "notes.md's d9", refs.BlockNodeKind+":"+notes.Address("d9"))
	if specD9.Node == notesD9.Node || !specD9.WaitingReview || !notesD9.WaitingReview {
		t.Fatalf("the two d9 decisions read %s and %s, want two nodes, each waiting for review", apitest.AsJSON(t, specD9), apitest.AsJSON(t, notesD9))
	}
	keepBlock(t, handler, spec.Id, "d9", specD9.TextSHA256)
	entries = testserver.ReadEntries(t, handler, issue.Key)
	if kept, other := testserver.RequireEntry(t, entries, "the spec's d9", testserver.EntryKey(specD9)), testserver.RequireEntry(t, entries, "notes.md's d9", testserver.EntryKey(notesD9)); kept.WaitingReview || !other.WaitingReview {
		t.Errorf("after a Keep of the spec's d9 it reads waiting_review %t and notes.md's d9 %t, want false and true", kept.WaitingReview, other.WaitingReview)
	}

	requirements := []string{spec.Address("r1"), spec.Address("r2"), spec.Address("r3")}
	var shapers []string
	for _, entry := range entries {
		if entry.Node.ID == choices.Address("d1") {
			shapers = append(shapers, fmt.Sprintf("%s shaping %v", testserver.EntryKey(entry), testserver.ShapedTargets(entry)))
		}
	}
	if len(shapers) != 1 {
		t.Fatalf("the Decisions read answers %d entries for the decision that shaped three requirement nodes: %v; want one, with the node id %s",
			len(shapers), shapers, choices.Address("d1"))
	}
	if d1 = testserver.RequireEntry(t, entries, "the agent's decision", testserver.EntryKey(d1)); !slices.Equal(testserver.ShapedTargets(d1), requirements) {
		t.Fatalf("the decision answers the spec nodes %v, want the three it shaped, %v", testserver.ShapedTargets(d1), requirements)
	}
	for _, link := range d1.Shaped {
		if link.FromBlock != "d1" {
			t.Errorf("the link %s of %s names the block %q it is written from, want d1, the decision's own block", link.To.ID, testserver.EntryKey(d1), link.FromBlock)
		}
	}
	t.Logf("the agent's decision's entry as the read answers it: %s", apitest.AsJSON(t, d1))
	requireEntriesReadOwnDocuments(t, database, issue.Key)

	if link := testserver.ShapedLink(t, d1, spec.Address("r1")); link.Stale || link.ChangedSinceTie || link.Event == nil || link.TextChangedEvent == nil {
		t.Fatalf("the link %s of %s reads %s before the requirement changed, want stale and changed_since_tie false, with both events", spec.Address("r1"), testserver.EntryKey(d1), apitest.AsJSON(t, link))
	}
	wroteD1, wroteD1At := d1.ChangedVersion, d1.ChangedAt
	if wroteD1 != 1 || wroteD1At == nil || !wroteD1At.Equal(versionCreatedAt(t, database, choices.Id, 1)) {
		t.Fatalf("the decision reads changed_version %d at %v, want version 1, which wrote it, at that version's created_at", wroteD1, wroteD1At)
	}
	reworded := testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "replace", "find": "One.", "with": "One, rewritten."}})
	d1 = testserver.RequireEntry(t, testserver.ReadEntries(t, handler, issue.Key), "the agent's decision", testserver.EntryKey(d1))
	if link := testserver.ShapedLink(t, d1, spec.Address("r1")); !link.ChangedSinceTie || link.Stale || link.TextChangedEvent == nil || link.Event == nil || *link.TextChangedEvent <= *link.Event {
		t.Errorf("the link %s of %s reads %s after version %d rewrote the requirement, want changed_since_tie true, its text changed after the tie, and stale false, the decision's words unchanged since the tie",
			spec.Address("r1"), testserver.EntryKey(d1), apitest.AsJSON(t, link), reworded.Number)
	}
	if link := testserver.ShapedLink(t, d1, spec.Address("r2")); link.Stale || link.ChangedSinceTie {
		t.Errorf("the link %s reads %s after a version that left it and the decision alone, want stale and changed_since_tie false", spec.Address("r2"), apitest.AsJSON(t, link))
	}
	if d1.ChangedVersion != wroteD1 || d1.ChangedAt == nil || !d1.ChangedAt.Equal(*wroteD1At) {
		t.Errorf("after the requirement's words changed the decision reads changed_version %d at %v, want %d at %v, unchanged",
			d1.ChangedVersion, d1.ChangedAt, wroteD1, wroteD1At)
	}
	apitest.AgentUploadAs(t, handler, issue.Key, "choices.md", choicesText("REST for every public service this quarter.", ""), nil)
	ownWords := apitest.LatestVersion(t, database, choices.Id)
	view := testserver.ReadIssueDecisions(t, handler, issue.Key)
	d1 = testserver.RequireEntry(t, view.Entries, "the agent's decision", testserver.EntryKey(d1))
	if d1.ChangedVersion != ownWords.Number || d1.ChangedAt == nil || !d1.ChangedAt.Equal(versionCreatedAt(t, database, choices.Id, ownWords.Number)) {
		t.Errorf("after its own words changed in version %d the decision reads changed_version %d at %v, want that version and its created_at %v",
			ownWords.Number, d1.ChangedVersion, d1.ChangedAt, versionCreatedAt(t, database, choices.Id, ownWords.Number))
	}
	if link := testserver.ShapedLink(t, d1, spec.Address("r2")); !link.Stale || link.ChangedSinceTie {
		t.Errorf("the link %s of %s reads %s after version %d reworded the decision, want stale true, the decision changed after the tie and the requirement not since, and changed_since_tie false",
			spec.Address("r2"), testserver.EntryKey(d1), apitest.AsJSON(t, link), ownWords.Number)
	}
	if link := testserver.ShapedLink(t, d1, spec.Address("r1")); !link.Stale || !link.ChangedSinceTie {
		t.Errorf("the link %s of %s reads %s after version %d reworded the decision, want stale and changed_since_tie true",
			spec.Address("r1"), testserver.EntryKey(d1), apitest.AsJSON(t, link), ownWords.Number)
	}
	for _, link := range d1.Shaped {
		if old := decisionMemberLink(t, view, d1.Ref, link.To.ID); old.Stale != link.Stale || old.ChangedSinceTie != link.ChangedSinceTie {
			t.Errorf("the link %s of %s reads stale %t and changed_since_tie %t in the decisions member and %t and %t in entries, want the same",
				link.To.ID, d1.Ref, old.Stale, old.ChangedSinceTie, link.Stale, link.ChangedSinceTie)
		}
	}
	apitest.AgentUploadAs(t, handler, issue.Key, "choices.md", choicesText("REST for every public service this quarter.",
		"\n:::reading{#g1}\nThe agent reads it as REST for the public services.\n:::\n"), nil)
	if moved := apitest.RowChangedVersion(t, database, choices, "d1"); moved <= ownWords.Number {
		t.Fatalf("the reading's version left d1's row at version %d; this case needs the row moved past %d", moved, ownWords.Number)
	}
	read := testserver.RequireEntry(t, testserver.ReadEntries(t, handler, issue.Key), "the agent's decision", testserver.EntryKey(d1))
	if read.ChangedVersion != ownWords.Number || read.ChangedAt == nil || !read.ChangedAt.Equal(*d1.ChangedAt) || read.TextSHA256 != d1.TextSHA256 {
		t.Errorf("after a reading was written under it the decision reads changed_version %d at %v summed %s, want %d at %v summed %s: a reading never changes the decision",
			read.ChangedVersion, read.ChangedAt, read.TextSHA256, ownWords.Number, d1.ChangedAt, d1.TextSHA256)
	}
	for _, step := range []struct{ what, reading string }{
		{"edited", "\n:::reading{#g1}\nThe agent reads it as REST for every public service.\n:::\n"},
		{"removed", ""},
	} {
		apitest.AgentUploadAs(t, handler, issue.Key, "choices.md", choicesText("REST for every public service this quarter.", step.reading), nil)
		read := testserver.RequireEntry(t, testserver.ReadEntries(t, handler, issue.Key), "the agent's decision", testserver.EntryKey(d1))
		if read.ChangedVersion != ownWords.Number || read.ChangedAt == nil || !read.ChangedAt.Equal(*d1.ChangedAt) || read.TextSHA256 != d1.TextSHA256 {
			t.Errorf("after its reading was %s the decision reads changed_version %d at %v summed %s, want %d at %v summed %s",
				step.what, read.ChangedVersion, read.ChangedAt, read.TextSHA256, ownWords.Number, d1.ChangedAt, d1.TextSHA256)
		}
	}
	apitest.AgentUploadAs(t, handler, issue.Key, "choices.md", choicesText(viewD1Words, ""), nil)
	changedBack := testserver.ReadIssueDecisions(t, handler, issue.Key)
	d1 = testserver.RequireEntry(t, changedBack.Entries, "the agent's decision", testserver.EntryKey(d1))
	if !strings.Contains(d1.Text, viewD1Words) {
		t.Fatalf("the decision reads %q after its words changed back, want %q", d1.Text, viewD1Words)
	}
	for _, link := range d1.Shaped {
		if link.Stale {
			t.Errorf("the link %s of %s reads %s after the words changed back to those it was tied at, want stale false", link.To.ID, testserver.EntryKey(d1), apitest.AsJSON(t, link))
		}
		if old := decisionMemberLink(t, changedBack, d1.Ref, link.To.ID); old.Stale {
			t.Errorf("the link %s of %s reads stale in the decisions member after the words changed back, want false", link.To.ID, d1.Ref)
		}
	}
	askBefore := testserver.RequireEntry(t, testserver.ReadEntries(t, handler, issue.Key), "the answered ask", graphstore.KindAsk+":"+answered)
	if askBefore.ChangedVersion != 1 || askBefore.ChangedAt == nil || !askBefore.ChangedAt.Equal(versionCreatedAt(t, database, spec.Id, 1)) {
		t.Errorf("the answered ask reads changed_version %d at %v, want version 1, which wrote its block, at its created_at", askBefore.ChangedVersion, askBefore.ChangedAt)
	}
	for _, step := range []struct{ what, reading string }{
		{"written", "The agent reads the answer as REST for every service."},
		{"edited", "The agent reads the answer as REST for every public service."},
		{"removed", ""},
	} {
		apitest.UploadAs(t, handler, issue.Key, "spec.md", withAskReading(t, testserver.DocumentMarkdown(t, handler, spec.Id), "a1", "ga", step.reading), "alice")
		apitest.SettleIssue(t, documents, issue.Key)
		if moved := apitest.RowChangedVersion(t, database, spec, "a1"); moved <= askBefore.ChangedVersion {
			t.Fatalf("the reading %s left a1's row at version %d; this case needs the row moved past %d", step.what, moved, askBefore.ChangedVersion)
		}
		read := testserver.RequireEntry(t, testserver.ReadEntries(t, handler, issue.Key), "the answered ask", graphstore.KindAsk+":"+answered)
		want := []string{}
		if step.reading != "" {
			want = []string{spec.Address("ga") + "<-" + graphstore.KindPerson + ":alice"}
		}
		if read.ChangedVersion != askBefore.ChangedVersion || read.ChangedAt == nil || !read.ChangedAt.Equal(*askBefore.ChangedAt) ||
			!slices.Equal(entryReadings(read), want) {
			t.Errorf("after a reading was %s in the answered ask it reads changed_version %d at %v with the readings %v, want %d at %v with %v",
				step.what, read.ChangedVersion, read.ChangedAt, entryReadings(read), askBefore.ChangedVersion, askBefore.ChangedAt, want)
		}
	}

	var heavy strings.Builder
	for item := 1; item <= apitest.ItemsUnderTheBlockBound; item++ {
		heavy.WriteString("- x\n")
	}
	heavy.WriteString("\n:::decision{#h1}\nThe heavy spec decides once.\n:::\n")
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "A heavy spec", "actor": apitest.SessionActor(), "spec": heavy.String(),
	})
	apitest.RequireAgentWrite(t, "the agent's heavy issue", created, http.StatusCreated)
	heavyIssue := apitest.DecodeBody[model.Issue](t, created)
	heavySpec := apitest.ReadDecisionDocument(t, database, heavyIssue.Key, "spec")
	text := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+heavySpec.Id+"?include=text,blocks", nil, "alice")
	if text.Code != http.StatusOK {
		t.Fatalf("read the heavy spec's blocks: status=%d body=%s", text.Code, text.Body.String())
	}
	if blocks := apitest.DecodeBody[documentkit.ArtifactTextForTest](t, text).Blocks; blocks == nil || len(*blocks) != apitest.BlocksOverTheBound {
		t.Fatalf("the heavy spec holds %v blocks, want %d, one over the bound", blocks, apitest.BlocksOverTheBound)
	}
	var rows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from document_blocks where artifact_id = $1::uuid`, heavySpec.Id).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("document_blocks holds %d rows of the heavy spec (%v), want none: its block index is owed", rows, err)
	}
	if indexed := apitest.BlockIndexVersion(t, database, heavySpec.Id); indexed != nil {
		t.Fatalf("the heavy spec's blocks are indexed at version %d, want them owed", *indexed)
	}
	heavyEntries := testserver.ReadEntries(t, handler, heavyIssue.Key)
	if len(heavyEntries) != 1 || heavyEntries[0].Node != (nodes.DecisionEntryNodeForTest{Kind: refs.BlockNodeKind, ID: heavySpec.Address("h1")}) ||
		!strings.Contains(heavyEntries[0].Text, "The heavy spec decides once.") || heavyEntries[0].ChangedVersion != 1 {
		t.Fatalf("the heavy spec's Decisions read answers %s, want its one decision %s, its words, at version 1", apitest.AsJSON(t, heavyEntries), heavySpec.Address("h1"))
	}
	requireV2ReadsTheSameDecisions(t, handler, heavyIssue.Key)
}

func TestTheDecisionsReadNamesASessionDeciderByTheTitleItStamped(t *testing.T) {
	t.Parallel()
	const (
		titledSession = "session-titled-0123456789"
		title         = "Legion planner · CORE-1"
	)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", ":::decision{#p1}\nAlice's spec decides.\n:::\n")
	apitest.AgentUploadAs(t, handler, issue.Key, "titled.md", ":::decision{#t1}\nThe titled session decides.\n:::\n",
		map[string]any{"actor": map[string]any{"kind": "session", "id": titledSession, "origin": map[string]any{"session_title": title}}})
	apitest.AgentUploadAs(t, handler, issue.Key, "untitled.md", ":::decision{#u1}\nThe untitled session decides.\n:::\n", nil)

	person := apitest.ReadDecisionDocument(t, database, issue.Key, "spec").Address("p1")
	titled := apitest.ReadDecisionDocument(t, database, issue.Key, "titled-md").Address("t1")
	untitled := apitest.ReadDecisionDocument(t, database, issue.Key, "untitled-md").Address("u1")
	requireDecidedBy(t, database, "the person's decision", person, "alice")
	apitest.RequireDecidedByNode(t, database, "the titled session's decision", titled, graphstore.KindSession, titledSession)
	apitest.RequireDecidedByNode(t, database, "the untitled session's decision", untitled, graphstore.KindSession, apitest.DecidingSession)

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/decisions", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/issues/%s/decisions: status=%d body=%s", issue.Key, response.Code, response.Body.String())
	}
	read := apitest.DecodeBody[struct {
		Entries []struct {
			Node      nodes.DecisionEntryNodeForTest `json:"node"`
			DecidedBy map[string]any                 `json:"decided_by"`
		} `json:"entries"`
	}](t, response)
	deciders := map[string]map[string]any{}
	for _, entry := range read.Entries {
		if entry.Node.Kind == refs.BlockNodeKind {
			deciders[entry.Node.ID] = entry.DecidedBy
		}
	}
	for _, want := range []struct {
		what, node string
		decider    map[string]any
	}{
		{"the titled session's decision", titled, map[string]any{"kind": graphstore.KindSession, "id": titledSession, "title": title}},
		{"the untitled session's decision", untitled, map[string]any{"kind": graphstore.KindSession, "id": apitest.DecidingSession}},
		{"the person's decision", person, map[string]any{"kind": graphstore.KindPerson, "id": "alice"}},
	} {
		decider, found := deciders[want.node]
		if !found || !reflect.DeepEqual(decider, want.decider) {
			t.Errorf("%s (%s): the read answers the decided_by %v (an entry %t), want %v", want.what, want.node, decider, found, want.decider)
		}
	}
}

func TestADecisionAPersonDecidedWaitsForNoReviewAndAnAgentsDoes(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", ":::decision{#p1}\nAlice's spec decides.\n:::\n")
	apitest.AgentUploadAs(t, handler, issue.Key, "agent.md", ":::decision{#a1}\nThe agent decides.\n:::\n", nil)

	person := apitest.ReadDecisionDocument(t, database, issue.Key, "spec").Address("p1")
	agent := apitest.ReadDecisionDocument(t, database, issue.Key, "agent-md").Address("a1")
	requireDecidedBy(t, database, "the person's decision", person, "alice")
	apitest.RequireDecidedByNode(t, database, "the agent's decision", agent, graphstore.KindSession, apitest.DecidingSession)

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/decisions", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/issues/%s/decisions: status=%d body=%s", issue.Key, response.Code, response.Body.String())
	}
	type readEntry struct {
		Node          nodes.DecisionEntryNodeForTest `json:"node"`
		Kind          string                         `json:"kind"`
		DecidedBy     map[string]any                 `json:"decided_by"`
		Kept          map[string]any                 `json:"kept"`
		WaitingReview *bool                          `json:"waiting_review"`
	}
	read := apitest.DecodeBody[struct {
		Entries []readEntry `json:"entries"`
	}](t, response)
	byNode := map[string]readEntry{}
	for _, entry := range read.Entries {
		if entry.Node.Kind == refs.BlockNodeKind {
			byNode[entry.Node.ID] = entry
		}
	}
	for _, want := range []struct {
		what, node string
		decider    map[string]any
		waiting    bool
	}{
		{"the person's decision", person, map[string]any{"kind": graphstore.KindPerson, "id": "alice"}, false},
		{"the agent's decision", agent, map[string]any{"kind": graphstore.KindSession, "id": apitest.DecidingSession}, true},
	} {
		entry, found := byNode[want.node]
		switch {
		case !found:
			t.Errorf("%s (%s): the read answers no entry for it", want.what, want.node)
		case entry.Kind != "agent" || entry.Kept != nil || !reflect.DeepEqual(entry.DecidedBy, want.decider):
			t.Errorf("%s (%s): the entry reads %s, want kind agent, the node's shape, no Keep and the decided_by %v",
				want.what, want.node, apitest.AsJSON(t, entry), want.decider)
		case entry.WaitingReview == nil || *entry.WaitingReview != want.waiting:
			t.Errorf("%s (%s): the entry reads %s, want waiting_review %t", want.what, want.node, apitest.AsJSON(t, entry), want.waiting)
		}
	}
}

func insertBareReading(t *testing.T, database *store.Store, address, parent string) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
		values ($1, $2, $3, $4, $5, '{}'::jsonb, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, 'CORE')
	`, refs.BlockNodeKind, address, refs.ReadingSupertag, graphstore.VisibilityProject, graphstore.StateLive); err != nil {
		t.Fatalf("insert the reading node %s: %v", address, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ($1, $2, $3, $1, $4, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, true)
	`, refs.BlockNodeKind, address, graphstore.TuplePartOf, parent); err != nil {
		t.Fatalf("insert the part_of of %s: %v", address, err)
	}
}

type decisionReadOf struct {
	words, sum, keptBy, keptSum string
	keptAt                      time.Time
	keptVersion                 int
}

func (read decisionReadOf) same(other decisionReadOf) bool {
	return read.words == other.words && read.sum == other.sum && read.keptBy == other.keptBy &&
		read.keptSum == other.keptSum && read.keptAt.Equal(other.keptAt) && read.keptVersion == other.keptVersion
}

func readOfEntry(entry nodes.DecisionEntryForTest) decisionReadOf {
	read := decisionReadOf{words: entry.Text, sum: entry.TextSHA256}
	if entry.KeptBy != nil {
		read.keptBy = *entry.KeptBy
	}
	if entry.KeptTextSum != nil {
		read.keptSum = *entry.KeptTextSum
	}
	if entry.Kept != nil {
		read.keptAt, read.keptVersion = entry.Kept.KeptAt, entry.Kept.ChangedVersion
	}
	return read
}

func entryReadings(entry nodes.DecisionEntryForTest) []string {
	held := make([]string, 0, len(entry.Readings))
	for _, reading := range entry.Readings {
		author := "nobody"
		if reading.AuthoredBy != nil {
			author = reading.AuthoredBy.Kind + ":" + reading.AuthoredBy.ID
		}
		held = append(held, reading.Node.ID+"<-"+author)
	}
	sort.Strings(held)
	return held
}

const (
	readingAsks = ":::ask{#a2 urgency=\"med\" multiple=\"false\"}\nShip on Friday?\n\n- Yes: Ship it\n- No: Wait a week\n:::\n"
	readingA1   = "ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n"
	readingD2   = ":::decision{#d2 replaced=\"true\"}\nWe shipped gRPC first.\n:::\n"
)

func TestAReadingIsAChildNodeOfTheDecisionItReads(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
	apitest.UploadAs(t, handler, issue.Key, "asks.md", ":::"+readingA1+":::\n\n"+readingAsks, "alice")
	apitest.SettleIssue(t, documents, issue.Key)
	answered, open := apitest.BlockAskID(t, handler, issue.Key, "a1"), apitest.BlockAskID(t, handler, issue.Key, "a2")
	apitest.AnswerDecisionBlock(t, handler, answered, "bob", []string{"REST"}, "REST, until a client streams.", nil)
	asks := apitest.ReadDecisionDocument(t, database, issue.Key, "asks-md")
	choicesText := func(words, reading string) string {
		if reading == "" {
			return ":::decision{#d1}\n" + words + "\n:::\n\n" + readingD2
		}
		return "::::decision{#d1}\n" + words + "\n\n" + reading + "::::\n\n" + readingD2
	}
	const words = "We ship REST first."
	apitest.AgentUploadAs(t, handler, issue.Key, "choices.md", choicesText(words, ""), nil)
	choices := apitest.ReadDecisionDocument(t, database, issue.Key, "choices-md")
	d1, g1 := choices.Address("d1"), choices.Address("g1")
	decisionNode := refs.BlockNodeKind + ":" + d1
	readD1 := func(what string) nodes.DecisionEntryForTest {
		t.Helper()
		return testserver.RequireEntry(t, testserver.ReadEntries(t, handler, issue.Key), what, decisionNode)
	}

	unkept := readD1("the agent's decision before its Keep")
	if !unkept.WaitingReview || unkept.Kept != nil {
		t.Fatalf("the agent's decision before any Keep reads %s, want it waiting for review and kept by nobody", apitest.AsJSON(t, unkept))
	}
	keepBlock(t, handler, choices.Id, "d1", unkept.TextSHA256)
	before := readD1("the agent's decision after its Keep")
	if before.WaitingReview || before.Kept == nil || before.Kept.KeptBy != "alice" || before.KeptBy == nil || *before.KeptBy != "alice" {
		t.Fatalf("the kept decision reads %s, want it kept by alice and waiting for no review", apitest.AsJSON(t, before))
	}
	first := readOfEntry(before)

	apitest.AgentUploadAs(t, handler, issue.Key, "choices.md",
		choicesText(words, ":::reading{#g1}\nThe agent reads it as REST for every service.\n:::\n"),
		map[string]any{"authored_by": map[string]any{"kind": "user", "id": "alice"}})
	if second := readOfEntry(readD1("the agent's decision with its reading")); !second.same(first) {
		t.Errorf("the decision's words, sum and Keep read %+v once the reading hangs under it, and %+v before: a reading never changes the decision", second, first)
	}

	entries := testserver.ReadEntries(t, handler, issue.Key)
	for _, entry := range entries {
		want := []string{}
		if testserver.EntryKey(entry) == decisionNode {
			want = []string{g1 + "<-" + graphstore.KindSession + ":" + apitest.DecidingSession}
		}
		if held := entryReadings(entry); !slices.Equal(held, want) {
			t.Errorf("the entry %s answers the readings %v, want %v", testserver.EntryKey(entry), held, want)
		}
	}

	g2 := choices.Address("g2")
	insertBareReading(t, database, g2, d1)
	t.Logf("inserted the reading %s into graph_nodes and graph_tuples by SQL, with its part_of to %s and no authored_by: the state a row written outside the server's write path leaves", g2, d1)
	if held, want := entryReadings(readD1("the agent's decision with a reading no write path wrote")),
		[]string{g1 + "<-" + graphstore.KindSession + ":" + apitest.DecidingSession, g2 + "<-nobody"}; !slices.Equal(held, want) {
		t.Errorf("the decision answers the readings %v, want %v: the bare reading with no author, neither left out nor given one", held, want)
	}

	askNode := graphstore.KindAsk + ":" + answered
	answeredBefore := testserver.RequireEntry(t, testserver.ReadEntries(t, handler, issue.Key), "the answered ask", askNode)
	apitest.AgentUploadAs(t, handler, issue.Key, "asks.md",
		"::::"+readingA1+"\n:::reading{#g3}\nThe agent reads the answer as REST for every service.\n:::\n::::\n\n"+readingAsks, nil)
	g3 := asks.Address("g3")
	apitest.SettleIssue(t, documents, issue.Key)
	answeredAfter := testserver.RequireEntry(t, testserver.ReadEntries(t, handler, issue.Key), "the answered ask", askNode)
	if held := entryReadings(answeredAfter); !slices.Equal(held, []string{g3 + "<-" + graphstore.KindSession + ":" + apitest.DecidingSession}) {
		t.Errorf("the answered ask answers the readings %v, want the reading %s, by the agent", held, g3)
	}
	t.Logf("the answered ask's entry with its reading as the read answers it: %s", apitest.AsJSON(t, answeredAfter))
	if !reflect.DeepEqual(answeredAfter.Question, answeredBefore.Question) || !reflect.DeepEqual(answeredAfter.Options, answeredBefore.Options) ||
		!reflect.DeepEqual(answeredAfter.Answer, answeredBefore.Answer) || !reflect.DeepEqual(answeredAfter.Selected, answeredBefore.Selected) ||
		answeredAfter.AnswerState == nil || *answeredAfter.AnswerState != "answered" || answeredAfter.WaitingReview {
		t.Errorf("the answered ask reads %s once a reading hangs in it and settlement ran, and read %s before: its question, options and answer stand",
			apitest.AsJSON(t, answeredAfter), apitest.AsJSON(t, answeredBefore))
	}

	asksVersion := apitest.LatestVersion(t, database, asks.Id).Number
	refused := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "asks.md", "actor": apitest.SessionActor(), "precondition": apitest.UploadBase(t, handler, asks.Id),
		"content": "::::" + readingA1 + "\n:::reading{#g3}\nThe agent reads the answer as REST for every service.\n:::\n::::\n\n" +
			"::::ask{#a2 urgency=\"med\" multiple=\"false\"}\nShip on Friday?\n\n- Yes: Ship it\n- No: Wait a week\n\n:::reading{#g4}\nThe agent reads it as shipping.\n:::\n::::\n",
	})
	if refused.Code < http.StatusBadRequest || !strings.Contains(refused.Body.String(), `\"g4\"`) ||
		!strings.Contains(refused.Body.String(), "dispatch://"+issue.Key+"/ask/"+open) {
		t.Errorf("a reading in the open ask answered status=%d body=%s, want a refusal naming the reading g4 and the ask dispatch://%s/ask/%s",
			refused.Code, refused.Body.String(), issue.Key, open)
	}
	if after := apitest.LatestVersion(t, database, asks.Id).Number; after != asksVersion {
		t.Errorf("the refused reading wrote version %d of asks.md, which stood at version %d", after, asksVersion)
	}

	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/artifacts", nil, "alice")
	var slugs []string
	for _, artifact := range apitest.DecodeBody[[]documentkit.ArtifactReadForTest](t, listed) {
		slugs = append(slugs, artifact.Slug)
	}
	sort.Strings(slugs)
	if want := []string{"asks-md", "choices-md", "spec"}; !slices.Equal(slugs, want) {
		t.Errorf("the issue lists the documents %v, want %v: a reading sits in no document of its own", slugs, want)
	}

	apitest.AgentUploadAs(t, handler, issue.Key, "choices.md", choicesText(words, ""), nil)
	if third := readOfEntry(readD1("the agent's decision after its reading went")); !third.same(first) {
		t.Errorf("the decision's words, sum and Keep read %+v after its reading went, and %+v before it was written", third, first)
	}

	apitest.AgentUploadAs(t, handler, issue.Key, "choices.md", choicesText("We ship gRPC first.", ""), nil)
	if changed := readD1("the agent's decision after its words changed"); !changed.WaitingReview || changed.TextSHA256 == first.sum {
		t.Errorf("the decision reads %s after its words changed, want a new sum and waiting for review again", apitest.AsJSON(t, changed))
	}
	agreed := func() (stored string) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select coalesce(string_agg(login || ' ' || text_sha256 || ' ' || agreed_at, '; ' order by id), 'none')
			from agreements where artifact_id = $1::uuid and block_id = 'd1'`, choices.Id).Scan(&stored); err != nil {
			t.Fatalf("read the agreements with d1: %v", err)
		}
		return stored
	}
	agreedBefore := agreed()
	apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+choices.Id+"/blocks/d1/keep", map[string]any{"text_sha256": first.sum}, "alice"),
		http.StatusConflict, "DECISION_CHANGED")
	if after := agreed(); agreedBefore == "none" || after != agreedBefore {
		t.Errorf("the refused Keep wrote: d1 has the agreements %s, and had %s", after, agreedBefore)
	}

	replaced := testserver.RequireEntry(t, testserver.ReadEntries(t, handler, issue.Key), "the replaced decision", refs.BlockNodeKind+":"+choices.Address("d2"))
	if !replaced.Replaced || replaced.WaitingReview || strings.Contains(apitest.AsJSON(t, replaced), d1) {
		t.Errorf("the replaced decision reads %s, want it replaced, waiting for no review, and naming no decision beside it", apitest.AsJSON(t, replaced))
	}

	approvedIssue := apitest.CreateSpecIssue(t, handler, "CORE", "An approved spec.\n\n"+
		":::ask{#s1 urgency=\"med\" multiple=\"false\"}\nWhich store holds the queue?\n\n- Postgres: The one we run\n- Redis: The faster one\n:::\n")
	apitest.SettleIssue(t, documents, approvedIssue.Key)
	storeAsk := apitest.BlockAskID(t, handler, approvedIssue.Key, "s1")
	apitest.AnswerDecisionBlock(t, handler, storeAsk, "bob", []string{"Postgres"}, "", nil)
	spec := apitest.ReadDecisionDocument(t, database, approvedIssue.Key, "spec")
	approval := apitest.ReviewDocument(t, handler, spec.Id, "alice", "approved", "")
	insert, err := json.Marshal([]map[string]string{{
		"op": "insert", "into": "block:s1",
		"markdown": ":::reading{#g5}\nThe agent reads the answer as Postgres for every queue.\n:::\n",
	}})
	if err != nil {
		t.Fatalf("encode the insert: %v", err)
	}
	served := httptest.NewServer(handler)
	testcleanup.Add(t, served.Close)
	edited := apitest.RunDispatchCLI(t, served.URL, "doc-edit", "--issue", approvedIssue.Key, "--ops-json", string(insert))
	storeAskRef := "dispatch://" + approvedIssue.Key + "/ask/" + storeAsk
	if written := fmt.Sprintf("Applied 1 ops (version %d)", approval.Version+1); edited.Code != 0 || !strings.Contains(edited.Stdout, written) {
		t.Fatalf("dispatch doc-edit of a reading into the answered ask %s, block s1: %s\nwant it taken, printing %q", storeAskRef, edited, written)
	}
	t.Logf("dispatch doc-edit, run as this tree's CLI with the agent's bearer, printed:\n%s", edited.Stdout)
	apitest.SettleIssue(t, documents, approvedIssue.Key)
	g5 := spec.Address("g5")
	underAsk := testserver.RequireEntry(t, testserver.ReadEntries(t, handler, approvedIssue.Key), "the answered ask of the approved spec", graphstore.KindAsk+":"+storeAsk)
	if held, want := entryReadings(underAsk), []string{g5 + "<-" + graphstore.KindSession + ":" + apitest.DecidingSession}; !slices.Equal(held, want) {
		t.Errorf("the answered ask %s answers the readings %v after the CLI's insert, want %v, by the agent", storeAskRef, held, want)
	}
	if got := apitest.ReadApproval(t, handler, spec.Id).Approval; got == nil || got.State != "approved" || got.Version == nil ||
		*got.Version != got.LatestVersion || got.LatestVersion != approval.Version+1 {
		t.Errorf("GET /api/v2/artifacts/%s answers the approval %s after the CLI's insert, want it approved at version %d, the latest, carried from alice's approval of version %d",
			spec.Id, apitest.AsJSON(t, got), approval.Version+1, approval.Version)
	}
}

func TestADecisionsReadingsComeInTheOrderTheyWereMadeEachWithItsTime(t *testing.T) {
	t.Parallel()
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["timezone"] = "Asia/Kathmandu"
	})
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		Store: database, Settle: time.Hour, DocsTestOptions: apitest.DocsTestOptions{LeavesOwedSettlements: true},
	})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
	const (
		madeFirst = ":::reading{#g2}\nThe agent reads it as REST for every service.\n:::\n"
		madeLater = ":::reading{#g3}\nThe agent reads it as REST for public services.\n:::\n\n" +
			":::reading{#g1}\nThe agent reads it as REST until a client streams.\n:::\n\n" +
			":::reading{#g4}\nThe agent reads it as REST for new services.\n:::\n\n" +
			":::reading{#g5}\nThe agent withdraws this reading.\n:::\n"
	)
	decision := func(readings string) string {
		return "::::decision{#d1}\nWe ship REST first.\n\n" + readings + "::::\n"
	}
	apitest.AgentUploadAs(t, handler, issue.Key, "choices.md", decision(madeFirst), nil)
	choices := apitest.ReadDecisionDocument(t, database, issue.Key, "choices-md")
	d1, first := choices.Address("d1"), choices.Address("g2")
	firstAt := time.Date(1910, time.January, 2, 23, 45, 12, 345678000, time.UTC)
	nextAt := firstAt.Add(time.Microsecond)
	lastAt := nextAt.Add(time.Microsecond)
	stamp := func(address, state string, at time.Time) string {
		return address + " " + state + " at " + at.Format(time.RFC3339Nano)
	}
	place := func(address, state string, at time.Time) {
		t.Helper()
		updated, err := database.Pool.Exec(t.Context(),
			`update graph_nodes set made_at = $3, state = $4 where kind = $1 and id = $2`,
			refs.BlockNodeKind, address, at, state)
		if err != nil || updated.RowsAffected() != 1 {
			t.Fatalf("set the time and state of %s: %d rows, %v", address, updated.RowsAffected(), err)
		}
	}
	place(first, graphstore.StateLive, firstAt)
	apitest.AgentUploadAs(t, handler, issue.Key, "choices.md", decision(madeFirst+"\n"+madeLater), nil)
	var kept time.Time
	if err := database.Pool.QueryRow(t.Context(), `select made_at from graph_nodes where kind = $1 and id = $2`,
		refs.BlockNodeKind, first).Scan(&kept); err != nil || !kept.Equal(firstAt) {
		t.Fatalf("after re-upload, %s was made at %s, want %s: %v", first, kept, firstAt, err)
	}
	var want []string
	for _, reading := range []struct {
		block, state string
		at           time.Time
	}{
		{"g2", graphstore.StateLive, firstAt},
		{"g1", graphstore.StateProposed, nextAt},
		{"g3", graphstore.StateSettled, nextAt},
		{"g4", graphstore.StateOvertaken, lastAt},
		{"g5", graphstore.StateGone, firstAt},
	} {
		address := choices.Address(reading.block)
		if address != first {
			place(address, reading.state, reading.at)
		}
		if reading.state != graphstore.StateGone {
			want = append(want, stamp(address, reading.state, reading.at))
		}
	}

	documents := deps.Docs.(*docs.Service)
	apitest.UploadAs(t, handler, issue.Key, "asks.md", ":::"+readingA1+":::\n", "alice")
	apitest.SettleIssue(t, documents, issue.Key)
	ask := apitest.BlockAskID(t, handler, issue.Key, "a1")
	apitest.AnswerDecisionBlock(t, handler, ask, "bob", []string{"REST"}, "", nil)
	apitest.AgentUploadAs(t, handler, issue.Key, "asks.md",
		"::::"+readingA1+"\n:::reading{#g6}\nThe agent reads the answer as REST for every service.\n:::\n::::\n", nil)
	askReading := apitest.ReadDecisionDocument(t, database, issue.Key, "asks-md").Address("g6")
	place(askReading, graphstore.StateLive, nextAt)
	wantAsk := []string{stamp(askReading, graphstore.StateLive, nextAt)}
	for _, target := range []string{"/api/v1/issues/" + issue.Key + "/decisions", "/api/v2/issues/" + issue.Key + "/decisions?include=entries"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		answer := apitest.DecodeBody[struct {
			Entries []nodes.DecisionEntryForTest `json:"entries"`
		}](t, response)
		for _, wantEntry := range []struct {
			node     string
			readings []string
		}{
			{refs.BlockNodeKind + ":" + d1, want},
			{graphstore.KindAsk + ":" + ask, wantAsk},
		} {
			entry := testserver.RequireEntry(t, answer.Entries, "the decision GET "+target+" answers", wantEntry.node)
			held := make([]string, 0, len(entry.Readings))
			for _, reading := range entry.Readings {
				if reading.CreatedAt.Location() != time.UTC {
					t.Errorf("GET %s answers the time of %s in %s, want UTC", target, reading.Node.ID, reading.CreatedAt.Location())
				}
				held = append(held, stamp(reading.Node.ID, reading.State, reading.CreatedAt))
			}
			if !slices.Equal(held, wantEntry.readings) {
				t.Errorf("GET %s answers the readings of %s as %v, want %v", target, wantEntry.node, held, wantEntry.readings)
			}
		}
	}
}

func TestAReadingsTextAndTreeHoldOnlyItsOwnWords(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
	const (
		fridayWords = "The agent reads it as **Friday**.\n\nIt ships that day."
		mondayWords = "The agent reads it as *Monday* in the list item."
	)
	apitest.AgentUploadAs(t, handler, issue.Key, "choices.md",
		"::::decision{#d1}\nWe ship on Friday.\n\n:::reading{#g1}\n"+fridayWords+"\n:::\n::::\n\n"+
			"- ::::decision{#d2}\n  We ship on Monday.\n\n  :::reading{#g2}\n  "+mondayWords+"\n  :::\n  ::::\n", nil)
	choices := apitest.ReadDecisionDocument(t, database, issue.Key, "choices-md")
	for _, want := range []struct {
		decision, words string
		tree            []string
	}{
		{"d1", fridayWords, []string{"paragraph: The agent reads it as <strong>Friday</strong>.", "paragraph: It ships that day."}},
		{"d2", mondayWords, []string{"paragraph: The agent reads it as <emphasis>Monday</emphasis> in the list item."}},
	} {
		node := refs.BlockNodeKind + ":" + choices.Address(want.decision)
		for _, target := range []string{"/api/v1/issues/" + issue.Key + "/decisions", "/api/v2/issues/" + issue.Key + "/decisions?include=entries"} {
			for _, trees := range []bool{false, true} {
				answer := apitest.DecodeBody[struct {
					Entries []nodes.DecisionEntryForTest `json:"entries"`
				}](t, apitest.TreesRequest(t, handler, target, trees))
				what := fmt.Sprintf("GET %s (trees=%t) answers the reading of %s", target, trees, want.decision)
				entry := testserver.RequireEntry(t, answer.Entries, what, node)
				if len(entry.Readings) != 1 || entry.Readings[0].Text == nil {
					t.Fatalf("%s as %s, want one reading with its text", what, apitest.AsJSON(t, entry.Readings))
				}
				reading := entry.Readings[0]
				if *reading.Text != want.words {
					t.Errorf("%s with the text %q, want only its own words %q", what, *reading.Text, want.words)
				}
				switch {
				case !trees && len(reading.TextTree) != 0:
					t.Errorf("%s with the text_tree %s, want none for a caller that sent no Dispatch-Trees", what, reading.TextTree)
				case trees && len(reading.TextTree) == 0:
					t.Errorf("%s with no text_tree, want the tree of its own words", what)
				case trees:
					if got := readingTreeBlocks(t, json.RawMessage(reading.TextTree)); !slices.Equal(got, want.tree) {
						t.Errorf("%s with a text_tree whose blocks read %q, want %q: its own words with their marks, and no fence", what, got, want.tree)
					}
				}
			}
		}
	}
}

func readingTreeBlocks(t *testing.T, tree json.RawMessage) []string {
	t.Helper()
	var root apitest.SnippetNode
	if err := json.Unmarshal(tree, &root); err != nil {
		t.Fatalf("decode the text_tree %s: %v", tree, err)
	}
	blocks := make([]string, 0, len(root.Content))
	for _, block := range root.Content {
		var written strings.Builder
		var walk func(node apitest.SnippetNode)
		walk = func(node apitest.SnippetNode) {
			words := node.Text
			for _, mark := range node.Marks {
				words = "<" + mark.Type + ">" + words + "</" + mark.Type + ">"
			}
			written.WriteString(words)
			for _, child := range node.Content {
				walk(child)
			}
		}
		walk(block)
		blocks = append(blocks, block.Type+": "+written.String())
	}
	return blocks
}

func TestADecisionInAQuoteOrAListItemIsAnEntryOfTheDecisionsRead(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
	apitest.AgentUploadAs(t, handler, issue.Key, "choices.md",
		"::::decision{#d1}\nWe ship on Friday.\n\n:::reading{#g1}\nThe agent reads it as Friday.\n:::\n::::\n\n"+
			"> ::::decision{#d2}\n> We ship on Monday.\n>\n> :::reading{#g2}\n> The agent reads it as Monday.\n> :::\n> ::::\n\n"+
			"- ::::decision{#d3}\n  We ship on Tuesday.\n\n  :::reading{#g3}\n  The agent reads it as Tuesday.\n  :::\n  ::::\n", nil)
	choices := apitest.ReadDecisionDocument(t, database, issue.Key, "choices-md")
	for _, target := range []string{"/api/v1/issues/" + issue.Key + "/decisions", "/api/v2/issues/" + issue.Key + "/decisions?include=entries"} {
		answer := apitest.DecodeBody[struct {
			Entries []nodes.DecisionEntryForTest `json:"entries"`
		}](t, apitest.TreesRequest(t, handler, target, false))
		for _, want := range []struct{ decision, where, day string }{
			{"d1", "at the document's level", "Friday"},
			{"d2", "in a quote", "Monday"},
			{"d3", "in a list item", "Tuesday"},
		} {
			what := fmt.Sprintf("GET %s answers the decision %s written %s", target, want.decision, want.where)
			entry := testserver.RequireEntry(t, answer.Entries, what, refs.BlockNodeKind+":"+choices.Address(want.decision))
			if text := ":::decision{#" + want.decision + " replaced=\"false\"}\nWe ship on " + want.day + ".\n:::\n"; entry.Text != text {
				t.Errorf("%s with the text %q, want its own words %q", what, entry.Text, text)
			}
			if words := "The agent reads it as " + want.day + "."; len(entry.Readings) != 1 || entry.Readings[0].Text == nil || *entry.Readings[0].Text != words {
				t.Errorf("%s with the readings %s, want one reading of the words %q", what, apitest.AsJSON(t, entry.Readings), words)
			}
		}
	}
}

func TestAReadingOrADecisionInADocumentReservedForItsAuthorReadsToItsAuthorAlone(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
	apitest.UploadAs(t, handler, issue.Key, "asks.md", ":::"+readingA1+":::\n", "alice")
	apitest.SettleIssue(t, documents, issue.Key)
	ask := apitest.BlockAskID(t, handler, issue.Key, "a1")
	apitest.AnswerDecisionBlock(t, handler, ask, "bob", []string{"REST"}, "", nil)
	const (
		readingWords  = "The agent reads the answer as REST in the reserved notes."
		decisionWords = "The reserved notes keep one region."
		outsider      = "kim@example.com"
	)
	apitest.UploadAs(t, handler, issue.Key, "notes.md",
		"::::"+readingA1+"\n:::reading{#g1}\n"+readingWords+"\n:::\n::::\n\n:::decision{#d7}\n"+decisionWords+"\n:::\n", "alice")
	apitest.SettleIssue(t, documents, issue.Key)
	testserver.SeedMember(t, database, deps, outsider, "restricted", "")
	notes := apitest.ReadDecisionDocument(t, database, issue.Key, "notes-md")
	askNode, decision, reading := graphstore.KindAsk+":"+ask, refs.BlockNodeKind+":"+notes.Address("d7"), notes.Address("g1")
	held := func(login string) (rows []string) {
		t.Helper()
		for _, target := range []string{"/api/v1/issues/" + issue.Key + "/decisions", "/api/v2/issues/" + issue.Key + "/decisions?include=entries"} {
			version := strings.Split(target, "/")[2]
			response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
			if body := response.Body.String(); strings.Contains(body, readingWords) || strings.Contains(body, decisionWords) {
				rows = append(rows, version+" names the words of notes.md")
			}
			if response.Code != http.StatusOK {
				t.Logf("GET %s as %s answers %d", target, login, response.Code)
				continue
			}
			for _, entry := range apitest.DecodeBody[struct {
				Entries []nodes.DecisionEntryForTest `json:"entries"`
			}](t, response).Entries {
				if key := testserver.EntryKey(entry); key == decision || key == askNode {
					rows = append(rows, version+" entry "+key)
				}
				for _, read := range entry.Readings {
					if read.Node.ID == reading {
						rows = append(rows, version+" reading "+read.Node.ID+" of "+testserver.EntryKey(entry))
					}
				}
			}
		}
		slices.Sort(rows)
		return rows
	}
	var every, askAlone []string
	for _, version := range []string{"v1", "v2"} {
		every = append(every, version+" entry "+askNode, version+" entry "+decision, version+" names the words of notes.md",
			version+" reading "+reading+" of "+askNode)
		askAlone = append(askAlone, version+" entry "+askNode)
	}
	slices.Sort(every)
	if got := held("bob"); !slices.Equal(got, every) {
		t.Fatalf("control: while notes.md is the project's, bob reads %q, want %q", got, every)
	}
	apitest.QmSetNodeVisibility(t, database, graphstore.KindArtifact, notes.RefKey, graphstore.VisibilityAuthor, `{"kind":"user","id":"alice"}`)
	if got := held("alice"); !slices.Equal(got, every) {
		t.Errorf("once notes.md is reserved for alice, its author, she reads %q, want %q", got, every)
	}
	if got := held("bob"); !slices.Equal(got, askAlone) {
		t.Errorf("once notes.md is reserved for alice, bob, another member, reads %q, want only the ask, whose own document stands: %q", got, askAlone)
	}
	if got := slices.DeleteFunc(held(outsider), func(row string) bool { return slices.Contains(askAlone, row) }); len(got) != 0 {
		t.Errorf("once notes.md is reserved for alice, %s, who may not read the project, reads %q of notes.md, want nothing", outsider, got)
	}
}

func withAskReading(t *testing.T, markdown, blockID, readingID, words string) string {
	t.Helper()
	at := strings.Index(markdown, "ask{#"+blockID+" ")
	if at < 0 {
		at = strings.Index(markdown, "ask{#"+blockID+"}")
	}
	if at < 0 {
		t.Fatalf("the document holds no ask block %s:\n%s", blockID, markdown)
	}
	start := strings.LastIndex(markdown[:at], "\n") + 1
	fence := markdown[start:at]
	lineEnd := start + strings.Index(markdown[start:], "\n")
	closing := strings.Index(markdown[lineEnd:], "\n"+fence+"\n")
	if closing < 0 {
		t.Fatalf("the ask block %s holds no closing %s:\n%s", blockID, fence, markdown)
	}
	closing += lineEnd
	opener, content := markdown[start+len(fence):lineEnd], markdown[lineEnd:closing]
	if cut := strings.Index(content, "\n\n:::reading{"); cut >= 0 {
		content = content[:cut]
	}
	block := ":::" + opener + content + "\n:::\n"
	if words != "" {
		block = "::::" + opener + content + "\n\n:::reading{#" + readingID + "}\n" + words + "\n:::\n::::\n"
	}
	return markdown[:start] + block + markdown[closing+len(fence)+2:]
}

func versionMarkdownAt(t *testing.T, database *store.Store, artifactID string, number int) string {
	t.Helper()
	var markdown string
	if err := database.Pool.QueryRow(context.Background(),
		`select markdown from artifact_versions where artifact_id = $1::uuid and number = $2`, artifactID, number).Scan(&markdown); err != nil {
		t.Fatalf("read version %d of %s: %v", number, artifactID, err)
	}
	return markdown
}

func TestAnAnsweredAsksVersionMovesWithItsOwnWordsAloneAndNotWithTheServersAttributes(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n\n:::requirement{#r1}\nThe transport is chosen once.\n:::\n")
	apitest.UploadAs(t, handler, issue.Key, "asks.md", ":::ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n\nA note.\n", "alice")
	apitest.SettleIssue(t, documents, issue.Key)
	asks := apitest.ReadDecisionDocument(t, database, issue.Key, "asks-md")
	askID := apitest.BlockAskID(t, handler, issue.Key, "a1")
	opened := apitest.RowChangedVersion(t, database, asks, "a1")
	openedAt := versionCreatedAt(t, database, asks.Id, opened)
	requireAtOpened := func(what string) {
		t.Helper()
		entry := testserver.RequireEntry(t, testserver.ReadEntries(t, handler, issue.Key), "the answered ask", graphstore.KindAsk+":"+askID)
		if entry.ChangedVersion != opened || entry.ChangedAt == nil || !entry.ChangedAt.Equal(openedAt) {
			t.Errorf("%s the answered ask reads changed_version %d at %v, want %d at %v, the version that wrote its question and its options",
				what, entry.ChangedVersion, entry.ChangedAt, opened, openedAt)
		}
	}
	apitest.AnswerDecisionBlock(t, handler, askID, "bob", []string{"REST"}, "Plain HTTP until a client streams.", nil)
	apitest.SettleIssue(t, documents, issue.Key)
	inStep := apitest.RowChangedVersion(t, database, asks, "a1")
	stored := versionMarkdownAt(t, database, asks.Id, inStep)
	if inStep <= opened || !strings.Contains(stored, `state="answered"`) {
		t.Fatalf("the answer left a1's row at version %d, holding\n%s\nwant a version past %d whose ask block holds the answer's state", inStep, stored, opened)
	}
	opener := apitest.AskDirective(t, stored, "a1")
	withWords := strings.TrimSuffix(opener, "}") + ` selected="[&#x22;REST&#x22;]" answer="Plain HTTP until a client streams."}`
	apitest.SeedExec(t, database, "version "+strconv.Itoa(inStep)+" holding the answer's words, as an earlier release stored it",
		`update artifact_versions set markdown = $3 where artifact_id = $1::uuid and number = $2`, asks.Id, inStep, strings.Replace(stored, opener, withWords, 1))
	var text string
	if err := database.Pool.QueryRow(context.Background(), `
		update document_block_texts set kept_text = replace(kept_text, $3, $4)
		where artifact_id = $1::uuid and block_id = 'a1' and version = $2 returning kept_text
	`, asks.Id, inStep, opener, withWords).Scan(&text); err != nil || !strings.Contains(text, withWords) {
		t.Fatalf("store a1's text at version %d with the answer's words: %v: %s", inStep, err, text)
	}
	apitest.SeedExec(t, database, "the sum of that text",
		`update document_blocks set text_sha256 = $2 where artifact_id = $1::uuid and block_id = 'a1'`, asks.Id, refs.BlockTextSum(text))
	requireAtOpened("with the answer's words in its block,")
	testserver.EditIssueDocumentAs(t, handler, issue.Key, "asks-md", "alice", []map[string]any{{"op": "replace", "find": "A note.", "with": "A note, edited."}})
	apitest.SettleIssue(t, documents, issue.Key)
	withoutWords := apitest.RowChangedVersion(t, database, asks, "a1")
	if stored := versionMarkdownAt(t, database, asks.Id, withoutWords); withoutWords <= inStep || strings.Contains(stored, `selected="`) ||
		strings.Contains(stored, ` answer="`) || !strings.Contains(stored, `state="answered" answered_by="bob" answered_at="`) {
		t.Fatalf("the next write left a1's row at version %d, holding\n%s\nwant a version past %d whose ask block holds the answer's state, answerer and time and none of its words", withoutWords, stored, inStep)
	}
	requireAtOpened("after the next write took them out,")
	pointed := strings.Replace(versionMarkdownAt(t, database, asks.Id, withoutWords), `:::ask{#a1 `, `:::ask{#a1 shaped="dispatch://`+issue.Key+`/spec#b-r1" `, 1)
	apitest.UploadAs(t, handler, issue.Key, "asks.md", pointed, "alice")
	apitest.SettleIssue(t, documents, issue.Key)
	shaped := apitest.RowChangedVersion(t, database, asks, "a1")
	if stored := versionMarkdownAt(t, database, asks.Id, shaped); shaped <= withoutWords || !strings.Contains(stored, `shaped="dispatch://`+issue.Key+`/spec#b-r1"`) {
		t.Fatalf("the write of a shaped pointer left a1's row at version %d, holding\n%s\nwant a version past %d whose ask block holds the pointer", shaped, stored, withoutWords)
	}
	requireAtOpened("after a write that gave its block a shaped pointer,")
}

func TestADecisionsWordsAndVersionAreReadPastWhereTheBlockIndexStands(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
	const before, after = "The lag decides one way.", "The lag decides another way."
	document := func(items int, words, reading string) string {
		var body strings.Builder
		for range items {
			body.WriteString("- x\n")
		}
		if reading == "" {
			body.WriteString("\n:::decision{#d1}\n" + words + "\n:::\n")
		} else {
			body.WriteString("\n::::decision{#d1}\n" + words + "\n\n:::reading{#g1}\n" + reading + "\n:::\n::::\n")
		}
		return body.String()
	}
	read := func(what string, doc apitest.DecisionDocument, words string, version int) {
		t.Helper()
		entry := testserver.RequireEntry(t, testserver.ReadEntries(t, handler, issue.Key), what, refs.BlockNodeKind+":"+doc.Address("d1"))
		if want := versionCreatedAt(t, database, doc.Id, version); !strings.Contains(entry.Text, words) ||
			entry.ChangedVersion != version || entry.ChangedAt == nil || !entry.ChangedAt.Equal(want) {
			t.Errorf("%s: the decision reads %q at changed_version %d at %v, want its words %q, changed in version %d at %v",
				what, entry.Text, entry.ChangedVersion, entry.ChangedAt, words, version, want)
		}
	}

	apitest.AgentUploadAs(t, handler, issue.Key, "lag.md", document(apitest.ItemsUnderTheBlockBound-8, before, ""), nil)
	lag := apitest.ReadDecisionDocument(t, database, issue.Key, "lag-md")
	if indexed := apitest.BlockIndexVersion(t, database, lag.Id); indexed == nil || *indexed != 1 {
		t.Fatalf("the first version of lag.md is indexed at %v, want 1, by its own write", indexed)
	}
	apitest.AgentUploadAs(t, handler, issue.Key, "lag.md", document(apitest.ItemsOverTheBlockBound, after, ""), nil)
	if indexed := apitest.BlockIndexVersion(t, database, lag.Id); indexed != nil {
		t.Fatalf("the second version of lag.md left its blocks indexed at %d, want them owed", *indexed)
	}
	read("a document owed its index since its first version", lag, after, 2)
	apitest.AgentUploadAs(t, handler, issue.Key, "lag.md", document(apitest.ItemsOverTheBlockBound, after, "The agent reads it the other way."), nil)
	read("a reading written in an owed version", lag, after, 2)
	if _, err := deps.Docs.(*docs.Service).ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil); err != nil {
		t.Fatalf("one pass of the block-index reconciliation: %v", err)
	}
	apitest.RequireIndexedAt(t, database, lag.Id, 3)
	if row := apitest.RowChangedVersion(t, database, lag, "d1"); row != 3 {
		t.Fatalf("the pass recorded d1's text as changed in version %d, want 3, where the reading made it differ from version 2", row)
	}
	read("a pass that indexed versions 2 and 3 at once", lag, after, 2)

	apitest.AgentUploadAs(t, handler, issue.Key, "heavy.md", document(apitest.ItemsOverTheBlockBound, before, ""), nil)
	apitest.AgentUploadAs(t, handler, issue.Key, "heavy.md", document(apitest.ItemsOverTheBlockBound, after, ""), nil)
	heavy := apitest.ReadDecisionDocument(t, database, issue.Key, "heavy-md")
	if indexed := apitest.BlockIndexVersion(t, database, heavy.Id); indexed != nil {
		t.Fatalf("heavy.md is indexed at %d, want it owed since its first version", *indexed)
	}
	read("a document no pass ever indexed", heavy, after, 2)
}

func TestAnAnsweredAskWhoseBlockLeftItsDocumentNamesNoDocument(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
	apitest.UploadAs(t, handler, issue.Key, "asks.md", ":::ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n\nOther.\n", "alice")
	apitest.SettleIssue(t, documents, issue.Key)
	askID := apitest.BlockAskID(t, handler, issue.Key, "a1")
	apitest.AnswerDecisionBlock(t, handler, askID, "bob", []string{"REST"}, "Plain HTTP until a client streams.", nil)
	asks := apitest.ReadDecisionDocument(t, database, issue.Key, "asks-md")
	if held := testserver.RequireEntry(t, testserver.ReadEntries(t, handler, issue.Key), "the answered ask", graphstore.KindAsk+":"+askID); held.Document == nil ||
		held.Document.Block != asks.Address("a1") {
		t.Fatalf("the answered ask names the place %s while its block stands, want %s", apitest.AsJSON(t, held.Document), asks.Address("a1"))
	}
	apitest.UploadAs(t, handler, issue.Key, "asks.md", "Other.\n", "alice")
	apitest.SettleIssue(t, documents, issue.Key)
	var rowDocument *string
	if err := database.Pool.QueryRow(context.Background(), `select block_artifact_id::text from asks where id = $1::uuid`, askID).Scan(&rowDocument); err != nil ||
		rowDocument == nil || *rowDocument != asks.Id {
		t.Fatalf("the ask's row names the document %v (%v), want asks.md, %s, whose block it left", rowDocument, err, asks.Id)
	}
	left := testserver.RequireEntry(t, testserver.ReadEntries(t, handler, issue.Key), "the answered ask", graphstore.KindAsk+":"+askID)
	if left.Document != nil || left.AnswerState == nil || *left.AnswerState != "answered" {
		t.Errorf("the answered ask whose block left asks.md reads %s, want it answered and naming no document", apitest.AsJSON(t, left))
	}
}

func TestAnAnsweredAskWhoseBlockIdABlockOfAnotherTypeTookNamesNoDocument(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
	apitest.UploadAs(t, handler, issue.Key, "asks.md", ":::ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n\nOther.\n", "alice")
	apitest.SettleIssue(t, documents, issue.Key)
	askID := apitest.BlockAskID(t, handler, issue.Key, "a1")
	apitest.AnswerDecisionBlock(t, handler, askID, "bob", []string{"REST"}, "Plain HTTP until a client streams.", nil)
	asks := apitest.ReadDecisionDocument(t, database, issue.Key, "asks-md")
	apitest.UploadAs(t, handler, issue.Key, "asks.md", ":::callout{#a1 kind=\"note\" title=\"\"}\nThe transport is plain HTTP.\n:::\n\nOther.\n", "alice")
	apitest.SettleIssue(t, documents, issue.Key)
	var rowDocument, rowBlock *string
	if err := database.Pool.QueryRow(context.Background(), `select block_artifact_id::text, block_id from asks where id = $1::uuid`, askID).Scan(&rowDocument, &rowBlock); err != nil ||
		rowDocument == nil || *rowDocument != asks.Id || rowBlock == nil || *rowBlock != "a1" {
		t.Fatalf("the ask's row names the document %v and the block %v (%v), want asks.md, %s, and a1, the id the callout took", rowDocument, rowBlock, err, asks.Id)
	}
	left := testserver.RequireEntry(t, testserver.ReadEntries(t, handler, issue.Key), "the answered ask", graphstore.KindAsk+":"+askID)
	if left.Document != nil || left.AnswerState == nil || *left.AnswerState != "answered" {
		t.Errorf("the answered ask whose block id a callout of asks.md took reads %s, want it answered and naming no document: %s holds the callout, not the ask", apitest.AsJSON(t, left), asks.Address("a1"))
	}
}

func TestTheTextADocumentReadPrintsHoldsNoServerOwnedAskAttributeAndUploadsBackUnchanged(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
	apitest.UploadAs(t, handler, issue.Key, "asks.md", ":::ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n\nOther.\n", "alice")
	apitest.SettleIssue(t, documents, issue.Key)
	askID := apitest.BlockAskID(t, handler, issue.Key, "a1")
	apitest.AnswerDecisionBlock(t, handler, askID, "bob", []string{"REST"}, "Plain HTTP until a client streams.", nil)
	apitest.SettleIssue(t, documents, issue.Key)
	artifactID := apitest.ReadDecisionDocument(t, database, issue.Key, "asks-md").Id
	response := apitest.TextRead(t, handler, "/api/v2/artifacts/"+artifactID+"?include=text", true)
	if response.Code != http.StatusOK {
		t.Fatalf("read the text of asks.md: status=%d body=%s", response.Code, response.Body.String())
	}
	var read struct {
		Markdown string `json:"markdown"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the text of asks.md: %v: %s", err, response.Body.String())
	}
	for _, attribute := range []string{"state", "answered_by", "answered_at", "selected", "answer", "invalid", "copied_from", "copied_from_document"} {
		if strings.Contains(read.Markdown, " "+attribute+"=\"") {
			t.Errorf("the text a document read prints holds the server-owned ask attribute %s, which the store no longer writes and an upload takes off:\n%s", attribute, read.Markdown)
		}
	}
	stored := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/markdown-round-trips", map[string]any{"markdown": read.Markdown}, "alice")
	var roundTrip struct {
		Markdown string `json:"markdown"`
	}
	if stored.Code != http.StatusOK || json.Unmarshal(stored.Body.Bytes(), &roundTrip) != nil {
		t.Fatalf("the round trip of the read text: status=%d body=%s", stored.Code, stored.Body.String())
	}
	if strings.TrimSuffix(roundTrip.Markdown, "\n") != strings.TrimSuffix(read.Markdown, "\n") {
		t.Errorf("the store writes the text a document read prints under another spelling, so dispatch artifact refuses it:\nread:\n%s\nstored:\n%s", read.Markdown, roundTrip.Markdown)
	}
	apitest.AgentUploadAs(t, handler, issue.Key, "asks.md", read.Markdown, nil)
}

func TestTheTextOfADocumentWithNoAskBlockAnswersNoAsksMember(t *testing.T) {
	t.Parallel()
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec with no ask block.\n")
	apitest.SettleIssue(t, documents, issue.Key)
	members := func(what, path string) map[string]json.RawMessage {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: GET %s: status=%d body=%s", what, path, response.Code, response.Body.String())
		}
		var body map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: decode GET %s: %v: %s", what, path, err, response.Body.String())
		}
		return body
	}
	for _, path := range []string{
		"/api/v1/artifacts/" + issue.PrimaryArtifactID + "/text",
		"/api/v1/artifacts/" + issue.PrimaryArtifactID + "/text?blocks=true",
		"/api/v1/issues/" + issue.Key + "/artifacts/spec/text",
	} {
		if asks, held := members("the spec with no ask block", path)["asks"]; held {
			t.Errorf("GET %s answers the member \"asks\":%s for a document with no ask block, want no asks member, as the release before answered", path, asks)
		}
	}
	apitest.UploadAs(t, handler, issue.Key, "asks.md", ":::ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n", "alice")
	apitest.SettleIssue(t, documents, issue.Key)
	if _, held := members("asks.md", "/api/v1/issues/"+issue.Key+"/artifacts/asks-md/text")["asks"]; !held {
		t.Errorf("the text of asks.md, which holds the ask block a1, answers no asks member, want one")
	}
}

func TestADecisionADeferredVersionRemovesIsGoneBeforeTheBlockIndexRuns(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
	big := func(blocks string) string {
		var body strings.Builder
		for range apitest.ItemsOverTheBlockBound {
			body.WriteString("- x\n")
		}
		return body.String() + "\n" + blocks
	}
	apitest.AgentUploadAs(t, handler, issue.Key, "big.md", big("::::decision{#d1}\nKeep one.\n\n:::reading{#g1}\nThe agent reads it.\n:::\n::::\n\n"+
		":::decision{#d2}\nDrop one.\n:::\n"), nil)
	doc := apitest.ReadDecisionDocument(t, database, issue.Key, "big-md")
	d1, d2, g1 := refs.BlockNodeKind+":"+doc.Address("d1"), refs.BlockNodeKind+":"+doc.Address("d2"), doc.Address("g1")
	entries := testserver.ReadEntries(t, handler, issue.Key)
	if first := testserver.RequireEntry(t, entries, "the first decision", d1); !slices.Equal(entryReadings(first), []string{g1 + "<-" + graphstore.KindSession + ":" + apitest.DecidingSession}) {
		t.Fatalf("the first decision answers the readings %v, want g1", entryReadings(first))
	}
	testserver.RequireEntry(t, entries, "the second decision", d2)
	requireState := func(what, address, want string) {
		t.Helper()
		node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, refs.BlockNodeKind, address)
		if err != nil || !held || node.State != want {
			t.Errorf("%s: the node %s is held %t in the state %q (%v), want %s", what, address, held, node.State, err, want)
		}
	}
	notListed := func(what, node string) {
		t.Helper()
		if entry, listed := testserver.EntriesByNode(testserver.ReadEntries(t, handler, issue.Key))[node]; listed {
			t.Errorf("%s: the Decisions read still lists %s", what, apitest.AsJSON(t, entry))
		}
	}

	apitest.AgentUploadAs(t, handler, issue.Key, "big.md", big(":::decision{#d1}\nKeep one.\n:::\n"), nil)
	if indexed := apitest.BlockIndexVersion(t, database, doc.Id); indexed != nil {
		t.Fatalf("big.md is indexed at %d, want it owed: no block index runs past the bound", *indexed)
	}
	requireState("the version that removed d2", doc.Address("d2"), graphstore.StateGone)
	requireState("the version that removed g1", g1, graphstore.StateGone)
	requireState("the version that kept d1", doc.Address("d1"), graphstore.StateLive)
	notListed("the version that removed d2", d2)
	if kept := testserver.RequireEntry(t, testserver.ReadEntries(t, handler, issue.Key), "the kept decision", d1); len(kept.Readings) != 0 {
		t.Errorf("the kept decision answers the readings %v after the version that removed g1, want none", entryReadings(kept))
	}

	apitest.AgentUploadAs(t, handler, issue.Key, "big.md", big("A paragraph and no decision.\n"), nil)
	if indexed := apitest.BlockIndexVersion(t, database, doc.Id); indexed != nil {
		t.Fatalf("big.md is indexed at %d, want it owed", *indexed)
	}
	requireState("the version that holds no typed block", doc.Address("d1"), graphstore.StateGone)
	notListed("the version that holds no typed block", d1)
}

func newStaleFixture(t *testing.T, words string) *testserver.StaleFixture {
	t.Helper()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	fixture := &testserver.StaleFixture{T: t, Handler: handler}
	fixture.Issue = apitest.CreateSpecIssue(t, handler, "CORE", ":::requirement{#r1}\nOne.\n:::\n\n:::requirement{#r2}\nTwo.\n:::\n")
	fixture.Spec = apitest.ReadDecisionDocument(t, database, fixture.Issue.Key, "spec")
	fixture.Say(words)
	fixture.Node = apitest.ReadDecisionDocument(t, database, fixture.Issue.Key, "choices-md").Address("d1")
	return fixture
}

func TestSpecMarksReadSkipsDecisionsThatDoNotShapeSpec(t *testing.T) {
	t.Parallel()
	fixture := newStaleFixture(t, "Use REST.")
	apitest.AgentUploadAs(t, fixture.Handler, fixture.Issue.Key, "other.md",
		":::decision{#other}\nAn unrelated decision.\n:::\n", nil)
	fixture.Reword("A changed requirement.")
	fixture.Say("Use gRPC.")
	fixture.RequireStale("control: the full read finds the stale mark", true)
	path := "/api/v1/issues/" + fixture.Issue.Key + "/decisions"
	full := apitest.DispatchRequest(t, fixture.Handler, http.MethodGet, path, nil, "alice")
	if full.Code != http.StatusOK || len(apitest.DecodeBody[nodes.IssueDecisionsForTest](t, full).Entries) != 2 {
		t.Fatalf("control: expected both decisions: %d %s", full.Code, full.Body)
	}
	narrow := apitest.DispatchRequest(t, fixture.Handler, http.MethodGet, path+"?view=spec-marks", nil, "alice")
	if narrow.Code != http.StatusOK {
		t.Fatalf("read the Spec marks: %d %s", narrow.Code, narrow.Body)
	}
	view := apitest.DecodeBody[nodes.IssueDecisionsForTest](t, narrow)
	if len(view.Entries) != 1 || len(view.Decisions) != 0 || len(view.OpenQuestions) != 0 ||
		narrow.Body.Len() >= full.Body.Len() {
		t.Fatalf("Spec needs only the decision that shaped it, not duplicate Decisions or questions; got %d entries, %d decisions, %d questions, %d bytes vs %d",
			len(view.Entries), len(view.Decisions), len(view.OpenQuestions), narrow.Body.Len(), full.Body.Len())
	}
	if link := testserver.ShapedLink(t, view.Entries[0], fixture.Spec.Address("r1")); !link.Stale {
		t.Fatalf("Spec lost the stale indication: %+v", link)
	}
	requireV2ReadsTheSameDecisions(t, fixture.Handler, fixture.Issue.Key)
	for _, query := range []string{"view=all", "view=spec-marks&view=spec-marks", "include=answers"} {
		refused := apitest.DispatchRequest(t, fixture.Handler, http.MethodGet, "/api/v2/issues/"+fixture.Issue.Key+"/decisions?"+query, nil, "alice")
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
			t.Errorf("a read with %s: status=%d body=%s, want 400 INVALID_QUERY", query, refused.Code, refused.Body.String())
		}
	}
}

func TestSpecMarksReadKeepsAllLinksOnASharedDecision(t *testing.T) {
	t.Parallel()
	fixture := newStaleFixture(t, "Use REST.")
	key := fixture.Issue.Key
	apitest.AgentUploadAs(t, fixture.Handler, key, "notes.md",
		":::requirement{#outside}\nAnother document's statement.\n:::\n", nil)
	apitest.AgentUploadAs(t, fixture.Handler, key, "shared.md",
		":::decision{#both shaped=\"dispatch://"+key+"/spec#b-r1 dispatch://"+key+"/artifact/notes-md#b-outside\"}\nA choice for both documents.\n:::\n", nil)
	node := refs.BlockNodeKind + ":" + key + "/shared-md#both"
	full := testserver.RequireEntry(t, testserver.ReadEntries(t, fixture.Handler, key), "the two-document decision", node)
	want := []string{key + "/notes-md#outside", fixture.Spec.Address("r1")}
	if !slices.Equal(testserver.ShapedTargets(full), want) {
		t.Fatalf("control: the full decision must have both links: got %v want %v", testserver.ShapedTargets(full), want)
	}
	response := apitest.DispatchRequest(t, fixture.Handler, http.MethodGet, "/api/v1/issues/"+key+"/decisions?view=spec-marks", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the Spec marks: %d %s", response.Code, response.Body)
	}
	scoped := testserver.RequireEntry(t, apitest.DecodeBody[nodes.IssueDecisionsForTest](t, response).Entries, "the shared decision on Spec", node)
	if !reflect.DeepEqual(scoped.Shaped, full.Shaped) {
		t.Fatalf("the shared decision lost links in the Spec response: got %v want %v", testserver.ShapedTargets(scoped), want)
	}
	requireV2ReadsTheSameDecisions(t, fixture.Handler, key)
}

func TestALinkOfADecisionWhoseWordsChangedAndChangedBackIsNotStale(t *testing.T) {
	t.Parallel()
	fixture := newStaleFixture(t, "REST for every service.")
	fixture.RequireStale("the words as they were tied", false)
	fixture.Say("gRPC for every service.")
	fixture.RequireStale("after the words changed, and the requirement did not", true)
	fixture.Say("REST for every service.")
	fixture.RequireStale("after the words changed back to those it was tied at", false)
	fixture.Say("GraphQL for every service.")
	fixture.RequireStale("after the words changed to others", true)
}

func TestALinkOfADecisionWhoseWordsReturnToThoseTheRequirementChangedBesideIsNotStale(t *testing.T) {
	t.Parallel()
	fixture := newStaleFixture(t, "REST for every service.")
	fixture.Say("gRPC for every service.")
	fixture.RequireStale("after the words changed", true)
	fixture.Reword("One, rewritten.")
	fixture.RequireStale("after the requirement changed beside the new words", false)
	fixture.Say("GraphQL for every service.")
	fixture.RequireStale("after the words changed again, which the requirement has not answered", true)
	fixture.Say("gRPC for every service.")
	fixture.RequireStale("after the words changed back to those the requirement changed beside", false)
}
