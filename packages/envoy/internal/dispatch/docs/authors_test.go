package docs

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSettlementCreditsNoAuthorOfAnEditMadeAfterItsRead(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := joinedReplaceText(service, artifactID, "First, alice.\n\nSecond.\n", alice); err != nil {
		t.Fatalf("alice's edit: %v", err)
	}
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, bob)

	var release func()
	service.afterSettleRead = func(room string) {
		if room == artifactID && release == nil {
			release = holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, replaceRun("Second.", "Second, bob."))
		}
	}
	settleCurrentGeneration(t, service, artifactID)
	if release == nil {
		t.Fatal("settlement never reached the window after its read")
	}
	requireLatestVersionMarkdown(t, service, artifactID, "First, alice.\n\nSecond.\n")
	versioned := latestVersionNumber(t, service, artifactID)
	if authors := latestVersionAuthors(t, service, artifactID); !slices.Equal(authors, []model.Actor{alice}) {
		t.Fatalf("version %d authors = %#v, want alice alone: bob's edit is not in it", versioned, authors)
	}

	service.afterSettleRead = nil
	release()
	settleCurrentGeneration(t, service, artifactID)
	requireLatestVersionMarkdown(t, service, artifactID, "First, alice.\n\nSecond, bob.\n")
	if latest := latestVersionNumber(t, service, artifactID); latest != versioned+1 {
		t.Fatalf("latest version = %d, want %d, the edit's own", latest, versioned+1)
	}
	if authors := latestVersionAuthors(t, service, artifactID); !slices.Equal(authors, []model.Actor{bob}) {
		t.Fatalf("version %d authors = %#v, want bob, whose edit it holds", versioned+1, authors)
	}
}

func TestSettlementCreditsAnEditMadeBetweenItsCreditBoundAndReadOnce(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := joinedReplaceText(service, artifactID, "First, alice.\n\nSecond.\n", alice); err != nil {
		t.Fatalf("alice's edit: %v", err)
	}
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, bob)

	var release func()
	service.afterSettleAuthorsTake = func(room string) {
		if room == artifactID && release == nil {
			release = holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, replaceRun("Second.", "Second, bob."))
		}
	}
	settleCurrentGeneration(t, service, artifactID)
	if release == nil {
		t.Fatal("settlement never reached the window between its credit bound and its read")
	}
	const both = "First, alice.\n\nSecond, bob.\n"
	requireLatestVersionMarkdown(t, service, artifactID, both)
	versioned := latestVersionNumber(t, service, artifactID)
	if authors := latestVersionAuthors(t, service, artifactID); !slices.Equal(authors, []model.Actor{alice, bob}) {
		t.Fatalf("version %d authors = %#v, want alice and bob: the settlement stored bob's edit with his credit", versioned, authors)
	}

	service.afterSettleAuthorsTake = nil
	release()
	settleCurrentGeneration(t, service, artifactID)
	if latest := latestVersionNumber(t, service, artifactID); latest != versioned {
		t.Fatalf("latest version = %d, want %d, which already holds bob's edit", latest, versioned)
	}
	carol := model.Actor{Kind: "user", ID: "carol"}
	if _, err := joinedReplaceText(service, artifactID, both+"\nThird, carol.\n", carol); err != nil {
		t.Fatalf("carol's edit: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	if authors := latestVersionAuthors(t, service, artifactID); slices.Contains(authors, bob) {
		t.Fatalf("version %d authors = %#v, want no bob, whom version %d listed", latestVersionNumber(t, service, artifactID), authors, versioned)
	}
}

func TestSettlementKeepsTheCreditOfAnEditItsAuthorMakesBeforeItCommits(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, bob)
	editAsPeer(t, service, artifactID, replaceRun("First.", "First, edited."))

	var release func()
	service.afterSettleReconcile = func(room string) {
		if room == artifactID && release == nil {
			release = holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, replaceRun("Second.", "Second, edited."))
		}
	}
	settleCurrentGeneration(t, service, artifactID)
	if release == nil {
		t.Fatal("settlement never reached the window between its authors and its commit")
	}
	requireLatestVersionMarkdown(t, service, artifactID, "First, edited.\n\nSecond.\n")
	first := latestVersionNumber(t, service, artifactID)
	if authors := latestVersionAuthors(t, service, artifactID); !slices.Contains(authors, bob) {
		t.Fatalf("version %d authors = %#v, want bob, whose first edit it holds", first, authors)
	}

	service.afterSettleReconcile = nil
	release()
	settleCurrentGeneration(t, service, artifactID)
	requireLatestVersionMarkdown(t, service, artifactID, "First, edited.\n\nSecond, edited.\n")
	second := latestVersionNumber(t, service, artifactID)
	if second != first+1 {
		t.Fatalf("latest version = %d, want %d, the second edit's own", second, first+1)
	}
	if authors := latestVersionAuthors(t, service, artifactID); !slices.Contains(authors, bob) {
		t.Fatalf("version %d authors = %#v, want bob, whose second edit it holds", second, authors)
	}
}

