//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheAskRepairOpensNoAskOfADeletedDocument(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: true})
	issue := apitest.CreateInteractionIssue(t, handler, "RPAR", "A repair and a deleted document", "The spec.\n").Key
	apitest.SetIssueStatus(t, handler, issue, "done")
	apitest.SetIssueStatus(t, handler, issue, "backlog")
	design := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", documentOf("The design",
		askBlockText("repaired_q", "Which store keeps the repaired records?"))).Artifact
	live := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "live.md", documentOf("The live notes",
		askBlockText("control_q", "Which store keeps the control records?"))).Artifact
	testserver.AwaitSettled(t, database, design.ID, live.ID)
	repaired := apitest.RequireBlockAsk(t, handler, issue, design.ID, "repaired_q")
	control := apitest.RequireBlockAsk(t, handler, issue, live.ID, "control_q")
	apitest.MarkDeleted(t, database, design.ID, 1)
	withdrawByHand(t, database, repaired, issue)
	withdrawByHand(t, database, control, issue)

	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/_test/ask-repair", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/issues/{key}/_test/ask-repair: status=%d body=%s", response.Code, response.Body.String())
	}
	if opened := apitest.DecodeBody[issues.AskRepairHookAnswerForTest](t, response).Opened; !slices.Equal(opened, []string{control}) {
		t.Fatalf("the repair opened %v, want the live document's ask %s alone", opened, control)
	}
	requireAskReads(t, handler, control, "the live document's ask", "open", "")
	requireAskReads(t, handler, repaired, "the marked document's ask", "resolved", model.AskResolutionWithdrawn)
	var candidates []string
	var began time.Time
	if err := database.Pool.QueryRow(context.Background(), usecases.IssueAskRepairCandidatesForTest, nil, nil).Scan(&began, &candidates); err != nil {
		t.Fatalf("list the repair's candidates: %v", err)
	}
	if slices.Contains(candidates, issue) {
		t.Fatalf("the repair's candidates %v name %s, whose one withdrawn ask is the marked document's", candidates, issue)
	}
}

func TestAnEditTypedBeforeTheDeleteComesBackWithTheRestore(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now())
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		DocumentClock:        clock,
		DocsTestOptions:      apitest.DocsTestOptions{DocumentSocket: true},
		DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)},
	})
	service := deps.Docs.(*docs.Service)
	apitest.RunDocumentRoomSync(t, database, service)
	issue := apitest.CreateInteractionIssue(t, handler, "EDIT", "An edit before the delete", "The spec.\n").Key
	const original = "The first words."
	const stored = "The socket typed tarragon before delete."
	document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", "# The design\n\n"+original+"\n").Artifact.ID
	ctx := testwait.Context(t)
	latest := func() (number int, markdown string) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `
			select number, coalesce(markdown, '') from artifact_versions
			where artifact_id = $1 order by number desc limit 1
		`, document).Scan(&number, &markdown); err != nil {
			t.Fatalf("read design.md's latest numbered version: %v", err)
		}
		return number, markdown
	}

	peer := openMarkedDeletePeer(t, handler, document, "0", true)
	fragment := peer.Doc.GetXmlFragment("prosemirror")
	if _, err := peer.Send(func(tx *crdt.Transaction) {
		paragraph := crdt.NewYXmlElement("paragraph")
		fragment.InsertElement(tx, fragment.Len(), paragraph)
		paragraph.SetAttribute(tx, pmdoc.BlockIDAttr, "socket-edit-before-delete")
		run := crdt.NewYXmlText()
		paragraph.InsertText(tx, 0, run)
		run.Insert(tx, 0, stored, nil)
	}); err != nil {
		t.Fatalf("send the edit over design.md's socket: %v", err)
	}
	testwait.Until(t, "design.md's stored document updates to contain the socket edit", func() (string, bool) {
		markdown := apitest.StoredDocumentText(t, database, document)
		return markdown, strings.Contains(markdown, original) && strings.Contains(markdown, stored)
	})
	before, markdown := latest()
	if before < 1 || !strings.Contains(markdown, original) || strings.Contains(markdown, stored) {
		t.Fatalf("before delete, design.md's latest version %d reads %q, want the original text without %q", before, markdown, stored)
	}

	apitest.RemovedDocument(t, handler, document)
	requireDeletedBy(t, database, document, "user", "alice")
	testwait.Receive(t, "the delete to close design.md's socket", peer.Ended)
	if code := peer.CloseFrame(); code != 4410 {
		t.Fatalf("design.md's socket closed with %d (%s), want 4410", code, peer.Ending())
	}
	apitest.AwaitSettledOn(t, "design.md's deleted room to leave and the document service to go idle", func() (string, bool) {
		if slices.Contains(service.ResidentRooms(), document) {
			return "design.md's room is still resident", false
		}
		if err := service.IdleForTest(ctx); err != nil {
			return err.Error(), false
		}
		return "idle", true
	}, clock)
	if number, got := latest(); number != before || got != markdown {
		t.Fatalf("while deleted, design.md's latest version changed from %d to %d: %q", before, number, got)
	}
	if !apitest.DocumentOwesSettlement(t, database, document) {
		t.Fatal("while deleted, design.md no longer owes settlement for the socket edit")
	}

	apitest.RestoredDocument(t, handler, document)
	clock.Advance(docs.DefaultSettle)
	if number, got := latest(); number <= before || !strings.Contains(got, original) || !strings.Contains(got, stored) {
		t.Fatalf("restore did not write a new numbered version containing %q and %q: latest version is %d (%q), before restore was %d",
			original, stored, number, got, before)
	}
}
