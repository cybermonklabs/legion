//go:build testhooks

package asks_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func askOptionText(option model.AskOption) model.AskOption {
	option.ID = ""
	return option
}

func TestEditedBlockAskSurvivesTheNextDocumentSettlement(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockAskHandler(t)
	issue, askID := apitest.SeedBlockAsk(t, handler, "Block ask edit", "decision", apitest.TransportAsk, "Which transport?")

	edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+askID, map[string]any{
		"question": "Which transport ships first?",
		"options":  []map[string]string{{"label": "REST", "description": "Ship now"}, {"label": "gRPC", "description": "Later"}},
		"multiple": true,
		"urgency":  "blocking",
		"actor":    apitest.SessionActor(),
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("edit block ask: status=%d body=%s", edited.Code, edited.Body.String())
	}

	apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-edit")

	ask := testserver.ReadBlockAsk(t, handler, askID)
	if ask.Question != "Which transport ships first?" || !ask.Multiple || ask.Urgency != "blocking" {
		t.Fatalf("settlement reverted the edited ask: question=%q multiple=%v urgency=%q", ask.Question, ask.Multiple, ask.Urgency)
	}
	if len(ask.Options) != 2 || ask.Options[0].Description != "Ship now" || ask.Options[1].Description != "Later" {
		t.Fatalf("settlement reverted the edited options: %#v", ask.Options)
	}
	if ask.BlockID == nil || *ask.BlockID != "decision" {
		t.Fatalf("edit moved the ask off its block: block_id=%v", ask.BlockID)
	}
	if again := apitest.BlockAskID(t, handler, issue.Key, "decision"); again != askID {
		t.Fatalf("block decision now indexes ask %s, was %s", again, askID)
	}

	markdown := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
	for _, want := range []string{
		"Which transport ships first?", "- REST: Ship now", "- gRPC: Later",
		"#decision", `urgency="blocking"`, `multiple="true"`,
	} {
		if !strings.Contains(markdown, want) {
			t.Fatalf("document does not carry %q after the edit:\n%s", want, markdown)
		}
	}
	for _, event := range apitest.IssueAskEvents(t, handler, issue.Key) {
		if event.Type != "ask.edited" || event.Payload.ID != askID {
			continue
		}
		if event.Actor.Kind != "session" || event.Payload.Question != "Which transport ships first?" {
			t.Fatalf("ask.edited by %s %q carrying %q; only the editing session's own edit may be published",
				event.Actor.Kind, event.Actor.ID, event.Payload.Question)
		}
	}
}

func TestEditedBlockAskWritesOneVersionCreditingTheEditor(t *testing.T) {
	t.Parallel()
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: 20 * time.Millisecond})
	issue, askID := apitest.SeedBlockAsk(t, handler, "Block ask version", "decision", apitest.TransportAsk, "Which transport?")
	before := len(apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID))

	published, unsubscribe := deps.Events.Subscribe()
	defer unsubscribe()
	edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+askID, map[string]any{
		"question": "Which transport ships first?", "actor": apitest.SessionActor(),
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("edit block ask: status=%d body=%s", edited.Code, edited.Body.String())
	}
	apitest.AwaitSettledVersion(t, published, issue.PrimaryArtifactID, before+1)
	edit := apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID)[before]
	if len(edit.Authors) != 1 || edit.Authors[0].Kind != "session" || edit.Authors[0].ID != apitest.SessionActor()["id"] {
		t.Fatalf("the edit's version authors = %#v, want the editing session alone", edit.Authors)
	}

	apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-version")
	credited := 0
	for _, version := range apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID)[before:] {
		for _, author := range version.Authors {
			if author.Kind == "session" && author.ID == apitest.SessionActor()["id"] {
				credited++
				break
			}
		}
	}
	if credited != 1 {
		t.Fatalf("%d versions credit the editing session, want exactly the edit's one", credited)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnEditedBlockAskPublishesItsDocumentEventsBeforeItsOwn(t *testing.T) {
	t.Parallel()
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: 20 * time.Millisecond})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	written := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"actor": apitest.SessionActor(),
		"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": ":::ask{#decision}\nWhich transport carries it?\n:::"}},
	})
	if written.Code != http.StatusOK {
		t.Fatalf("write ask block: status=%d body=%s", written.Code, written.Body.String())
	}
	apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "decision", "Which transport carries it?")
	askID := apitest.BlockAskID(t, handler, issue.Key, "decision")
	anchored := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body":   "Say which one.",
		"anchor": map[string]any{"artifact": "spec", "quote": "transport carries"},
	}, "alice")
	if anchored.Code != http.StatusCreated {
		t.Fatalf("anchor a comment in the block: status=%d body=%s", anchored.Code, anchored.Body.String())
	}

	published, unsubscribe := deps.Events.Subscribe()
	defer unsubscribe()
	edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+askID, map[string]any{
		"question": "Which transport ships this first, and when?", "actor": apitest.SessionActor(),
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("edit the block ask: status=%d body=%s", edited.Code, edited.Body.String())
	}

	var order []model.Event
	for {
		event := testwait.Receive(t, fmt.Sprintf("the edit's ask.edited (after %d other events)", len(order)), published)
		if event.Type == "" {
			t.Fatalf("the broker's subscription closed after %d events and before the edit's ask.edited", len(order))
		}
		order = append(order, event)
		if event.Type != "ask.edited" {
			continue
		}
		if len(order) < 2 || order[len(order)-2].Type != "comment.anchor_refreshed" {
			types := make([]string, 0, len(order))
			for _, seen := range order {
				types = append(types, seen.Type)
			}
			t.Fatalf("published %v, want comment.anchor_refreshed immediately before ask.edited", types)
		}
		if refreshed := order[len(order)-2]; refreshed.ID >= event.ID {
			t.Fatalf("published the anchor refresh as event %d and ask.edited as %d, want the refresh appended first", refreshed.ID, event.ID)
		}
		return
	}
}