func TestAnEditReadBeforeItsObserverRunsIsCreditedOnTheVersionThatStoresIt(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := joinedReplaceText(service, artifactID, "First, alice.\n\nSecond.\n", alice); err != nil {
		t.Fatalf("alice's edit: %v", err)
	}
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, bob)
	release := holdPeerEdit(t, service, artifactID, &service.beforeObserveUpdate, replaceRun("Second.", "Second, bob."))

	settleCurrentGeneration(t, service, artifactID)
	const both = "First, alice.\n\nSecond, bob.\n"
	requireLatestVersionMarkdown(t, service, artifactID, both)
	versioned := latestVersionNumber(t, service, artifactID)
	if authors := latestVersionAuthors(t, service, artifactID); !slices.Equal(authors, []model.Actor{alice, bob}) {
		t.Fatalf("version %d authors = %#v, want alice and bob: the settlement stored bob's edit with his credit", versioned, authors)
	}

	release()
	settleCurrentGeneration(t, service, artifactID)
	if latest := latestVersionNumber(t, service, artifactID); latest != versioned {
		t.Fatalf("latest version = %d, want %d, which already holds bob's edit", latest, versioned)
	}

	carol := model.Actor{Kind: "user", ID: "carol"}
	if _, err := joinedReplaceText(service, artifactID, both+"\nThird, carol.\n", carol); err != nil {
		t.Fatalf("carol's edit: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	requireLatestVersionMarkdown(t, service, artifactID, both+"\nThird, carol.\n")
	if authors := latestVersionAuthors(t, service, artifactID); slices.Contains(authors, bob) {
		t.Fatalf("version %d authors = %#v, want no bob, whom version %d listed",
			latestVersionNumber(t, service, artifactID), authors, versioned)
	}
}

func TestANewAskIsAttributedToTheUpdateThatIntroducedIt(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	bob := model.Actor{Kind: "user", ID: "bob"}
	session := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	for _, test := range []struct {
		name     string
		arrange  func(t *testing.T, service *Service, artifactID string)
		observer func(service *Service) *func(room string)
		want     model.Actor
	}{
		{
			name: "a sole browser's block",
			arrange: func(t *testing.T, service *Service, artifactID string) {
				service.addConnection(artifactID, 1, bob)
			},
			observer: func(service *Service) *func(room string) { return &service.afterCreditUpdate },
			want:     bob,
		},
		{
			name: "a block whose observer has not run",
			arrange: func(t *testing.T, service *Service, artifactID string) {
				service.addConnection(artifactID, 1, bob)
			},
			observer: func(service *Service) *func(room string) { return &service.beforeObserveUpdate },
			want:     bob,
		},
		{
			name: "an update two browsers could have sent",
			arrange: func(t *testing.T, service *Service, artifactID string) {
				service.addConnection(artifactID, 1, alice)
				editAsPeer(t, service, artifactID, replaceRun("First.", "First, alice."))
				service.addConnection(artifactID, 2, bob)
			},
			observer: func(service *Service) *func(room string) { return &service.afterCreditUpdate },
			want:     SettlementActor,
		},
		{
			name: "an update two browsers could have sent after an agent's edit",
			arrange: func(t *testing.T, service *Service, artifactID string) {
				if _, err := joinedReplaceText(service, artifactID, "First, agent.\n\nSecond.\n", session); err != nil {
					t.Fatalf("agent edit: %v", err)
				}
				service.addConnection(artifactID, 1, alice)
				service.addConnection(artifactID, 2, bob)
			},
			observer: func(service *Service) *func(room string) { return &service.afterCreditUpdate },
			want:     SettlementActor,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
			settleCurrentGeneration(t, service, artifactID)
			test.arrange(t, service, artifactID)

			var release func()
			service.afterSettleAuthorsTake = func(room string) {
				if room == artifactID && release == nil {
					release = holdPeerEdit(t, service, artifactID, test.observer(service), appendBlocks(t, ":::ask{#window-ask urgency=\"high\" multiple=\"false\"}\nWhich transport?\n:::\n"))
				}
			}
			settleCurrentGeneration(t, service, artifactID)
			if release == nil {
				t.Fatal("settlement never reached the window between its authors and its copy")
			}
			service.afterSettleAuthorsTake = nil
			release()
			settleCurrentGeneration(t, service, artifactID)
			if author := blockAskAuthor(t, service, artifactID, "window-ask"); author != test.want {
				t.Fatalf("ask author = %#v, want %v", author, test.want)
			}
			if actor := blockAskOpenedActor(t, service, artifactID, "window-ask"); actor != test.want {
				t.Fatalf("ask.opened actor = %#v, want %v", actor, test.want)
			}
			if blockAskFollows(t, service, artifactID, "window-ask", session.ID) && test.want != session {
				t.Fatalf("session %q follows an ask it did not write", session.ID)
			}
		})
	}
}

