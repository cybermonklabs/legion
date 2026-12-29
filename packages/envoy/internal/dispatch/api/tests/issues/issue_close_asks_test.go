//go:build testhooks

package issues_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newCloseAsksFixture(t *testing.T) apitest.CloseAsksFixture {
	t.Helper()
	return testserver.NewCloseAsksFixtureSettlingAfter(t, 20*time.Millisecond)
}

type closer struct {
	name  string
	actor model.Actor
	send  func(t *testing.T, handler http.Handler, issue string, body map[string]any) *httptest.ResponseRecorder
}

var closers = []closer{
	{
		name:  "a person",
		actor: model.Actor{Kind: "user", ID: "alice"},
		send: func(t *testing.T, handler http.Handler, issue string, body map[string]any) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, body, "alice")
		},
	},
	sessionCloser("an agent session", "session-0123456789abcdef"),
	sessionCloser("the Legion daemon", "legion-daemon:TEST"),
}

func sessionCloser(name, id string) closer {
	return closer{
		name:  name,
		actor: model.Actor{Kind: "session", ID: id},
		send: func(t *testing.T, handler http.Handler, issue string, body map[string]any) *httptest.ResponseRecorder {
			withActor := map[string]any{"actor": map[string]any{"kind": "session", "id": id}}
			for key, value := range body {
				withActor[key] = value
			}
			return apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, withActor)
		},
	}
}