func TestAKeyedWriteOfAnAskNamesTheEventsOfItsDocument(t *testing.T) {
	t.Parallel()
	asSession := func(method, target string, body map[string]any) func(*testing.T, http.Handler, string) *httptest.ResponseRecorder {
		return func(t *testing.T, handler http.Handler, key string) *httptest.ResponseRecorder {
			body["actor"] = apitest.SessionActor()
			return apitest.KeyedSessionRequest(t, handler, method, target, body, key)
		}
	}
	asPerson := func(method, target string, body map[string]any) func(*testing.T, http.Handler, string) *httptest.ResponseRecorder {
		return func(t *testing.T, handler http.Handler, key string) *httptest.ResponseRecorder {
			return apitest.KeyedRequest(t, handler, method, target, body, "alice", key)
		}
	}
	type seeded struct{ issue, document, ask string }
	for _, write := range []struct {
		name, event                  string
		of                           func(seeded) func(*testing.T, http.Handler, string) *httptest.ResponseRecorder
		ofApproval, leavesTheAnchors bool
	}{
		{name: "a reword", event: "ask.edited", of: func(s seeded) func(*testing.T, http.Handler, string) *httptest.ResponseRecorder {
			return asSession(http.MethodPatch, "/api/v2/asks/"+s.ask, map[string]any{"question": "Which transport ships first?"})
		}},
		{name: "an answer", event: "ask.answered", of: func(s seeded) func(*testing.T, http.Handler, string) *httptest.ResponseRecorder {
			return asPerson(http.MethodPut, "/api/v2/asks/"+s.ask+"/state",
				map[string]any{"state": "answered", "expected_edited_at": nil, "text": "The first one."})
		}},
		{name: "a resolve", event: "ask.resolved", of: func(s seeded) func(*testing.T, http.Handler, string) *httptest.ResponseRecorder {
			return asSession(http.MethodPut, "/api/v2/asks/"+s.ask+"/state", map[string]any{"state": "resolved", "reason": "No longer needed."})
		}},
		{name: "a retraction", event: "ask.resolved", of: func(s seeded) func(*testing.T, http.Handler, string) *httptest.ResponseRecorder {
			return asSession(http.MethodPut, "/api/v2/asks/"+s.ask+"/state", map[string]any{"state": "retracted", "reason": "Asked in error."})
		}},
		{name: "a decline", event: "ask.resolved", of: func(s seeded) func(*testing.T, http.Handler, string) *httptest.ResponseRecorder {
			return asPerson(http.MethodPut, "/api/v2/asks/"+s.ask+"/state", map[string]any{"state": "declined", "reason": "Not now."})
		}},
		{name: "a new ask that quotes the document", event: "ask.opened", of: func(s seeded) func(*testing.T, http.Handler, string) *httptest.ResponseRecorder {
			return asSession(http.MethodPost, "/api/v2/issues/"+s.issue+"/asks", map[string]any{
				"kind": "question", "question": "Is this still true?", "anchor": map[string]any{"artifact": "spec", "quote": "Context"},
			})
		}},
		{name: "a request for approval", event: "ask.opened", of: func(s seeded) func(*testing.T, http.Handler, string) *httptest.ResponseRecorder {
			return asSession(http.MethodPost, "/api/v2/artifacts/"+s.document+"/approval-requests", map[string]any{})
		}, leavesTheAnchors: true},
		{name: "an approval", event: "ask.answered", of: func(s seeded) func(*testing.T, http.Handler, string) *httptest.ResponseRecorder {
			return asPerson(http.MethodPut, "/api/v2/asks/"+s.ask+"/state",
				map[string]any{"state": "answered", "expected_edited_at": nil, "selected": []string{"Approve"}})
		}, ofApproval: true, leavesTheAnchors: true},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
			issue, ask := apitest.SeedBlockAsk(t, handler, "An ask of a document", "decision", apitest.TransportAsk, "Which transport?")
			anchored := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
				"body": "Say which one.", "anchor": map[string]any{"artifact": "spec", "quote": "Which transport?"},
			}, "alice")
			if anchored.Code != http.StatusCreated {
				t.Fatalf("anchor a comment on the words of the ask: status=%d body=%s", anchored.Code, anchored.Body.String())
			}
			comment := apitest.DecodeBody[model.Comment](t, anchored).ID
			apitest.SeedExec(t, database, "an anchor that the next write of the document refreshes",
				`update comments set anchor = jsonb_set(anchor, '{quote}', '"Which"') where id = $1`, comment)
			if write.ofApproval {
				ask = apitest.RequestApproval(t, handler, issue.PrimaryArtifactID).ID
			}
			var before int64
			if err := database.Pool.QueryRow(t.Context(), `select max(id) from events`).Scan(&before); err != nil {
				t.Fatal(err)
			}

			send := write.of(seeded{issue: issue.Key, document: issue.PrimaryArtifactID, ask: ask})
			named := func(what string, answered *httptest.ResponseRecorder) []int64 {
				if answered.Code/100 != 2 {
					t.Fatalf("%s answers %d %s", what, answered.Code, answered.Body.String())
				}
				return apitest.DecodeBody[struct {
					Recipients model.WriteRecipients `json:"write_recipients"`
				}](t, answered).Recipients.EventIDs
			}
			first := named("the write", send(t, handler, "the-write"))
			rows, err := database.Pool.Query(t.Context(), `select id, type from events where id > $1 order by id`, before)
			if err != nil {
				t.Fatal(err)
			}
			var stored []int64
			var types []string
			var id int64
			var kind string
			if _, err := pgx.ForEachRow(rows, []any{&id, &kind}, func() error {
				stored, types = append(stored, id), append(types, kind)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if slices.Contains(types, "comment.anchor_refreshed") == write.leavesTheAnchors || !slices.Contains(types, write.event) {
				t.Fatalf("UNKNOWN: the write stored %v, want %s, and the refresh of the comment's anchor: %v", types, write.event, !write.leavesTheAnchors)
			}
			slices.Sort(first)
			if !slices.Equal(first, stored) {
				t.Fatalf("the answer names the events %v, want each that the write stored, %v %v", first, stored, types)
			}
			repeat := named("the repeat", send(t, handler, "the-write"))
			slices.Sort(repeat)
			if !slices.Equal(repeat, stored) {
				t.Fatalf("the repeat names the events %v, want those of the first answer, %v", repeat, stored)
			}
		})
	}
}