func TestAnAskInTheRoomBeforeASettlementsTakeKeepsItsAuthor(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, alice)
	editAsPeer(t, service, artifactID, appendBlocks(t, ":::ask{#alice-ask urgency=\"high\" multiple=\"false\"}\nWhich transport?\n:::\n"))
	service.removeConnection(artifactID, 1)
	service.addConnection(artifactID, 2, bob)

	var release func()
	service.afterSettleAuthorsTake = func(room string) {
		if room == artifactID && release == nil {
			release = holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, replaceRun("First.", "First, bob."))
		}
	}
	settleCurrentGeneration(t, service, artifactID)
	if release == nil {
		t.Fatal("settlement never reached the window between its authors and its copy")
	}
	service.afterSettleAuthorsTake = nil
	release()
	settleCurrentGeneration(t, service, artifactID)
	if author := blockAskAuthor(t, service, artifactID, "alice-ask"); author != alice {
		t.Fatalf("ask author = %#v, want %v, whose browser pasted it before the settlement took its authors", author, alice)
	}
	if actor := blockAskOpenedActor(t, service, artifactID, "alice-ask"); actor != alice {
		t.Fatalf("ask.opened actor = %#v, want %v", actor, alice)
	}
}

func currentLiveMarkdown(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	tree, err := service.liveTree(service.srv.GetDoc(artifactID))
	if err != nil {
		t.Fatalf("read live tree: %v", err)
	}
	markdown, err := documentMarkdown(tree)
	if err != nil {
		t.Fatalf("render live tree: %v", err)
	}
	return markdown
}

func holdObserver(t *testing.T, service *Service, artifactID string, hook *func(room string), write func() error) (release func()) {
	t.Helper()
	held := make(chan struct{})
	proceed := make(chan struct{})
	let := sync.OnceFunc(func() { close(proceed) })
	testcleanup.Add(t, let)
	var holding atomic.Bool
	holding.Store(true)
	*hook = func(name string) {
		if name == artifactID && holding.CompareAndSwap(true, false) {
			close(held)
			<-proceed
		}
	}
	done := make(chan error, 1)
	go func() { done <- write() }()
	testwait.Receive(t, "the held write to reach its observer hook", held)
	return func() {
		t.Helper()
		let()
		if err := testwait.Receive(t, "the held write to finish applying", done); err != nil {
			t.Fatalf("held write: %v", err)
		}
	}
}