func TestClosingAnIssueWithdrawsItsOpenAsksAndReopeningRestoresThem(t *testing.T) {
	t.Parallel()
	for _, closer := range closers {
		t.Run(closer.name, func(t *testing.T) {
			f := testserver.NewCloseAsksFixtureSettlingAfter(t, time.Hour)
			ctx := context.Background()
			documents := []string{f.Spec, f.Copy}
			resolved := map[string]string{
				f.Spec: `#close-decision state="resolved"` + "\n",
				f.Copy: `#close-decision state="resolved" copied_from="` + f.BlockAsk + `"`,
			}
			preClose := apitest.ReadIssueDetail(t, f.Handler, f.Issue)
			if len(preClose.OpenAsks) != 4 {
				t.Fatalf("open asks before the close = %d, want 4", len(preClose.OpenAsks))
			}
			settledRows := apitest.AskRowTexts(t, f.Database, f.AnsweredAsk, f.RetractedAsk)
			versions := map[string][]string{}
			latestBefore := map[string]int{}
			for _, document := range documents {
				versions[document] = versionHashes(t, f.Database, document)
				stored := apitest.DocumentVersions(t, f.Handler, document)
				latestBefore[document] = stored[len(stored)-1].Number
			}
			reviews := reviewCount(t, f.Database, f.Spec, f.Copy)
			decisions := decisionEventCount(t, f.Database, f.Issue)
			openedBefore := map[string]int{}
			recordsBefore := map[string]model.Ask{}
			for _, ask := range f.Open() {
				openedBefore[ask] = apitest.AskEventCount(t, f.Database, ask, "ask.opened")
				recordsBefore[ask] = testserver.ReadBlockAsk(t, f.Handler, ask)
			}
			if inbox := apitest.InboxAskIDs(t, f.Handler); !containsAll(inbox, f.Open()) {
				t.Fatalf("inbox before the close = %v, want every open ask %v", inbox, f.Open())
			}

			closed := closer.send(t, f.Handler, f.Issue, map[string]any{"status": "done"})
			if closed.Code != http.StatusOK {
				t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
			}
			response := apitest.DecodeBody[model.Issue](t, closed)
			closedBy := apitest.LatestEventActor(t, f.Database, f.Issue, "issue.closed")
			if closedBy.Kind != closer.actor.Kind || closedBy.ID != closer.actor.ID {
				t.Fatalf("issue.closed actor = %#v, want %s %s", closedBy, closer.actor.Kind, closer.actor.ID)
			}

			detail := apitest.ReadIssueDetail(t, f.Handler, f.Issue)
			if len(detail.OpenAsks) != 0 {
				t.Fatalf("open asks after the close = %d, want none", len(detail.OpenAsks))
			}
			if response.LastSeq != detail.LastSeq {
				t.Fatalf("close response last_seq = %d, a read of the issue answers %d", response.LastSeq, detail.LastSeq)
			}
			for _, ask := range f.Open() {
				testserver.RequireWithdrawn(t, f.Handler, f.Issue, ask, closedBy)
				if count := apitest.AskEventCount(t, f.Database, ask, "ask.resolved"); count != 1 {
					t.Fatalf("ask %s has %d ask.resolved events, want 1", ask, count)
				}
			}
			for _, document := range documents {
				apitest.RequireLiveText(t, f.Handler, document, resolved[document])
			}
			if got := apitest.AskRowTexts(t, f.Database, f.AnsweredAsk, f.RetractedAsk); !reflect.DeepEqual(got, settledRows) {
				t.Fatalf("the answered and retracted asks changed:\n%v\nwant\n%v", got, settledRows)
			}
			if got := decisionEventCount(t, f.Database, f.Issue); got != decisions {
				t.Fatalf("the close appended %d answer or review events", got-decisions)
			}
			if got := reviewCount(t, f.Database, f.Spec, f.Copy); got != reviews {
				t.Fatalf("the close wrote %d reviews", got-reviews)
			}
			if approval := apitest.ReadApproval(t, f.Handler, f.Spec).Approval; approval != nil && approval.State == "awaiting" {
				t.Fatalf("the spec's approval = %#v, want no request awaiting", approval)
			}
			for _, document := range documents {
				if got := versionHashes(t, f.Database, document); !reflect.DeepEqual(got, versions[document]) {
					t.Fatalf("the close wrote versions of %s:\n%v\nwant\n%v", document, got, versions[document])
				}
			}

			asks := append(f.Open(), f.AnsweredAsk, f.RetractedAsk)
			rows := apitest.AskRowTexts(t, f.Database, asks...)
			askEvents := apitest.IssueAskEventCount(t, f.Database, f.Issue)
			if err := f.Documents.SettleIssueDocuments(ctx, f.Issue); err != nil {
				t.Fatalf("settle the closed issue's documents: %v", err)
			}
			testserver.AwaitSettled(t, f.Database, documents...)
			closedAt := map[string]int{}
			for _, document := range documents {
				closedAt[document] = testserver.RequireStateVersionsPast(t, f.Handler, f.Database, document, latestBefore[document], 1)
				if stored := testserver.VersionMarkdown(t, f.Handler, document, closedAt[document]); !closeDecisionState.MatchString(stored) ||
					closeDecisionState.FindStringSubmatch(stored)[1] != "resolved" {
					t.Fatalf("the version the closed issue's settlement saved of %s = %s, want the decision's opener showing it resolved", document, stored)
				}
				apitest.RequireLiveText(t, f.Handler, document, resolved[document])
			}
			requireQuietVersionEvents(t, f.Database, f.Issue, response.LastSeq, len(documents))
			if got := apitest.AskRowTexts(t, f.Database, asks...); !reflect.DeepEqual(got, rows) {
				t.Fatalf("the closed issue's settlement changed the asks:\n%v\nwant them as the close left them\n%v", got, rows)
			}
			if got := apitest.IssueAskEventCount(t, f.Database, f.Issue); got != askEvents {
				t.Fatalf("the closed issue's settlement appended %d ask events", got-askEvents)
			}
			if got := decisionEventCount(t, f.Database, f.Issue); got != decisions {
				t.Fatalf("the closed issue's settlement appended %d answer or review events", got-decisions)
			}
			if got := reviewCount(t, f.Database, f.Spec, f.Copy); got != reviews {
				t.Fatalf("the closed issue's settlement wrote %d reviews", got-reviews)
			}
			if approval := apitest.ReadApproval(t, f.Handler, f.Spec).Approval; approval != nil && approval.State == "awaiting" {
				t.Fatalf("the spec's approval after the closed issue's settlement = %#v, want no request awaiting", approval)
			}

			stale := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+f.Issue, map[string]any{
				"status": "todo", "expected_sequence": preClose.LastSeq,
			}, "alice")
			if stale.Code != http.StatusConflict || !strings.Contains(stale.Body.String(), `"code":"ISSUE_CHANGED"`) {
				t.Fatalf("reopen against the pre-close sequence: status=%d body=%s", stale.Code, stale.Body.String())
			}
			settled := apitest.ReadIssueDetail(t, f.Handler, f.Issue)
			reopened := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+f.Issue, map[string]any{
				"status": "todo", "expected_sequence": settled.LastSeq,
			}, "alice")
			if reopened.Code != http.StatusOK {
				t.Fatalf("reopen against the sequence read after the closed issue's settlement: status=%d body=%s", reopened.Code, reopened.Body.String())
			}
			reopenResponse := apitest.DecodeBody[model.Issue](t, reopened)

			detail = apitest.ReadIssueDetail(t, f.Handler, f.Issue)
			if got, want := apitest.OpenAskIDs(detail), apitest.Sorted(f.Open()); !reflect.DeepEqual(got, want) {
				t.Fatalf("open asks after the reopen = %v, want exactly the withdrawn %v", got, want)
			}
			if reopenResponse.LastSeq != detail.LastSeq {
				t.Fatalf("reopen response last_seq = %d, a read of the issue answers %d", reopenResponse.LastSeq, detail.LastSeq)
			}
			for _, ask := range f.Open() {
				got := testserver.ReadBlockAsk(t, f.Handler, ask)
				before := recordsBefore[ask]
				if got.State != "open" || got.Resolution != nil || got.Answer != nil || got.WaitingOn != before.WaitingOn {
					t.Fatalf("restored ask %s = %s %#v waiting on %q, want open with no record waiting on %q",
						ask, got.State, got.Resolution, got.WaitingOn, before.WaitingOn)
				}
				if !reflect.DeepEqual(got.Approval, before.Approval) {
					t.Fatalf("restored ask %s approval = %#v, want %#v", ask, got.Approval, before.Approval)
				}
				if count := apitest.AskEventCount(t, f.Database, ask, "ask.opened"); count != openedBefore[ask]+1 {
					t.Fatalf("ask %s has %d ask.opened events, want %d", ask, count, openedBefore[ask]+1)
				}
				if actor := apitest.LatestAskEventActor(t, f.Database, ask, "ask.opened"); actor.Kind != "user" || actor.ID != "alice" {
					t.Fatalf("restoration of %s credited to %#v, want the reopener", ask, actor)
				}
			}
			if got := apitest.AskRowTexts(t, f.Database, f.AnsweredAsk, f.RetractedAsk); !reflect.DeepEqual(got, settledRows) {
				t.Fatalf("the reopen changed the answered and retracted asks:\n%v\nwant\n%v", got, settledRows)
			}
			if approval := apitest.ReadApproval(t, f.Handler, f.Spec).Approval; approval == nil || approval.State != "awaiting" {
				t.Fatalf("the spec's approval after the reopen = %#v, want awaiting", approval)
			}
			apitest.RequireLiveText(t, f.Handler, f.Spec, `#close-decision state="open"`)
			apitest.RequireLiveText(t, f.Handler, f.Copy, `#close-decision state="open" copied_from="`+f.BlockAsk+`"`)
			if inbox := apitest.InboxAskIDs(t, f.Handler); !containsAll(inbox, f.Open()) {
				t.Fatalf("inbox after the reopen = %v, want every restored ask %v", inbox, f.Open())
			}
			if err := f.Documents.SettleIssueDocuments(ctx, f.Issue); err != nil {
				t.Fatalf("settle the reopened issue's documents: %v", err)
			}
			testserver.AwaitSettled(t, f.Database, documents...)
			for _, document := range documents {
				reopenedAt := testserver.RequireStateVersionsPast(t, f.Handler, f.Database, document, closedAt[document], 1)
				stored := testserver.VersionMarkdown(t, f.Handler, document, reopenedAt)
				if closeDecisionState.MatchString(stored) {
					t.Fatalf("the version the reopened issue's settlement saved of %s = %s, want the decision's opener holding no state", document, stored)
				}
				if document == f.Copy && !strings.Contains(stored, `copied_from="`+f.BlockAsk+`"`) {
					t.Fatalf("the version the reopened issue's settlement saved of the copy = %s, want its source kept", stored)
				}
			}
		})
	}
}