func TestEditBlockAskRefusesAnOptionLabelTheBlockCannotCarry(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockAskHandler(t)
	issue, askID := apitest.SeedBlockAsk(t, handler, "Block ask refusal", "decision", apitest.TransportAsk, "Which transport?")
	beforeVersions := len(apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID))
	beforeMarkdown := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)

	refused := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+askID, map[string]any{
		"options": []map[string]string{{"label": "REST: the one", "description": "Ship now"}},
		"actor":   apitest.SessionActor(),
	})
	if refused.Code != http.StatusBadRequest {
		t.Fatalf("edit with an unrepresentable option label: status=%d body=%s", refused.Code, refused.Body.String())
	}
	if body := refused.Body.String(); !strings.Contains(body, "options") {
		t.Fatalf("the refusal must name the field: %s", body)
	}

	if ask := testserver.ReadBlockAsk(t, handler, askID); ask.Question != "Which transport?" ||
		len(ask.Options) != 2 || ask.Options[0].Label != "REST" || ask.EditedAt != nil {
		t.Fatalf("the refused edit wrote the row: %#v", ask)
	}
	if got := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); got != beforeMarkdown {
		t.Fatalf("the refused edit wrote the document:\n%s", got)
	}
	if got := len(apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID)); got != beforeVersions {
		t.Fatalf("the refused edit wrote %d versions", got-beforeVersions)
	}
}

func TestAnchoringInASpecWhoseTextARendererMightRewriteWritesNoVersion(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockAskHandler(t)
	const spec = "Intro.\n\nThe path is C:\\\n\nSee [Issue [#42]](https://x.test) for details.\n\n" +
		"See [`pmdoc.Parse` [source]](https://x.test) for details.\n\n" +
		"See [**RFC** [7231]](https://x.test) for details.\n\n" +
		"As shown [[1]](https://a.test)[[2]](https://b.test).\n\n" +
		"[::1](https://x.test) is the loopback.\n\n" +
		"## ~~~ tildes\n\n" +
		"---\\\nafter a line of dashes.\n\n" +
		"- Step one\n\n  ---\n- --dry-run skips the push\n\n" +
		":::callout{#c1 kind=\"note\" title=\"T\"}\n- :::\n:::\n\n" +
		"- [x] ---\n\n" +
		"| Host | Address |\n| :--- | :--- |\n| localhost | ::1 |\n| spare | --- |\n"
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Backslash spec", spec)

	if markdown := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); markdown != spec {
		t.Fatalf("the spec reads back as %q, where it was written as %q", markdown, spec)
	}
	storeLatestVersionMarkdown(t, database, issue.PrimaryArtifactID, spec)
	before := len(apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID))

	comment := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"anchor": map[string]string{"artifact": "spec", "quote": "The path"},
		"body":   "Which drive?",
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("anchor a comment: status=%d body=%s", comment.Code, comment.Body.String())
	}
	if after := len(apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID)); after != before {
		t.Fatalf("the anchored comment wrote %d versions", after-before)
	}
}