func TestAServiceWriteAndABrowserEditLandTogetherEachAskGoesToItsOwnAuthor(t *testing.T) {
	t.Parallel()
	bob := model.Actor{Kind: "user", ID: "bob"}
	session := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	service.addConnection(artifactID, 1, bob)

	current := currentLiveMarkdown(t, service, artifactID)
	agentAsk := "\n:::ask{#agent-ask urgency=\"high\" multiple=\"false\"}\nWhich database?\n:::\n"
	release := holdObserver(t, service, artifactID, &service.beforeObserveUpdate, func() error {
		return joinedWrite(service, func(ctx context.Context) error {
			precondition, err := replacementPrecondition(ctx, service, artifactID)
			if err != nil {
				return err
			}
			_, err = service.ReplaceText(ctx, artifactID, current+agentAsk, session, precondition)
			return err
		})
	})
	room := service.srv.GetDoc(artifactID)
	_, update := peerEdit(t, room, appendBlocks(t, ":::ask{#bob-ask urgency=\"high\" multiple=\"false\"}\nWhich transport?\n:::\n"))
	if err := crdt.ApplyUpdateV1(room, update, "peer"); err != nil {
		t.Fatalf("apply bob's edit: %v", err)
	}
	release()
	settleCurrentGeneration(t, service, artifactID)
	settleCurrentGeneration(t, service, artifactID)
	if author := blockAskAuthor(t, service, artifactID, "bob-ask"); author != bob {
		t.Errorf("bob-ask author = %#v, want %v", author, bob)
	}
	if author := blockAskAuthor(t, service, artifactID, "agent-ask"); author != session {
		t.Errorf("agent-ask author = %#v, want %v", author, session)
	}
}

func TestAPublishedAgentWriteAndABrowserEditLandTogetherEachAskGoesToItsOwnAuthor(t *testing.T) {
	t.Parallel()
	bob := model.Actor{Kind: "user", ID: "bob"}
	session := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	service.addConnection(artifactID, 1, bob)

	current := currentLiveMarkdown(t, service, artifactID)
	agentAsk := "\n:::ask{#agent-ask urgency=\"high\" multiple=\"false\"}\nWhich database?\n:::\n"
	tx, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(context.Background())
	joined, ledger := service.Join(context.Background(), tx)
	defer ledger.Discard()
	if _, err := service.ReplaceText(joined, artifactID, current+agentAsk, session, liveDocumentToken(t, service, artifactID)); err != nil {
		t.Fatalf("agent joined edit: %v", err)
	}
	release := holdObserver(t, service, artifactID, &service.beforeObserveUpdate, func() error {
		return ledger.Commit(context.Background())
	})
	room := service.srv.GetDoc(artifactID)
	_, update := peerEdit(t, room, appendBlocks(t, ":::ask{#bob-ask urgency=\"high\" multiple=\"false\"}\nWhich transport?\n:::\n"))
	if err := crdt.ApplyUpdateV1(room, update, "peer"); err != nil {
		t.Fatalf("apply bob's edit: %v", err)
	}
	release()
	settleCurrentGeneration(t, service, artifactID)
	settleCurrentGeneration(t, service, artifactID)
	if author := blockAskAuthor(t, service, artifactID, "bob-ask"); author != bob {
		t.Errorf("bob-ask author = %#v, want %v", author, bob)
	}
	if author := blockAskAuthor(t, service, artifactID, "agent-ask"); author != session {
		t.Errorf("agent-ask author = %#v, want %v", author, session)
	}
	if !blockAskFollows(t, service, artifactID, "agent-ask", session.ID) {
		t.Errorf("session does not follow its own ask")
	}
}

func appendBlockWithCraftedID(t *testing.T, markdown, id string) func(*pmdoc.Node) *pmdoc.Node {
	t.Helper()
	parsed, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse appended block: %v", err)
	}
	pmdoc.EnsureBlockIDs(parsed)
	parsed.Children[len(parsed.Children)-1].Attrs.BlockID = pmdoc.Some(id)
	return func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append(tree.Children, parsed.Children...)
		return tree
	}
}

func askAuthorByQuestion(t *testing.T, service *Service, artifactID, question string) model.Actor {
	t.Helper()
	var raw []byte
	if err := service.store.Pool.QueryRow(context.Background(), `
		select author from asks where block_artifact_id = $1 and question = $2
	`, artifactID, question).Scan(&raw); err != nil {
		t.Fatalf("read ask %q author: %v", question, err)
	}
	var author model.Actor
	if err := json.Unmarshal(raw, &author); err != nil {
		t.Fatalf("decode ask author: %v", err)
	}
	return author
}