var closeDecisionState = regexp.MustCompile(`#close-decision[^}\n]* state="([a-z]+)"`)

type failingSettlement struct {
	docs.API
}

func (failingSettlement) SettleIssueDocuments(context.Context, string) error {
	return errors.New("settlement failed")
}

func TestClosingAnIssueWithdrawsADecisionBlockNotYetSettled(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name                       string
		settlementFails, twoBuilds bool
	}{
		{"settled by the close", false, false},
		{"settlement fails while another build serves", true, true},
		{"settlement fails on a fleet of one build", true, false},
	} {
		settlementFails := test.settlementFails
		t.Run(test.name, func(t *testing.T) {
			var documentService *docs.Service
			handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
				documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour})
				testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
				if settlementFails {
					return failingSettlement{API: documentService}
				}
				return documentService
			})
			if test.twoBuilds {
				apitest.RegisterTwoBuilds(t, database)
			}
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A late decision", "Context\n")
			edited := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
				"actor": apitest.SessionActor(),
				"ops": []map[string]string{{
					"op": "insert", "after": "end",
					"markdown": ":::ask{#late-decision urgency=\"high\" multiple=\"false\"}\nShip late?\n:::\n",
				}},
			})
			if edited.Code != http.StatusOK {
				t.Fatalf("write the ask block: status=%d body=%s", edited.Code, edited.Body.String())
			}
			if id := apitest.FindBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "late-decision"); id != "" {
				t.Fatalf("the ask block is ask %s before any settlement", id)
			}
			closed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice")
			if closed.Code != http.StatusOK {
				t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
			}
			apitest.RequireLiveText(t, handler, issue.PrimaryArtifactID, `#late-decision state="resolved"`)
			id := apitest.FindBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "late-decision")
			if !settlementFails {
				if id == "" {
					t.Fatal("the close's settlement never indexed the ask block")
				}
				ask := testserver.ReadBlockAsk(t, handler, id)
				if ask.Author.Kind != "session" || ask.Author.ID != apitest.SessionActor()["id"] {
					t.Fatalf("withdrawn decision's author = %#v, want the session that wrote it", ask.Author)
				}
				testserver.RequireWithdrawn(t, handler, issue.Key, id, model.Actor{Kind: "user", ID: "alice", Proven: true})
				return
			}
			if id != "" {
				t.Fatalf("the ask block is ask %s although its settlement failed", id)
			}
			if line := apitest.AskDirective(t, apitest.LiveTree(t, documentService, issue.PrimaryArtifactID), "late-decision"); !test.twoBuilds && strings.Contains(line, "state=") {
				t.Fatalf("on a fleet of one build the closed issue's unindexed block holds %.300s, want no state in the document", line)
			}
			if reopened := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
				t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
			}
			if err := documentService.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
				t.Fatalf("settle the reopened issue's documents: %v", err)
			}
			id = apitest.FindBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "late-decision")
			if id == "" {
				t.Fatal("the reopen's settlement never indexed the ask block")
			}
			ask := testserver.ReadBlockAsk(t, handler, id)
			if ask.State != "open" || ask.Author.Kind != "session" || ask.Author.ID != apitest.SessionActor()["id"] {
				t.Fatalf("indexed decision = %s by %#v, want open by the session that wrote it", ask.State, ask.Author)
			}
			apitest.RequireLiveText(t, handler, issue.PrimaryArtifactID, `#late-decision state="open"`)
		})
	}
}