func storeLatestVersionMarkdown(t *testing.T, database *store.Store, artifactID, markdown string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = $2
		where id = (
			select id from artifact_versions where artifact_id = $1 order by number desc limit 1
		)
	`, artifactID, markdown); err != nil {
		t.Fatalf("store version markdown: %v", err)
	}
}

func TestEditBlockAskCarriesAQuestionWhoseLineLooksLikeABlock(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockAskHandler(t)
	issue, askID := apitest.SeedBlockAsk(t, handler, "Block ask block-marker line", "decision", apitest.TransportAsk, "Which transport?")
	for index, question := range []string{
		"Which transport?\n==",
		"Which transport?\n--",
		"Which transport?\n~~~",
		"Which transport?\n<div",
		"a | b\n--- | ---",
		"Which transport?\n:--",
		"Which transport?\n-:",
		"Which transport?\\\nnext",
		"Which transport?\n\n::: not a block",
	} {
		t.Run(question, func(t *testing.T) {
			edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+askID, map[string]any{
				"question": question,
				"actor":    apitest.SessionActor(),
			})
			if edited.Code != http.StatusOK {
				t.Fatalf("edit with %q: status=%d body=%s", question, edited.Code, edited.Body.String())
			}
			apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, fmt.Sprintf("after-block-marker-line-%d", index))

			if ask := testserver.ReadBlockAsk(t, handler, askID); ask.Question != question {
				t.Fatalf("question = %q, want %q", ask.Question, question)
			}
			markdown := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
			if _, err := pmdoc.Parse(markdown); err != nil {
				t.Fatalf("the document no longer parses: %v\n%s", err, markdown)
			}
		})
	}
}

func TestEditBlockAskAcceptsWhatTheBlockCanCarry(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockAskHandler(t)
	issue, askID := apitest.SeedBlockAsk(t, handler, "Block ask normalisation", "decision", apitest.TransportAsk, "Which transport?")

	edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+askID, map[string]any{
		"question": "  Which *transport* ships `first`?\nSay which.\n\nSay why.  ",
		"options": []map[string]any{
			{"label": "REST"},
			{"label": "gRPC", "description": "  streaming: yes  "},
		},
		"actor": apitest.SessionActor(),
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("edit block ask: status=%d body=%s", edited.Code, edited.Body.String())
	}
	apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-normalise")

	ask := testserver.ReadBlockAsk(t, handler, askID)
	if ask.Question != "Which *transport* ships first?\nSay which.\n\nSay why." {
		t.Fatalf("question = %q", ask.Question)
	}
	if len(ask.Options) != 2 || ask.Options[0].Label != "REST" || ask.Options[0].Description != "" ||
		ask.Options[1].Label != "gRPC" || ask.Options[1].Description != "streaming: yes" {
		t.Fatalf("options = %#v", ask.Options)
	}
	markdown := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
	if !strings.Contains(markdown, "Which \\*transport\\* ships `first`?") {
		t.Fatalf("the question's code span must be code in the block:\n%s", markdown)
	}
	if !strings.Contains(markdown, "- REST\\n") && !strings.Contains(markdown, "- REST\n") {
		t.Fatalf("a description-less option must render as a bare label:\n%s", markdown)
	}
	if !strings.Contains(markdown, "\\\nSay which.") {
		t.Fatalf("a single newline must survive as a hard break:\n%s", markdown)
	}
}

func TestRetractedBlockAskSurvivesTheNextDocumentSettlement(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockAskHandler(t)
	issue, askID := apitest.SeedBlockAsk(t, handler, "Block ask retract", "decision", apitest.TransportAsk, "Which transport?")

	resolved := apitest.SessionRequest(t, handler, http.MethodPut, "/api/v2/asks/"+askID+"/state", map[string]any{
		"state": "retracted", "reason": "answered in the thread", "actor": apitest.SessionActor(),
	})
	if resolved.Code != http.StatusOK {
		t.Fatalf("retract block ask: status=%d body=%s", resolved.Code, resolved.Body.String())
	}
	apitest.RequireLiveText(t, handler, issue.PrimaryArtifactID, `#decision state="resolved"`)

	apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-retract")

	ask := testserver.ReadBlockAsk(t, handler, askID)
	if ask.State != "resolved" || ask.Resolution == nil || ask.Resolution.Kind != "retracted" {
		t.Fatalf("settlement reopened the retracted ask: state=%q resolution=%#v", ask.State, ask.Resolution)
	}
	for _, event := range apitest.IssueAskEvents(t, handler, issue.Key) {
		if event.Type == "block.repaired" && event.Payload.BlockID != nil && *event.Payload.BlockID == "decision" {
			t.Fatalf("settlement repaired the retracted ask's block, crediting %s %q", event.Actor.Kind, event.Actor.ID)
		}
	}
}

