//go:build testhooks

package delivery_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestAnAskBlockWithNoRowIsResolvedWhileClosedAndOpensAtTheReopen(t *testing.T) {
	t.Parallel()
	handler, database, documentService, settles := testserver.NewClosedSettlementHandler(t)
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An ask block across a close", "Context\n")
	spec := issue.PrimaryArtifactID
	apitest.SettleNow(t, documentService, database, spec, settles)
	peer := apitest.ConnectBrowserPeer(t, documentService, spec)
	apitest.CloseArtifactIssue(t, handler, issue.Key)

	apitest.SettleNow(t, documentService, database, spec, settles)
	stored := apitest.StoredUpdateCount(t, database, spec)
	peer.AppendParagraph(t, ":::ask{#closed-decision urgency=\"med\" multiple=\"false\"}\nAsked while the issue is closed?\n:::\n")
	peer.Barrier(t)
	apitest.AwaitStoredUpdates(t, database, spec, stored+1)
	author := model.Actor{Kind: "user", ID: "alice"}
	if err := documentService.ResumeOwedSettlementsForTest(ctx, 0); err != nil {
		t.Fatalf("resume the closed issue's owed settlements: %v", err)
	}
	version := testserver.AwaitSettledVersionHolding(t, handler, database, spec, "#closed-decision", settles)
	if id := apitest.FindBlockAsk(t, handler, issue.Key, spec, "closed-decision"); id != "" {
		t.Fatalf("the block written on the closed issue is ask %s, want no ask while the issue is closed", id)
	}
	apitest.RequireNoAnswerAttributes(t, "the saved version", version)
	if !strings.Contains(version, `#closed-decision urgency="med" multiple="false"}`) {
		t.Fatalf("the saved version reads:\n%s\nwant the block saved with no state: an ask's state is held on its node alone", version)
	}
	if recorded, ok := recordedAskAuthor(t, database, spec, "closed-decision"); !ok || !recorded.SameAs(author) {
		t.Fatalf("the block's recorded author is %+v (recorded %t), want %+v, whose browser wrote it", recorded, ok, author)
	}
	apitest.RequireLiveText(t, handler, spec, `#closed-decision state="resolved"`+"\n")
	live := apitest.LiveTree(t, documentService, spec)

	updates := apitest.StoredUpdateCount(t, database, spec)
	if reopened := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	if after := apitest.LiveTree(t, documentService, spec); after == "" || after != live {
		t.Fatalf("the reopen's ask-state write changed the document:\n%s\nwant it as it was:\n%s", after, live)
	}
	if after := apitest.StoredUpdateCount(t, database, spec); after != updates {
		t.Fatalf("the reopen's ask-state write stored %d updates, want none", after-updates)
	}
	if !apitest.DocumentOwesSettlement(t, database, spec) {
		t.Fatal("the reopen left the document owing no settlement, so nothing opens the block's ask")
	}

	if err := documentService.ResumeOwedSettlementsForTest(ctx, 0); err != nil {
		t.Fatalf("resume the reopened issue's owed settlements: %v", err)
	}
	opened := apitest.AwaitSettledOn(t, "the reopened issue's settlement to open the block's ask (the ask last read)", func() (model.Ask, bool) {
		var ask model.Ask
		if id := apitest.FindBlockAsk(t, handler, issue.Key, spec, "closed-decision"); id != "" {
			ask = testserver.ReadBlockAsk(t, handler, id)
		}
		return ask, ask.State == "open"
	}, settles)
	if !opened.Author.SameAs(author) {
		t.Fatalf("the block's ask is credited to %+v, want %+v, its recorded author", opened.Author, author)
	}
	apitest.RequireLiveText(t, handler, spec, `#closed-decision state="open"`)
}

func recordedAskAuthor(t *testing.T, database *store.Store, document, blockID string) (model.Actor, bool) {
	t.Helper()
	var raw []byte
	err := database.Pool.QueryRow(context.Background(), `
		select actor from doc_ask_block_authors where artifact_id = $1 and block_id = $2
	`, document, blockID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Actor{}, false
	}
	if err != nil {
		t.Fatalf("read the recorded author of block %s: %v", blockID, err)
	}
	var actor model.Actor
	if err := json.Unmarshal(raw, &actor); err != nil {
		t.Fatalf("decode the recorded author of block %s: %v", blockID, err)
	}
	return actor, true
}