func TestClosingAnIssueWritesAnAnsweredAsksCopiesWithoutItsWordsWhileAnotherBuildServes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var documentService *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return failingSettlement{API: documentService}
	})
	apitest.RegisterTwoBuilds(t, database)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Copies of a long answer", apitest.CloseDecision)
	settle := func(what string) {
		t.Helper()
		if err := documentService.SettleIssueDocuments(ctx, issue.Key); err != nil {
			t.Fatalf("settle %s: %v", what, err)
		}
	}
	settle("the spec")
	source := apitest.RequireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "close-decision")
	block := strings.TrimPrefix(apitest.CloseDecision, "Context\n\n")
	upload := func(name, content string) string {
		t.Helper()
		uploaded := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
			"actor": apitest.SessionActor(), "name": name, "content": content,
		})
		if uploaded.Code != http.StatusCreated {
			t.Fatalf("upload %s: status=%d body=%.300s", name, uploaded.Code, uploaded.Body.String())
		}
		return apitest.DecodeBody[struct {
			Artifact model.Artifact `json:"artifact"`
		}](t, uploaded).Artifact.ID
	}
	roomy := upload("roomy.md", "Notes\n\n"+block)
	crowded := upload("crowded.md", strings.Repeat("word ", (pmdoc.MaxDocumentBytes-apitest.AnswerRoomHeadroom)/len("word "))+"\n\n"+block)
	settle("the copies")
	testserver.AwaitSettled(t, database, roomy, crowded)
	for _, document := range []string{roomy, crowded} {
		if line := apitest.AskDirective(t, apitest.LiveTree(t, documentService, document), "close-decision"); !strings.Contains(line, `state="open" copied_from="`+source+`"`) {
			t.Fatalf("the copy on %s reads %.300s before the answer, want it open, naming its source", document, line)
		}
	}

	words := apitest.BoundedAnswer()
	answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+source+"/answer", map[string]any{
		"selected": []string{"Yes"}, "text": words, "expected_edited_at": nil,
	}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("answer the source: status=%d body=%.300s", answered.Code, answered.Body.String())
	}
	if closed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	for _, document := range []string{roomy, crowded} {
		line := apitest.AskDirective(t, apitest.LiveTree(t, documentService, document), "close-decision")
		if !strings.Contains(line, `state="answered" answered_by="alice" answered_at="`) || strings.Contains(line, "answer=") || strings.Contains(line, "selected=") {
			t.Fatalf("the copy on %s reads %.300s after the close's sweep, want who answered and when, without the options chosen or the words", document, line)
		}
	}

	settle("the copies the sweep left owed")
	testserver.AwaitSettled(t, database, roomy, crowded)
	if line := apitest.AskDirective(t, apitest.LiveTree(t, documentService, roomy), "close-decision"); !strings.Contains(line, `answer="`+words) || !strings.Contains(line, `selected="[&#x22;Yes&#x22;]"`) {
		t.Fatalf("the copy in the short document reads %.300s after its settlement, want the answer's words and choice", line)
	}
	text := apitest.LiveTree(t, documentService, crowded)
	if line := apitest.AskDirective(t, text, "close-decision"); !strings.Contains(line, `state="answered" answered_by="alice" answered_at="`) || strings.Contains(line, "answer=") || strings.Contains(line, "selected=") {
		t.Fatalf("the copy in the full document reads %.300s after its settlement, want who answered and when, without the words it has no room for", line)
	}
	if len(text) > pmdoc.MaxDocumentBytes {
		t.Fatalf("the full document is %d bytes after its settlement, past the %d one upload may hold", len(text), pmdoc.MaxDocumentBytes)
	}
}