func TestResolveBlockAskRefusesTheSettlementReason(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockAskHandler(t)
	_, askID := apitest.SeedBlockAsk(t, handler, "Block ask spoof", "decision", apitest.TransportAsk, "Which transport?")

	refused := apitest.SessionRequest(t, handler, http.MethodPut, "/api/v2/asks/"+askID+"/state", map[string]any{
		"state": "retracted", "reason": "removed from the document in version 9", "actor": apitest.SessionActor(),
	})
	if refused.Code != http.StatusBadRequest {
		t.Fatalf("resolve with the settlement's own reason: status=%d body=%s", refused.Code, refused.Body.String())
	}
	if body := refused.Body.String(); !strings.Contains(body, "reason") {
		t.Fatalf("the refusal must name the field: %s", body)
	}
	if ask := testserver.ReadBlockAsk(t, handler, askID); ask.State != "open" {
		t.Fatalf("the refused resolve closed the ask: state=%q", ask.State)
	}
}

func TestBlockRemovedFromTheDocumentRetractsAsTheSystemActorAndUndoRestores(t *testing.T) {
	t.Parallel()
	handler, _, documentService := testserver.BlockAskHandlerWithDocuments(t)
	issue, askID := apitest.SeedBlockAsk(t, handler, "Block ask deletion", "decision", apitest.TransportAsk, "Which transport?")

	apitest.RemoveBlockAsABrowserDoes(t, documentService, issue.PrimaryArtifactID, "decision")
	apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-delete")

	ask := testserver.ReadBlockAsk(t, handler, askID)
	if ask.State != "resolved" || ask.Resolution == nil || ask.Resolution.Kind != "retracted" {
		t.Fatalf("the removed block's ask was not retracted: state=%q resolution=%#v", ask.State, ask.Resolution)
	}
	if ask.Resolution.Actor.Kind != "system" || ask.Resolution.Actor.ID != "document-settlement" {
		t.Fatalf("settlement credited its own retraction to %s %q", ask.Resolution.Actor.Kind, ask.Resolution.Actor.ID)
	}

	restored := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": apitest.TransportAsk}},
	}, "alice")
	if restored.Code != http.StatusOK {
		t.Fatalf("restore the ask block: status=%d body=%s", restored.Code, restored.Body.String())
	}
	apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-restore")

	if back := testserver.ReadBlockAsk(t, handler, askID); back.State != "open" {
		t.Fatalf("undoing the deletion did not bring the ask back: state=%q", back.State)
	}
	var opened []bool
	for _, event := range apitest.IssueAskEvents(t, handler, issue.Key) {
		if event.Type == "ask.opened" && event.Payload.ID == askID {
			opened = append(opened, event.Payload.Restored)
		}
	}
	if len(opened) != 2 || opened[0] || !opened[1] {
		t.Fatalf("ask.opened restored flags = %v, want the opening unmarked and the restoration marked", opened)
	}
}

func TestAnsweringAfterAnEditAndSettlementSucceeds(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockAskHandler(t)
	issue, askID := apitest.SeedBlockAsk(t, handler, "Block ask answer", "decision", apitest.TransportAsk, "Which transport?")

	edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+askID, map[string]any{
		"question": "Which transport ships first?", "actor": apitest.SessionActor(),
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("edit block ask: status=%d body=%s", edited.Code, edited.Body.String())
	}
	read := testserver.ReadBlockAsk(t, handler, askID)
	apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-answer-edit")

	answered := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+askID+"/state", map[string]any{
		"state": "answered", "selected": []string{"REST"}, "text": "REST first.", "expected_edited_at": read.EditedAt,
	}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("answer with the revision the human read: status=%d body=%s", answered.Code, answered.Body.String())
	}
}