func TestApplyOpsOwnBlockIDRepairCarriesForwardTheRenamedBlocksAuthor(t *testing.T) {
	t.Parallel()
	bob := model.Actor{Kind: "user", ID: "bob"}
	session := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	service.addConnection(artifactID, 1, bob)
	editAsPeer(t, service, artifactID, appendBlockWithCraftedID(t,
		":::ask{urgency=\"high\" multiple=\"false\"}\nWhich transport?\n:::\n", "x\x00"))
	service.removeConnection(artifactID, 1)

	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "insert", After: "end", Markdown: "An agent's line."},
	}, session, nil); err != nil {
		t.Fatalf("agent edit: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	if author := askAuthorByQuestion(t, service, artifactID, "Which transport?"); author != bob {
		t.Errorf("renamed ask author = %#v, want %v, the browser who wrote it before the agent's unrelated edit repaired its id", author, bob)
	}
}

func TestAConditionalEditIntroducesAnAskCreditedToItsAuthor(t *testing.T) {
	t.Parallel()
	session := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)

	_, token, err := service.TextWithToken(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read token: %v", err)
	}
	tx, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(context.Background())
	joined, ledger := service.Join(context.Background(), tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{
		{Op: "insert", After: "end", Markdown: ":::ask{#agent-ask urgency=\"high\" multiple=\"false\"}\nWhich database?\n:::\n"},
	}, session, &model.EditPrecondition{Document: token}); err != nil {
		t.Fatalf("conditional agent edit: %v", err)
	}
	if err := ledger.Commit(context.Background()); err != nil {
		t.Fatalf("commit: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	if author := blockAskAuthor(t, service, artifactID, "agent-ask"); author != session {
		t.Errorf("agent-ask author = %#v, want %v", author, session)
	}
}

func TestADiscardedJoinedWriteDoesNotOutrankALaterCommitOfTheSameAskID(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	bob := model.Actor{Kind: "user", ID: "bob"}
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)

	tx1, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin tx1: %v", err)
	}
	joined1, ledger1 := service.Join(context.Background(), tx1)
	if _, err := service.ApplyOps(joined1, artifactID, []model.EditOp{
		{Op: "insert", After: "end", Markdown: ":::ask{#decision urgency=\"high\" multiple=\"false\"}\nAlice's question?\n:::\n"},
	}, alice, nil); err != nil {
		t.Fatalf("alice's discarded edit: %v", err)
	}
	ledger1.Discard()
	tx1.Rollback(context.Background())

	tx2, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin tx2: %v", err)
	}
	defer tx2.Rollback(context.Background())
	joined2, ledger2 := service.Join(context.Background(), tx2)
	defer ledger2.Discard()
	if _, err := service.ApplyOps(joined2, artifactID, []model.EditOp{
		{Op: "insert", After: "end", Markdown: ":::ask{#decision urgency=\"high\" multiple=\"false\"}\nBob's question?\n:::\n"},
	}, bob, nil); err != nil {
		t.Fatalf("bob's committed edit: %v", err)
	}
	if err := ledger2.Commit(context.Background()); err != nil {
		t.Fatalf("commit bob's edit: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	if author := blockAskAuthor(t, service, artifactID, "decision"); author != bob {
		t.Errorf("decision author = %#v, want %v (alice's discarded write must not leak)", author, bob)
	}
}

// If this test fails because it is brittle, delete it.
func TestRecordStampedAskBlocksKeepsACopiedRenamesPreviousIDLive(t *testing.T) {
	t.Parallel()
	bob := model.Actor{Kind: "user", ID: "bob"}
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	service.addConnection(artifactID, 1, bob)
	editAsPeer(t, service, artifactID, appendBlockWithCraftedID(t,
		":::ask{urgency=\"high\" multiple=\"false\"}\nFirst question?\n:::\n", "first"))
	settleCurrentGeneration(t, service, artifactID)
	editAsPeer(t, service, artifactID, appendBlockWithCraftedID(t,
		":::ask{urgency=\"high\" multiple=\"false\"}\nDuplicate question?\n:::\n", "first"))
	settleCurrentGeneration(t, service, artifactID)

	state := service.room(artifactID)
	state.mu.Lock()
	_, stillHeld := state.askBlocks["first"]
	state.mu.Unlock()
	if !stillHeld {
		t.Errorf("state.askBlocks lost %q after a copied rename, even though the original live block still carries it", "first")
	}
}

func holdPeerEdit(t *testing.T, service *Service, artifactID string, hook *func(room string), edit func(*pmdoc.Node) *pmdoc.Node) (release func()) {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("document room is not resident")
	}
	_, update := peerEdit(t, room, edit)
	return holdObserver(t, service, artifactID, hook, func() error {
		return crdt.ApplyUpdateV1(room, update, "peer")
	})
}