const pastedCloseDecision = ":::ask{#close-decision urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n"

func TestClosingAnIssueWithdrawsADecisionBlockPastedUnderARepeatedID(t *testing.T) {
	t.Parallel()
	for _, settlementFails := range []bool{false, true} {
		name := "settled by the close"
		if settlementFails {
			name = "settlement fails"
		}
		t.Run(name, func(t *testing.T) {
			var documentService *docs.Service
			handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
				documentService = docs.New(docs.Deps{Store: database, Identity: apitest.HeaderIdentity(database), Settle: time.Hour})
				testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
				if settlementFails {
					return failingSettlement{API: documentService}
				}
				return documentService
			})
			apitest.RegisterTwoBuilds(t, database)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A pasted decision", apitest.CloseDecision)
			if err := documentService.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
				t.Fatalf("settle the spec: %v", err)
			}
			testserver.AwaitSettled(t, database, issue.PrimaryArtifactID)
			original := apitest.RequireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "close-decision")

			pasted, err := pmdoc.Parse(pastedCloseDecision)
			if err != nil {
				t.Fatal(err)
			}
			peer := apitest.ConnectBrowserPeer(t, documentService, issue.PrimaryArtifactID)
			peer.Edit(t, func(tree *pmdoc.Node) error {
				tree.Children = append(tree.Children, pasted.Children...)
				return nil
			})
			peer.Barrier(t)
			if live := apitest.LiveTree(t, documentService, issue.PrimaryArtifactID); strings.Count(live, `#close-decision urgency="med" multiple="false" state="open"`) != 2 {
				t.Fatalf("the document does not hold the pasted copy under the repeated id:\n%s", live)
			}
			if asks := documentBlockAsks(t, handler, issue.Key, issue.PrimaryArtifactID); len(asks) != 1 {
				t.Fatalf("the document holds %d asks before any settlement of the paste, want the spec's alone", len(asks))
			}

			closed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice")
			if closed.Code != http.StatusOK {
				t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
			}
			closer := model.Actor{Kind: "user", ID: "alice", Proven: true}
			testserver.RequireWithdrawn(t, handler, issue.Key, original, closer)
			live := apitest.LiveTree(t, documentService, issue.PrimaryArtifactID)
			if strings.Contains(live, `state="open"`) {
				t.Fatalf("a block of the closed issue's live tree still reads open:\n%s", live)
			}
			if !settlementFails {
				pastedAsk := pastedBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID)
				testserver.RequireWithdrawn(t, handler, issue.Key, pastedAsk.ID, closer)
				if strings.Count(live, `state="resolved"`) != 2 || !strings.Contains(live, "#"+*pastedAsk.BlockID+` urgency="med" multiple="false" state="resolved"`) {
					t.Fatalf("live tree:\n%s\nwant the spec's block and the pasted block %s resolved", live, *pastedAsk.BlockID)
				}
				return
			}
			if strings.Count(live, `#close-decision urgency="med" multiple="false" state="resolved"`) != 2 {
				t.Fatalf("live tree:\n%s\nwant both blocks under close-decision resolved", live)
			}
			if asks := documentBlockAsks(t, handler, issue.Key, issue.PrimaryArtifactID); len(asks) != 1 {
				t.Fatalf("the document holds %d asks although the paste's settlement failed, want the spec's alone", len(asks))
			}

			if reopened := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
				t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
			}
			if err := documentService.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
				t.Fatalf("settle the reopened issue's documents: %v", err)
			}
			if restored := testserver.ReadBlockAsk(t, handler, original); restored.State != "open" || restored.Resolution != nil {
				t.Fatalf("the spec's ask after the reopen = %s %#v, want open", restored.State, restored.Resolution)
			}
			pastedAsk := pastedBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID)
			if pastedAsk.State != "open" {
				t.Fatalf("the pasted block's ask after the reopen = %s, want open", pastedAsk.State)
			}
			apitest.RequireLiveText(t, handler, issue.PrimaryArtifactID,
				`#close-decision state="open"`,
				"#"+*pastedAsk.BlockID+` state="open"`,
			)
		})
	}
}