func TestDocumentEditOfAnAskBlockStillUpdatesTheRow(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockAskHandler(t)
	issue, askID := apitest.SeedBlockAsk(t, handler, "Block ask document edit", "decision", apitest.TransportAsk, "Which transport?")

	reworded := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]string{
			{"op": "replace", "find": "Which transport?", "with": "Which transport, really?"},
			{"op": "replace", "find": "REST: Matches the platform", "with": "REST: Matches everything"},
		},
	}, "alice")
	if reworded.Code != http.StatusOK {
		t.Fatalf("reword the ask block through the document: status=%d body=%s", reworded.Code, reworded.Body.String())
	}
	apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-document-reword")

	ask := testserver.ReadBlockAsk(t, handler, askID)
	if ask.Question != "Which transport, really?" {
		t.Fatalf("the row did not follow the document: question=%q", ask.Question)
	}
	if len(ask.Options) != 2 || ask.Options[0].Description != "Matches everything" {
		t.Fatalf("the row did not follow the document's options: %#v", ask.Options)
	}
	edits := 0
	for _, event := range apitest.IssueAskEvents(t, handler, issue.Key) {
		if event.Type != "ask.edited" || event.Payload.ID != askID {
			continue
		}
		edits++
		if event.Actor.Kind != "user" || event.Actor.ID != "alice" {
			t.Fatalf("the document's reword was credited to %s %q", event.Actor.Kind, event.Actor.ID)
		}
	}
	if edits != 1 {
		t.Fatalf("the document's reword produced %d ask.edited events, want 1", edits)
	}
}

// If this test fails because it is brittle, delete it.
func TestConcurrentBlockAskEditsAndSettlementsDoNotDeadlock(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockAskHandler(t)
	issue, askID := apitest.SeedBlockAsk(t, handler, "Block ask concurrency", "decision", apitest.TransportAsk, "Which transport?")

	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		for round := range 6 {
			wg.Add(2)
			go func(round int) {
				defer wg.Done()
				edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+askID, map[string]any{
					"question": fmt.Sprintf("Which transport, round %d?", round), "actor": apitest.SessionActor(),
				})
				if edited.Code != http.StatusOK {
					t.Errorf("round %d edit: status=%d body=%s", round, edited.Code, edited.Body.String())
				}
			}(round)
			go func(round int) {
				defer wg.Done()
				settling := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
					"ops": []map[string]string{{
						"op": "insert", "after": "end",
						"markdown": fmt.Sprintf("Paragraph %d.\n", round),
					}},
				}, "alice")
				if settling.Code != http.StatusOK {
					t.Errorf("round %d document edit: status=%d body=%s", round, settling.Code, settling.Body.String())
				}
			}(round)
			wg.Wait()
		}
	}()
	testwait.Receive(t, "concurrent block-ask edits and document settlements to finish", done)

	apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-concurrency")
	ask := testserver.ReadBlockAsk(t, handler, askID)
	if !strings.HasPrefix(ask.Question, "Which transport, round ") {
		t.Fatalf("the surviving question is neither edit: %q", ask.Question)
	}
	markdown := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
	if !strings.Contains(markdown, ask.Question) {
		t.Fatalf("the row and the block disagree after concurrent writes: row=%q\n%s", ask.Question, markdown)
	}
}

func TestUrgencyOnlyEditLeavesTheQuestionsFormattingAlone(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockAskHandler(t)
	const formatted = ":::ask{#decision urgency=\"med\" multiple=\"false\"}\nWhich **transport** ships [first](https://example.test/rfc)?\n\n" +
		"- REST: Matches the platform\n:::\n"
	issue, askID := apitest.SeedBlockAsk(t, handler, "Block ask formatting", "decision", formatted,
		"Which transport ships first?")
	before := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)

	edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+askID, map[string]any{
		"urgency": "high", "actor": apitest.SessionActor(),
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("urgency-only edit: status=%d body=%s", edited.Code, edited.Body.String())
	}
	apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-urgency")

	markdown := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
	for _, want := range []string{"**transport**", "[first](https://example.test/rfc)", `urgency="high"`} {
		if !strings.Contains(markdown, want) {
			t.Fatalf("urgency-only edit lost %q:\nbefore:\n%s\nafter:\n%s", want, before, markdown)
		}
	}
	if ask := testserver.ReadBlockAsk(t, handler, askID); ask.Urgency != "high" || ask.Question != "Which transport ships first?" {
		t.Fatalf("urgency-only edit changed the question: urgency=%q question=%q", ask.Urgency, ask.Question)
	}
}

func TestUrgencyOnlyEditLeavesAnAnchoredCommentAttached(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockAskHandler(t)
	issue, askID := apitest.SeedBlockAsk(t, handler, "Block ask anchor", "decision", apitest.TransportAsk, "Which transport?")

	commented := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body":   "Why not both?",
		"anchor": map[string]any{"artifact": "spec", "quote": "Which transport?"},
	}, "alice")
	if commented.Code != http.StatusCreated {
		t.Fatalf("anchor a comment inside the ask block: status=%d body=%s", commented.Code, commented.Body.String())
	}
	comment := apitest.DecodeBody[model.Comment](t, commented)
	if comment.Anchor == nil || comment.Anchor.Orphaned {
		t.Fatalf("the seeded comment is not anchored: %#v", comment.Anchor)
	}

	edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+askID, map[string]any{
		"urgency": "blocking", "actor": apitest.SessionActor(),
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("urgency-only edit: status=%d body=%s", edited.Code, edited.Body.String())
	}
	apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-anchor")

	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+comment.ID, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read the anchored comment: status=%d body=%s", read.Code, read.Body.String())
	}
	after := apitest.DecodeBody[struct {
		Comment model.Comment `json:"comment"`
	}](t, read).Comment
	if after.Anchor == nil || after.Anchor.Orphaned {
		t.Fatalf("the urgency-only edit orphaned the comment's anchor: %#v", after.Anchor)
	}
}

