//go:build testhooks

package delivery_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const leavingDecisionSpec = "Context\n\n" +
	":::ask{#leaving-decision urgency=\"med\" multiple=\"false\"}\nWill it stay?\n\n- Yes: Now.\n- No: Later.\n:::\n"

func deleteLeavingDecision(t *testing.T, database *store.Store, peer *apitest.SyncedPeer, spec string) {
	t.Helper()
	stored := apitest.StoredUpdateCount(t, database, spec)
	peer.Edit(t, func(tree *pmdoc.Node) error {
		held := len(tree.Children)
		tree.Children = slices.DeleteFunc(tree.Children, func(child *pmdoc.Node) bool {
			return child.ID() == "leaving-decision"
		})
		if len(tree.Children) == held {
			return fmt.Errorf("the document holds no block under %q", "leaving-decision")
		}
		return nil
	})
	peer.Barrier(t)
	apitest.AwaitStoredUpdates(t, database, spec, stored+1)
}

func TestAWithdrawnAskWhoseBlockLeftWhileClosedIsRestoredAtTheReopen(t *testing.T) {
	t.Parallel()
	handler, database, documentService, settles := testserver.NewClosedSettlementHandler(t)
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An ask whose block leaves while closed", leavingDecisionSpec)
	spec := issue.PrimaryArtifactID
	apitest.SettleNow(t, documentService, database, spec, settles)
	apitest.AwaitIndexedAskBlock(t, handler, spec, "leaving-decision", "Will it stay?")
	ask := apitest.RequireBlockAsk(t, handler, issue.Key, spec, "leaving-decision")
	peer := apitest.ConnectBrowserPeer(t, documentService, spec)
	apitest.CloseArtifactIssue(t, handler, issue.Key)
	alice := model.Actor{Kind: "user", ID: "alice", Proven: true}
	testserver.RequireWithdrawn(t, handler, issue.Key, ask, alice)

	apitest.SettleNow(t, documentService, database, spec, settles)
	deleteLeavingDecision(t, database, peer, spec)
	if err := documentService.ResumeOwedSettlementsForTest(ctx, 0); err != nil {
		t.Fatalf("resume the closed issue's owed settlements: %v", err)
	}
	apitest.AwaitSettledOn(t, "the closed issue's settlement to save a version without the deleted block, the document owing none (its latest version)", func() (string, bool) {
		_, version := testserver.DocumentTexts(t, handler, spec)
		return version, strings.Contains(version, "Context") && !strings.Contains(version, "leaving-decision") &&
			!apitest.DocumentOwesSettlement(t, database, spec)
	}, settles)
	testserver.RequireWithdrawn(t, handler, issue.Key, ask, alice)
	if live, _ := testserver.DocumentTexts(t, handler, spec); !strings.Contains(live, "Context") || strings.Contains(live, "leaving-decision") {
		t.Fatalf("the closed issue's document reads:\n%s\nwant it without the deleted block", live)
	}

	apitest.ChangeIssue(t, handler, issue.Key, map[string]string{"status": "todo"}, "alice")
	if got := testserver.ReadBlockAsk(t, handler, ask); got.State != "open" || got.Resolution != nil {
		t.Fatalf("ask %s reads %s %+v after the reopen, want restored open", ask, got.State, got.Resolution)
	}
	if lists := openAskListsHolding(t, handler, issue.Key, ask); len(lists) != len(openAskLists) {
		t.Fatalf("after the reopen the restored ask %s is in %v, want it in every one of %v", ask, lists, openAskLists)
	}
	if !apitest.DocumentOwesSettlement(t, database, spec) {
		t.Fatal("the reopen left the document owing no settlement, so nothing retracts the restored ask whose block left it")
	}

	retracted := apitest.AwaitSettledOn(t, fmt.Sprintf("the reopened issue's settlement to retract ask %s, whose block left its document (the ask)", ask), func() (model.Ask, bool) {
		read := testserver.ReadBlockAsk(t, handler, ask)
		return read, read.State != "open"
	}, settles)
	resolution := retracted.Resolution
	if retracted.State != "resolved" || resolution == nil || resolution.Kind != "retracted" ||
		!(resolution.Actor.SameAs(docs.SettlementActor) || strings.HasPrefix(resolution.Reason, asks.SettlementRetractionReason)) {
		t.Fatalf("ask %s ends %s %+v, want retracted by the document's settlement (actor %+v or a reason opening %q)",
			ask, retracted.State, resolution, docs.SettlementActor, asks.SettlementRetractionReason)
	}
	if lists := openAskListsHolding(t, handler, issue.Key, ask); len(lists) != 0 {
		t.Fatalf("the retracted ask %s is still in %v, want it in no open-ask list", ask, lists)
	}
}