func documentBlockAsks(t *testing.T, handler http.Handler, issue, document string) []model.Ask {
	t.Helper()
	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/asks?state=all", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list asks: status=%d body=%s", listed.Code, listed.Body.String())
	}
	var asks []model.Ask
	for _, ask := range apitest.DecodeBody[[]model.Ask](t, listed) {
		if ask.BlockID != nil && ask.BlockArtifact != nil && ask.BlockArtifact.ID == document {
			asks = append(asks, ask)
		}
	}
	return asks
}

func pastedBlockAsk(t *testing.T, handler http.Handler, issue, document string) model.Ask {
	t.Helper()
	var found []model.Ask
	for _, ask := range documentBlockAsks(t, handler, issue, document) {
		if *ask.BlockID != "close-decision" {
			found = append(found, ask)
		}
	}
	if len(found) != 1 || found[0].Question != "Ship it?" {
		t.Fatalf("asks for the pasted block = %#v, want one asking %q under an id of its own", found, "Ship it?")
	}
	return found[0]
}

func otherProcessHandler(t *testing.T, database *store.Store) http.Handler {
	t.Helper()
	second := storetest.SecondProcess(t, database)
	broker := events.NewBroker()
	documentService := docs.New(docs.Deps{Store: second, Events: broker, Origins: apitest.TestOrigins, Settle: time.Hour})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
	deps, err := api.NewDeps(api.DepsInput{
		Store:       second,
		Identity:    apitest.HeaderIdentity(second),
		AgentTokens: apitest.SharedAgentTokens(t, "agent-token"),
		ServerURL:   "https://dispatch.example",
		Docs:        documentService,
		Events:      broker,
	})
	if err != nil {
		t.Fatalf("new API dependencies for the other process: %v", err)
	}
	mux := http.NewServeMux()
	testcleanup.Add(t, api.Register(mux, t.Context(), deps).Wait)
	return mux
}

func TestClosingAnIssueWithdrawsADecisionBlockWhoseRoomAnotherProcessLeftBehind(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService := docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	other := otherProcessHandler(t, database)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A decision on two processes", "Context\n")
	insert := func(handler http.Handler, markdown string) {
		t.Helper()
		edited := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
			"actor": apitest.SessionActor(),
			"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": markdown}},
		})
		if edited.Code != http.StatusOK {
			t.Fatalf("edit the document: status=%d body=%s", edited.Code, edited.Body.String())
		}
	}
	insert(handler, ":::ask{#late-decision urgency=\"high\" multiple=\"false\"}\nShip late?\n:::\n")
	insert(other, "Written on the other process.\n")
	if live, _ := testserver.DocumentTexts(t, handler, issue.PrimaryArtifactID); !strings.Contains(live, "Written on the other process.") {
		t.Fatalf("this process's read of the document is older than the other process's stored edit:\n%s", live)
	}
	if id := apitest.FindBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "late-decision"); id != "" {
		t.Fatalf("the ask block is ask %s before any settlement", id)
	}

	closed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice")
	if closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	id := apitest.FindBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "late-decision")
	if id == "" {
		t.Fatal("the close's settlement never indexed the ask block")
	}
	ask := testserver.ReadBlockAsk(t, handler, id)
	if ask.Author.Kind != "session" || ask.Author.ID != apitest.SessionActor()["id"] {
		t.Fatalf("withdrawn decision's author = %#v, want the session that wrote it", ask.Author)
	}
	testserver.RequireWithdrawn(t, handler, issue.Key, id, model.Actor{Kind: "user", ID: "alice", Proven: true})
	apitest.RequireLiveText(t, handler, issue.PrimaryArtifactID,
		"Written on the other process.",
		`#late-decision state="resolved"`,
	)
}