func TestIdempotentBlockAskEditRewritesNothing(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockAskHandler(t)
	const formatted = ":::ask{#decision urgency=\"med\" multiple=\"false\"}\nWhich **transport** ships [first](https://example.test/rfc)?\n\n" +
		"- REST: Matches the platform\n- gRPC: Adds streaming\n:::\n"
	issue, askID := apitest.SeedBlockAsk(t, handler, "Block ask idempotent", "decision", formatted,
		"Which transport ships first?")

	commented := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body":   "Still open?",
		"anchor": map[string]any{"artifact": "spec", "quote": "Which transport ships first?"},
	}, "alice")
	if commented.Code != http.StatusCreated {
		t.Fatalf("anchor a comment inside the ask block: status=%d body=%s", commented.Code, commented.Body.String())
	}
	comment := apitest.DecodeBody[model.Comment](t, commented)

	apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "before-idempotent")
	beforeMarkdown := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
	beforeVersions := len(apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID))
	current := testserver.ReadBlockAsk(t, handler, askID)

	options := make([]map[string]string, 0, len(current.Options))
	for _, option := range current.Options {
		options = append(options, map[string]string{"label": option.Label, "description": option.Description})
	}
	retried := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+askID, map[string]any{
		"question": current.Question,
		"options":  options,
		"multiple": current.Multiple,
		"urgency":  current.Urgency,
		"actor":    apitest.SessionActor(),
	})
	if retried.Code != http.StatusOK {
		t.Fatalf("idempotent retry: status=%d body=%s", retried.Code, retried.Body.String())
	}

	if got := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); got != beforeMarkdown {
		t.Fatalf("the idempotent retry rewrote the document:\nbefore:\n%s\nafter:\n%s", beforeMarkdown, got)
	}
	if got := len(apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID)); got != beforeVersions {
		t.Fatalf("the idempotent retry wrote %d versions", got-beforeVersions)
	}
	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+comment.ID, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read the anchored comment: status=%d body=%s", read.Code, read.Body.String())
	}
	after := apitest.DecodeBody[struct {
		Comment model.Comment `json:"comment"`
	}](t, read).Comment
	if after.Anchor == nil || after.Anchor.Orphaned {
		t.Fatalf("the idempotent retry orphaned the comment's anchor: %#v", after.Anchor)
	}
}

func TestAskBlockOptionsEditKeepingContentSettlesUnchanged(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockAskHandler(t)
	const nestedAsk = ":::ask{#decision urgency=\"high\" multiple=\"false\"}\nWhich transport?\n\n" +
		"- REST: Matches the platform\n" +
		"- gRPC: Adds streaming\n\n" +
		"  - only behind the [proxy](https://proxy.test)\n" +
		":::\n"
	issue, askID := apitest.SeedBlockAsk(t, handler, "Block ask preserving options", "decision", nestedAsk, "Which transport?")

	edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+askID, map[string]any{
		"options": []map[string]string{
			{"label": "REST", "description": "Ship now"},
			{"label": "gRPC", "description": "Adds streaming"},
		},
		"actor": apitest.SessionActor(),
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("options edit: status=%d body=%s", edited.Code, edited.Body.String())
	}
	written := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
	for _, want := range []string{"- REST: Ship now", "- gRPC: Adds streaming", "  - only behind the [proxy](https://proxy.test)"} {
		if !strings.Contains(written, want) {
			t.Fatalf("the document does not carry %q after the edit:\n%s", want, written)
		}
	}

	apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-preserving")

	if settled := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); !strings.HasPrefix(settled, written) {
		t.Fatalf("settlement rewrote the edited ask:\nafter the edit:\n%s\nafter settling:\n%s", written, settled)
	}
	for _, event := range apitest.IssueAskEvents(t, handler, issue.Key) {
		if event.Type == "block.invalid" && event.Payload.BlockID != nil && *event.Payload.BlockID == "decision" {
			t.Fatalf("settlement marked the edited ask invalid: %#v", event)
		}
	}
	ask := testserver.ReadBlockAsk(t, handler, askID)
	if len(ask.Options) != 2 || askOptionText(ask.Options[0]) != (model.AskOption{Label: "REST", Description: "Ship now"}) ||
		askOptionText(ask.Options[1]) != (model.AskOption{Label: "gRPC", Description: "Adds streaming"}) {
		t.Fatalf("the ask reads %#v after settling, want the options the edit sent", ask.Options)
	}
}