// If this test fails because it is brittle, delete it.
func TestARefusedGrowthDoesNotLeaveACarriedAskAuthorPending(t *testing.T) {
	t.Parallel()
	bob := model.Actor{Kind: "user", ID: "bob"}
	session := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	service.addConnection(artifactID, 1, bob)
	editAsPeer(t, service, artifactID, appendBlockWithCraftedID(t,
		":::ask{urgency=\"high\" multiple=\"false\"}\nWhich transport?\n:::\n", "x\x00"))

	huge := strings.Repeat("word ", 1_100_000/5) + "\n"
	_, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "insert", After: "end", Markdown: huge},
	}, session, nil)
	if !errors.Is(err, ErrDocumentTooLarge) {
		t.Fatalf("agent edit error = %v, want ErrDocumentTooLarge", err)
	}

	state := service.room(artifactID)
	state.mu.Lock()
	leaked := len(state.pendingAskAuthors)
	state.mu.Unlock()
	if leaked != 0 {
		t.Errorf("pendingAskAuthors holds %d entr(y/ies) after a refused write, want none: the refused edit's own id-repair stamp must not have registered its carried author", leaked)
	}
}

<<<<<<< ours
// A session that writes a copy of another document's open ask block is that block's author on the
// copy's document: settlement of the copy opens no ask, and the room keeps the session as the
// block's author, owed, through every settlement of the copy until one opens the block's own ask,
// once the source's block leaves its document. That ask names the session, not the copy's latest
// editor, and the source's ask and document never credit it (LEGION-651).
||||||| base
// A settlement that writes its version and deletes the pending authors it lists, and then fails
// before its own commit, takes nothing out of them: its transaction rolls back, so alice is still
// owed, and it marked no in-flight credit consumed. The next settlement lists her.
func TestASettlementThatAbandonsAfterWritingItsVersionReleasesWhatItRemembered(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	editAsConnectedPeer(t, service, artifactID, 1, alice, replaceRun("First.", "First, edited."))
	waitForLandedAppends(t, service, artifactID)
	owed := pendingAuthorRows(t, service.store, artifactID)
	if !slices.Equal(owed, []model.Actor{alice}) {
		t.Fatalf("pending authors before the settlement = %+v, want alice", owed)
	}

	injected := false
	service.afterSettleVersionWrite = func(room string) error {
		if room == artifactID && !injected {
			injected = true
			return errors.New("injected failure after the version write")
		}
		return nil
	}
	settleCurrentGeneration(t, service, artifactID)
	if !injected {
		t.Fatal("settlement never reached the window after its version write")
	}

	if after := pendingAuthorRows(t, service.store, artifactID); !slices.Equal(after, owed) {
		t.Errorf("pending authors after an abandoned settlement = %+v, want %+v unchanged", after, owed)
	}
	state := service.room(artifactID)
	state.mu.Lock()
	for seq, record := range state.inflight {
		if record.consumed {
			t.Errorf("in-flight credit %d is consumed after an abandoned settlement, want none", seq)
		}
	}
	state.mu.Unlock()

	service.afterSettleVersionWrite = nil
	settleCurrentGeneration(t, service, artifactID)
	requireLatestVersionMarkdown(t, service, artifactID, "First, edited.\n\nSecond.\n")
	if authors := latestVersionAuthors(t, service, artifactID); !slices.Contains(authors, alice) {
		t.Fatalf("the settlement's version lists %+v, want alice", authors)
	}
}