type peerInsertDocs struct {
	docs.API
	insert func()
	once   sync.Once
}

func (d *peerInsertDocs) WriteIssueAskStates(ctx context.Context, issueKey string, asks []model.Ask, actor model.Actor, markUnindexed bool) ([]docs.BlockRef, error) {
	written, err := d.API.WriteIssueAskStates(ctx, issueKey, asks, actor, markUnindexed)
	if err == nil && !markUnindexed && d.insert != nil {
		d.once.Do(d.insert)
	}
	return written, err
}

func TestABrowsersDecisionBlockWrittenDuringTheCloseReadsResolved(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	wrapper := &peerInsertDocs{}
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Identity: apitest.HeaderIdentity(database), Settle: 20 * time.Millisecond})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		wrapper.API = documentService
		return wrapper
	})
	apitest.RegisterTwoBuilds(t, database)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A browser writes during the close", apitest.CloseDecision)
	apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "close-decision", "Ship it?")
	testserver.AwaitSettled(t, database, issue.PrimaryArtifactID)
	peer := apitest.ConnectBrowserPeer(t, documentService, issue.PrimaryArtifactID)
	wrapper.insert = func() {
		peer.AppendParagraph(t, ":::ask{#peer-decision urgency=\"low\" multiple=\"false\"}\nWritten during the close?\n:::\n")
		apitest.WaitForLiveText(t, documentService, issue.PrimaryArtifactID, "Written during the close?")
	}
	closed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice")
	if closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	apitest.RequireLiveText(t, handler, issue.PrimaryArtifactID,
		`#close-decision state="resolved"`,
		`#peer-decision state="resolved"`,
	)
	testserver.AwaitSettled(t, database, issue.PrimaryArtifactID)
	if id := apitest.FindBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "peer-decision"); id != "" {
		t.Fatalf("the browser's block is ask %s on a closed issue", id)
	}
	if _, version := testserver.DocumentTexts(t, handler, issue.PrimaryArtifactID); !apitest.Contains(
		`#close-decision urgency="med" multiple="false" state="resolved"`,
		`#peer-decision urgency="low" multiple="false" state="resolved"`,
	)(version) {
		t.Fatalf("the closed issue's settlement left the newest version reading:\n%s\nwant both ask blocks resolved", version)
	}
}

func TestEachCloseAndReopenWithdrawsAndRestoresOnce(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		service := docs.New(docs.Deps{Store: database, Settle: 20 * time.Millisecond})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })
		return service
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Closed and reopened twice", apitest.CloseDecision)
	apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "close-decision", "Ship it?")
	asks := []string{apitest.RequireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "close-decision"), apitest.CreateSessionAsk(t, handler, issue.Key, "Which region?")}
	opened := map[string]int{}
	for _, ask := range asks {
		opened[ask] = apitest.AskEventCount(t, database, ask, "ask.opened")
	}
	for cycle := 1; cycle <= 2; cycle++ {
		closer := closers[cycle]
		if closed := closer.send(t, handler, issue.Key, map[string]any{"status": "done"}); closed.Code != http.StatusOK {
			t.Fatalf("close %d: status=%d body=%s", cycle, closed.Code, closed.Body.String())
		}
		closedBy := apitest.LatestEventActor(t, database, issue.Key, "issue.closed")
		for _, ask := range asks {
			testserver.RequireWithdrawn(t, handler, issue.Key, ask, closedBy)
			if count := apitest.AskEventCount(t, database, ask, "ask.resolved"); count != cycle {
				t.Fatalf("after close %d ask %s has %d ask.resolved events, want %d", cycle, ask, count, cycle)
			}
		}
		apitest.RequireLiveText(t, handler, issue.PrimaryArtifactID, `#close-decision state="resolved"`)
		if reopened := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "in_progress"}, "alice"); reopened.Code != http.StatusOK {
			t.Fatalf("reopen %d: status=%d body=%s", cycle, reopened.Code, reopened.Body.String())
		}
		for _, ask := range asks {
			if got := testserver.ReadBlockAsk(t, handler, ask); got.State != "open" || got.Resolution != nil {
				t.Fatalf("after reopen %d ask %s = %s %#v, want open", cycle, ask, got.State, got.Resolution)
			}
			if count := apitest.AskEventCount(t, database, ask, "ask.opened"); count != opened[ask]+cycle {
				t.Fatalf("after reopen %d ask %s has %d ask.opened events, want %d", cycle, ask, count, opened[ask]+cycle)
			}
		}
		apitest.RequireLiveText(t, handler, issue.PrimaryArtifactID, `#close-decision state="open"`)
	}
}