func TestAReopenSettlesTheDocumentThatAQuestionLeftBeforeTheClose(t *testing.T) {
	t.Parallel()
	handler, database, documentService, settles := testserver.NewClosedSettlementHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An ask whose block leaves before the close", leavingDecisionSpec)
	spec := issue.PrimaryArtifactID
	apitest.SettleNow(t, documentService, database, spec, settles)
	apitest.AwaitIndexedAskBlock(t, handler, spec, "leaving-decision", "Will it stay?")
	ask := apitest.RequireBlockAsk(t, handler, issue.Key, spec, "leaving-decision")
	peer := apitest.ConnectBrowserPeer(t, documentService, spec)
	deleteLeavingDecision(t, database, peer, spec)
	apitest.AwaitOwingNothingOn(t, database, spec, settles)
	if got := testserver.ReadBlockAsk(t, handler, ask); got.Resolution == nil || got.Resolution.Kind != "retracted" {
		t.Fatalf("ask %s reads %s %+v once its block left the open issue's document, want retracted", ask, got.State, got.Resolution)
	}
	apitest.CloseArtifactIssue(t, handler, issue.Key)
	apitest.AwaitOwingNothingOn(t, database, spec, settles)

	apitest.ChangeIssue(t, handler, issue.Key, map[string]string{"status": "todo"}, "alice")
	if !apitest.DocumentOwesSettlement(t, database, spec) {
		t.Fatal("the reopen left the document owing no settlement, so this test shows nothing of when it settles")
	}
	apitest.AwaitOwingNothingOn(t, database, spec, settles)
	if got := testserver.ReadBlockAsk(t, handler, ask); got.Resolution == nil || got.Resolution.Kind != "retracted" {
		t.Fatalf("ask %s reads %s %+v after the reopen, want it still retracted", ask, got.State, got.Resolution)
	}
}

const rewordedDecisionSpec = "Context\n\n" +
	":::ask{#rewording-decision urgency=\"med\" multiple=\"false\"}\nShip it on Friday?\n\n- Yes: Now.\n- No: Later.\n:::\n"

func TestAWithdrawnAsksBlockRewordedInsideTheCloseMarginRewordsItsAskAtTheReopen(t *testing.T) {
	t.Parallel()
	f := rewordWithdrawnDecisionWhileClosed(t)
	apitest.ChangeIssue(t, f.handler, f.issue, map[string]string{"status": "todo"}, "alice")
	if !apitest.DocumentOwesSettlement(t, f.database, f.spec) {
		t.Fatal("the reopen left the document owing no settlement, so nothing takes the block's question into the restored ask")
	}
	awaitRewordedAsk(t, f)
	version := testserver.AwaitSettledVersionHolding(t, f.handler, f.database, f.spec, rewordedQuestion, f.settles)
	if strings.Contains(version, askedQuestion) {
		t.Fatalf("the reopened issue's newest version reads:\n%s\nwant the block asking %q, not %q", version, rewordedQuestion, askedQuestion)
	}
	apitest.RequireNoAnswerAttributes(t, "the reopened issue's newest version", version)
	apitest.RequireLiveText(t, f.handler, f.spec, `#rewording-decision state="open"`, rewordedQuestion)
}

func TestAMarginRewordReachesTheAskInTheEditorsNameAfterTheReopen(t *testing.T) {
	t.Parallel()
	f := rewordWithdrawnDecisionWhileClosed(t)
	alice := model.Actor{Kind: "user", ID: "alice"}
	seq := apitest.LatestIssueSeq(t, f.database, f.issue)
	apitest.ChangeIssue(t, f.handler, f.issue, map[string]string{"status": "todo"}, "bob")
	awaitRewordedAsk(t, f)
	var edits []apitest.LoggedEvent
	for _, event := range apitest.IssueEventsAfter(t, f.database, f.issue, seq) {
		if event.Kind == "ask.edited" && event.Id == f.ask {
			edits = append(edits, event)
		}
	}
	if len(edits) != 1 || !edits[0].EditedBy.SameAs(alice) || !edits[0].Actor.SameAs(alice) || !edits[0].Notify {
		t.Fatalf("after the reopen ask %s has the ask.edited events %+v, want one, edited_by and in the name of alice, whose rewording it takes, and notifying",
			f.ask, edits)
	}
}