func TestEditOfAnAskWhoseBlockHoldsASecondListKeepsTheRowsOptions(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, _ := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{
			Store: database, Settle: 20 * time.Millisecond, Identity: apitest.HeaderIdentity(database),
		})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue, askID := apitest.SeedBlockAsk(t, handler, "Block ask second list", "decision", apitest.TransportAsk, "Which transport?")
	indexed := testserver.ReadBlockAsk(t, handler, askID).Options

	second, err := pmdoc.Parse("- Ship: Release it\n")
	if err != nil {
		t.Fatalf("parse the second list: %v", err)
	}
	peer := apitest.ConnectBrowserPeer(t, documentService, issue.PrimaryArtifactID)
	testcleanup.Add(t, peer.Close)
	peer.Edit(t, func(tree *pmdoc.Node) error {
		for _, child := range tree.Children {
			if child.ID() != "decision" {
				continue
			}
			child.Children[0].Children = nil
			child.Children = append(child.Children, second.Children...)
			return nil
		}
		return fmt.Errorf("the document holds no block under %q", "decision")
	})
	peer.Barrier(t)

	edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+askID, map[string]any{
		"question": "Which transport ships this week?", "urgency": "low", "actor": apitest.SessionActor(),
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("repair the emptied question: status=%d body=%s", edited.Code, edited.Body.String())
	}
	repaired := apitest.DecodeBody[model.Ask](t, edited)
	if repaired.Question != "Which transport ships this week?" || repaired.Urgency != "low" {
		t.Fatalf("the repaired ask reads question=%q urgency=%q, want the edit's own",
			repaired.Question, repaired.Urgency)
	}
	if !slices.EqualFunc(repaired.Options, indexed, func(answered, stored model.AskOption) bool {
		return askOptionText(answered) == askOptionText(stored)
	}) {
		t.Fatalf("the repaired ask holds options %#v, want the %#v its row held: the block's two lists "+
			"joined are no decision's options", repaired.Options, indexed)
	}
	written := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
	for _, want := range []string{
		"Which transport ships this week?", "- REST: Matches the platform", "- gRPC: Adds streaming", "Ship: Release it",
	} {
		if !strings.Contains(written, want) {
			t.Fatalf("the document does not carry %q after the repair:\n%s", want, written)
		}
	}
	apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-repair")
	if stored := testserver.ReadBlockAsk(t, handler, askID); !slices.Equal(stored.Options, indexed) ||
		stored.Question != "Which transport ships this week?" {
		t.Fatalf("the ask reads question=%q options=%#v after settling, want the repaired question and the "+
			"options its row held", stored.Question, stored.Options)
	}

	peer.Edit(t, func(tree *pmdoc.Node) error {
		for _, child := range tree.Children {
			if child.ID() != "decision" {
				continue
			}
			child.Children[0].Children = nil
			return nil
		}
		return fmt.Errorf("the document holds no block under %q", "decision")
	})
	peer.Barrier(t)

	withOptions := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+askID, map[string]any{
		"question": "Which transport ships next week?",
		"options": []map[string]string{
			{"label": "REST", "description": "Matches the platform"},
			{"label": "gRPC", "description": "Adds streaming"},
			{"label": "Ship", "description": "Release it"},
		},
		"actor": apitest.SessionActor(),
	})
	if withOptions.Code != http.StatusOK {
		t.Fatalf("repair the emptied question with options beside it: status=%d body=%s",
			withOptions.Code, withOptions.Body.String())
	}
	repairedAgain := apitest.DecodeBody[model.Ask](t, withOptions)
	if repairedAgain.Question != "Which transport ships next week?" {
		t.Fatalf("the repaired ask asks %q, want the question the edit sent", repairedAgain.Question)
	}
	if !slices.EqualFunc(repairedAgain.Options, indexed, func(answered, stored model.AskOption) bool {
		return askOptionText(answered) == askOptionText(stored)
	}) {
		t.Fatalf("the ask edited with options holds %#v, want the %#v its row held: the block's two lists "+
			"joined are no decision's options, whichever fields the request named", repairedAgain.Options, indexed)
	}
	if stored := testserver.ReadBlockAsk(t, handler, askID); !slices.Equal(stored.Options, indexed) {
		t.Fatalf("the ask row reads options %#v after the edit naming them, want the %#v it held",
			stored.Options, indexed)
	}
}

// If this test fails because it is brittle, delete it.
func TestRepeatingABlockAskEditSucceeds(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockAskHandler(t)
	_, askID := apitest.SeedBlockAsk(t, handler, "Block ask repeat", "decision", apitest.TransportAsk, "Which transport?")

	for round := range 2 {
		edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+askID, map[string]any{
			"question": "Which transport ships first?", "actor": apitest.SessionActor(),
		})
		if edited.Code != http.StatusOK {
			t.Fatalf("round %d edit: status=%d body=%s", round, edited.Code, edited.Body.String())
		}
	}
	if ask := testserver.ReadBlockAsk(t, handler, askID); ask.Question != "Which transport ships first?" {
		t.Fatalf("question after two identical edits = %q", ask.Question)
	}
}