func containsAll(have, want []string) bool {
	for _, value := range want {
		if !slices.Contains(have, value) {
			return false
		}
	}
	return true
}

func requireLiveTree(t *testing.T, documents *docs.Service, document string, parts ...string) {
	t.Helper()
	if live := apitest.LiveTree(t, documents, document); !apitest.Contains(parts...)(live) {
		t.Fatalf("document %s live tree:\n%s\nwant it to hold %q", document, live, parts)
	}
}

func versionHashes(t *testing.T, database *store.Store, documents ...string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select artifact_id::text || ' v' || number || ' ' || md5(coalesce(markdown, ''))
		from artifact_versions where artifact_id = any($1::uuid[]) order by artifact_id, number
	`, documents)
	if err != nil {
		t.Fatalf("read versions: %v", err)
	}
	defer rows.Close()
	var hashes []string
	for rows.Next() {
		var hash string
		if err := rows.Scan(&hash); err != nil {
			t.Fatalf("read version: %v", err)
		}
		hashes = append(hashes, hash)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read versions: %v", err)
	}
	if len(hashes) == 0 {
		t.Fatalf("documents %v have no versions", documents)
	}
	return hashes
}

func reviewCount(t *testing.T, database *store.Store, documents ...string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from artifact_reviews where artifact_id = any($1::uuid[])
	`, documents).Scan(&count); err != nil {
		t.Fatalf("count reviews: %v", err)
	}
	return count
}

func decisionEventCount(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from events
		where issue_key = $1 and type in ('ask.answered', 'artifact.approved', 'artifact.changes_requested')
	`, issue).Scan(&count); err != nil {
		t.Fatalf("count decision events: %v", err)
	}
	return count
}

type countedAskStateWrites struct {
	docs.API
	writes atomic.Int32
}

func (c *countedAskStateWrites) WriteIssueAskStates(ctx context.Context, issueKey string, asks []model.Ask, actor model.Actor, markUnindexed bool) ([]docs.BlockRef, error) {
	c.writes.Add(1)
	return c.API.WriteIssueAskStates(ctx, issueKey, asks, actor, markUnindexed)
}

func TestACloseSweepThatWaitedOutAReopenWritesNothing(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Swept after a reopen", "Context\n")
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `update issues set status = 'done', closed_at = now() where key = $1`, issue.Key); err != nil {
		t.Fatalf("close the issue: %v", err)
	}
	counted := &countedAskStateWrites{API: api.ServerDepsForTest(served).Docs}
	api.ServerDepsForTest(served).Docs = counted

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the reopen: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
		t.Fatalf("take the issue's owner lock: %v", err)
	}
	swept := make(chan error, 1)
	go func() {
		swept <- api.ServerAskUsesForTest(served).SweepClosed(ctx, asking.ClosedIssue{Key: issue.Key, Hold: core.HoldClosedIssueForTest(issue.Key)}, model.Actor{Kind: "user", ID: "alice"})
	}()
	if err, early, _ := storetest.AwaitOwnerLockWaiter(t, database, "the close's sweep", swept); early {
		t.Fatalf("the sweep answered %v while this test held the issue's owner lock: it decided on the issue "+
			"under no lock", err)
	}
	if _, err := holder.Exec(ctx, `update issues set status = 'todo', closed_at = null where key = $1`, issue.Key); err != nil {
		t.Fatalf("reopen the issue: %v", err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the reopen: %v", err)
	}
	if err := testwait.Receive(t, "the sweep's answer once the reopen committed", swept); err != nil {
		t.Fatalf("the sweep: %v", err)
	}
	if writes := counted.writes.Load(); writes != 0 {
		t.Fatalf("the sweep wrote the ask states of %s %d time(s) after a reopen committed while it waited: it "+
			"read the issue as closed before the issue's owner lock", issue.Key, writes)
	}
}