const askedQuestion, rewordedQuestion = "Ship it on Friday?", "Ship it on Monday instead?"

type rewordedWhileClosed struct {
	handler  http.Handler
	database *store.Store
	settles  *clocktest.Fake
	issue    string
	spec     string
	ask      string
}

func rewordWithdrawnDecisionWhileClosed(t *testing.T) rewordedWhileClosed {
	t.Helper()
	handler, database, documentService, settles := testserver.NewClosedSettlementHandler(t)
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An ask whose block is reworded while closed", rewordedDecisionSpec)
	spec := issue.PrimaryArtifactID
	apitest.SettleNow(t, documentService, database, spec, settles)
	apitest.AwaitIndexedAskBlock(t, handler, spec, "rewording-decision", askedQuestion)
	ask := apitest.RequireBlockAsk(t, handler, issue.Key, spec, "rewording-decision")
	peer := apitest.ConnectBrowserPeer(t, documentService, spec)
	apitest.CloseArtifactIssue(t, handler, issue.Key)
	alice := model.Actor{Kind: "user", ID: "alice", Proven: true}
	testserver.RequireWithdrawn(t, handler, issue.Key, ask, alice)

	apitest.SettleNow(t, documentService, database, spec, settles)
	stored := apitest.StoredUpdateCount(t, database, spec)
	peer.Edit(t, func(tree *pmdoc.Node) error {
		for _, child := range tree.Children {
			if child.ID() != "rewording-decision" {
				continue
			}
			if len(child.Children) == 0 || len(child.Children[0].Children) != 1 || child.Children[0].Children[0].Text != askedQuestion {
				return fmt.Errorf("the block's question is not the one text run %q", askedQuestion)
			}
			child.Children[0].Children[0].Text = rewordedQuestion
			return nil
		}
		return fmt.Errorf("the document holds no block under %q", "rewording-decision")
	})
	peer.Barrier(t)
	apitest.AwaitStoredUpdates(t, database, spec, stored+1)
	if err := documentService.ResumeOwedSettlementsForTest(ctx, 0); err != nil {
		t.Fatalf("resume the closed issue's owed settlements: %v", err)
	}
	apitest.AwaitOwingNothingOn(t, database, spec, settles)
	if live, version := testserver.DocumentTexts(t, handler, spec); !strings.Contains(version, rewordedQuestion) || strings.Contains(version, askedQuestion) ||
		!strings.Contains(live, rewordedQuestion) {
		t.Fatalf("the closed issue's settlement left the latest version:\n%s\nand the live text:\n%s\nwant both to hold the person's question %q in place of %q",
			version, live, rewordedQuestion, askedQuestion)
	}
	testserver.RequireWithdrawn(t, handler, issue.Key, ask, alice)
	if got := testserver.ReadBlockAsk(t, handler, ask); got.Question != askedQuestion {
		t.Fatalf("the withdrawn ask asks %q on the closed issue, want %q, the question it was asked", got.Question, askedQuestion)
	}
	return rewordedWhileClosed{handler: handler, database: database, settles: settles, issue: issue.Key, spec: spec, ask: ask}
}

func awaitRewordedAsk(t *testing.T, f rewordedWhileClosed) {
	t.Helper()
	apitest.AwaitSettledOn(t, fmt.Sprintf("the reopened issue's settlement to take the block's question into ask %s: open, asking %q (its state and question)", f.ask, rewordedQuestion), func() (string, bool) {
		restored := testserver.ReadBlockAsk(t, f.handler, f.ask)
		return fmt.Sprintf("%s asking %q", restored.State, restored.Question), restored.State == "open" && restored.Question == rewordedQuestion
	}, f.settles)
}

var openAskLists = []string{"the issue's open asks", "alice's Inbox", "the project TEST's open asks"}

func openAskListsHolding(t *testing.T, handler http.Handler, issue, ask string) []string {
	t.Helper()
	var lists []string
	if slices.Contains(apitest.OpenAskIDs(apitest.ReadIssueDetail(t, handler, issue)), ask) {
		lists = append(lists, openAskLists[0])
	}
	if slices.Contains(apitest.InboxAskIDs(t, handler), ask) {
		lists = append(lists, openAskLists[1])
	}
	for _, listed := range apitest.ListProjectOpenAsks(t, handler, "TEST").Asks {
		if listed.ID == ask {
			lists = append(lists, openAskLists[2])
			break
		}
	}
	return lists
}