// A session that writes a copy of another document's open ask block is that block's author on the
// copy's document: settlement of the copy opens no ask, and the room keeps the session as the
// block's author, owed, through every settlement of the copy until one opens the block's own ask,
// once the source's block leaves its document. That ask names the session, not the copy's latest
// editor, and the source's ask and document never credit it (LEGION-651).
=======
func TestASettlementThatAbandonsAfterWritingItsVersionReleasesWhatItRemembered(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	editAsConnectedPeer(t, service, artifactID, 1, alice, replaceRun("First.", "First, edited."))
	waitForLandedAppends(t, service, artifactID)
	owed := pendingAuthorRows(t, service.store, artifactID)
	if !slices.Equal(owed, []model.Actor{alice}) {
		t.Fatalf("pending authors before the settlement = %+v, want alice", owed)
	}

	injected := false
	service.afterSettleVersionWrite = func(room string) error {
		if room == artifactID && !injected {
			injected = true
			return errors.New("injected failure after the version write")
		}
		return nil
	}
	settleCurrentGeneration(t, service, artifactID)
	if !injected {
		t.Fatal("settlement never reached the window after its version write")
	}

	if after := pendingAuthorRows(t, service.store, artifactID); !slices.Equal(after, owed) {
		t.Errorf("pending authors after an abandoned settlement = %+v, want %+v unchanged", after, owed)
	}
	state := service.room(artifactID)
	state.mu.Lock()
	for seq, record := range state.inflight {
		if record.consumed {
			t.Errorf("in-flight credit %d is consumed after an abandoned settlement, want none", seq)
		}
	}
	state.mu.Unlock()

	service.afterSettleVersionWrite = nil
	settleCurrentGeneration(t, service, artifactID)
	requireLatestVersionMarkdown(t, service, artifactID, "First, edited.\n\nSecond.\n")
	if authors := latestVersionAuthors(t, service, artifactID); !slices.Contains(authors, alice) {
		t.Fatalf("the settlement's version lists %+v, want alice", authors)
	}
}

>>>>>>> theirs
func TestACopiedAskBlocksAuthorIsKeptForTheAskItOpensOnceItsSourceIsRetracted(t *testing.T) {
	t.Parallel()
	session := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	bob := model.Actor{Kind: "user", ID: "bob"}
	service, original := newTestService(t)
	shared := ":::ask{#shared urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
	seedServiceText(t, service, original, "Context\n\n"+shared)
	settleCurrentGeneration(t, service, original)
	sourceAuthor := blockAskAuthor(t, service, original, "shared")

	copied := createIssueDocument(t, service.store, 1, "# Copy")
	seedServiceText(t, service, copied, "Context\n")
	settleCurrentGeneration(t, service, copied)
	if _, err := joinedApplyOps(service, copied, []model.EditOp{
		{Op: "insert", After: "end", Markdown: shared},
	}, session, nil); err != nil {
		t.Fatalf("the session's copy: %v", err)
	}
	settleCurrentGeneration(t, service, copied)
	if count := asksOn(t, service, copied); count != 0 {
		t.Fatalf("the copy opened %d asks, want none", count)
	}
	if _, err := joinedApplyOps(service, copied, []model.EditOp{
		{Op: "replace", Find: "Context", With: "Context, revisited"},
	}, bob, nil); err != nil {
		t.Fatalf("bob's edit: %v", err)
	}
	settleCurrentGeneration(t, service, copied)
	state := service.room(copied)
	state.mu.Lock()
	owed, recorded := state.askAuthors["shared"]
	state.mu.Unlock()
	if !recorded || owed != session {
		t.Fatalf("the copy's room owes the block to %#v (recorded %v), want the session", owed, recorded)
	}

	editLiveTree(t, service, original, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = tree.Children[:1]
		return tree
	})
	settleCurrentGeneration(t, service, original)
	requireOneOpenAskOn(t, service, "shared", copied)
	waitFor(t, 10*time.Second, "the copy's settlement that opened its ask to end", func() bool {
		state.mu.Lock()
		defer state.mu.Unlock()
		return state.settling == 0
	})
	if author := blockAskAuthor(t, service, copied, "shared"); author != session {
		t.Errorf("the copy's own ask names %#v, want the session that wrote the block", author)
	}
	if opener := blockAskOpenedActor(t, service, copied, "shared"); opener != session {
		t.Errorf("the copy's ask.opened names %#v, want the session", opener)
	}
	waitFor(t, 10*time.Second, "the copy's room to forget the block's author once its ask has opened", func() bool {
		state.mu.Lock()
		defer state.mu.Unlock()
		_, still := state.askAuthors["shared"]
		return !still
	})
	if author := blockAskAuthor(t, service, original, "shared"); author != sourceAuthor {
		t.Errorf("the source's ask names %#v, want its own author %#v", author, sourceAuthor)
	}
	if slices.Contains(latestVersionAuthors(t, service, original), session) {
		t.Errorf("the source's document credits the session that wrote only the copy")
	}
}
