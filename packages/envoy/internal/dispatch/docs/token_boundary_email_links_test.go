package docs

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Every row here begins where a person typed or pasted an address the renderer cannot write as the
// email rule reads it (unwritableAddresses), so the room holds the rule's tree, whose rendering does
// not read back, until its settlement gives the address the base's link. Before Dispatch answers any
// token for the document in that window, the room takes that repair (INFRA-4224, round 8): a read
// outside every transaction runs the settlement first (readBeforeAnswer), and a write, or
// an answer taken inside a write's transaction, writes the repair into its own fork
// (applyLiveOperation, writeOwedEmailLinks). Each token a caller can hold then names a tree the
// document stores as itself, and an edit passing it as its document precondition is applied.

// tokenBoundaryWriter is the agent whose edits and versions the rows make.
var tokenBoundaryWriter = model.Actor{Kind: "session", ID: "session-0123456789abcdef"}

// A read of the document's text and token - GET /text, and GET /text?blocks=true with each block's
// token - made before the settlement runs that settlement first: it writes a version, the room then
// holds the base's link, the token the read answers is the document's token once the settlement is
// done and each block's token is that block's then, and an edit under the token is applied. Before
// the boundary the read answered the rule's tree, which the settlement then repaired, so the token
// it answered named no tree the document stores and the edit under it was refused as stale.
func TestAReadBeforeTheSettlementOfUnwritableEmailLinksSettlesThemFirst(t *testing.T) {
	t.Parallel()
	for _, shape := range unwritableAddresses {
		for _, row := range []struct {
			name string
			read func(service *Service, artifactID string) (token string, blocks map[string]string, err error)
		}{
			{name: "text", read: func(service *Service, artifactID string) (string, map[string]string, error) {
				_, token, err := service.TextWithToken(context.Background(), artifactID)
				return token, nil, err
			}},
			{name: "text with its blocks", read: func(service *Service, artifactID string) (string, map[string]string, error) {
				_, token, blocks, err := service.TextWithTokenAndBlocks(context.Background(), artifactID)
				return token, blockTokens(blocks), err
			}},
		} {
			t.Run(row.name+" of "+shape, func(t *testing.T) {
				service, artifactID, _, _ := roomTypedByBrowser(t, "First.\n\n"+shape+"\n")
				before := latestVersionNumber(t, service, artifactID)
				token, blocks, err := row.read(service, artifactID)
				if err != nil {
					t.Fatalf("read the document's token: %v", err)
				}
				if latest := latestVersionNumber(t, service, artifactID); latest != before+1 {
					t.Errorf("latest version after the read = %d, want %d: the read ran no settlement", latest, before+1)
				}
				requireBaseLink(t, "the room after the read", liveTree(t, service, artifactID))
				settleCurrentGeneration(t, service, artifactID)
				if err := service.roomFailure(artifactID); err != nil {
					t.Fatalf("the settlement failed the room: %v", err)
				}
				if settled := documentToken(t, service, artifactID); settled != token {
					t.Errorf("the read answered the token %s, and the document's token after the settlement is %s", token, settled)
				}
				if blocks != nil {
					_, _, settled, err := service.TextWithTokenAndBlocks(context.Background(), artifactID)
					if err != nil {
						t.Fatalf("read the settled document's blocks: %v", err)
					}
					if settledTokens := blockTokens(settled); !maps.Equal(blocks, settledTokens) {
						t.Errorf("the read answered the block tokens %v, and the settled document's are %v", blocks, settledTokens)
					}
				}
				later := []model.EditOp{{Op: "insert", After: "end", Markdown: "A later paragraph.\n"}}
				if _, err := joinedApplyOps(service, artifactID, later, tokenBoundaryWriter, &model.EditPrecondition{Document: token}); err != nil {
					t.Errorf("an edit under the token the read answered was refused: %v", err)
				}
			})
		}
	}
}

// An agent's edit of other text of the document, through the edit route alone (ApplyOps, no
// version), answers the token of the tree its write stores: the write gives the room the base's link
// before its batch (applyLiveOperation's repair before mutate), so the settlement after it repairs
// nothing, the document's token is still the one the edit answered, and a second edit under it is
// applied. Before the boundary the edit answered the rule's tree with its own change in it.
func TestAnEditBeforeTheSettlementAnswersTheTokenOfTheTreeWithTheBaseEmailLinks(t *testing.T) {
	t.Parallel()
	for _, shape := range unwritableAddresses {
		t.Run(shape, func(t *testing.T) {
			service, artifactID, _, _ := roomTypedByBrowser(t, "First.\n\n"+shape+"\n")
			outcome, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "First.", With: "First, again."}}, tokenBoundaryWriter, nil)
			if err != nil {
				t.Fatalf("the edit was refused: %v", err)
			}
			requireBaseLink(t, "the room after the edit", liveTree(t, service, artifactID))
			requireTokenSurvivesSettlement(t, service, artifactID, "the edit", outcome.Token)
		})
	}
}

// An edit with no operation, which answers the document's current token as the next edit's
// precondition, gives the room the base's link first (answerTree): the token it answers is
// usable by an edit, and the settlement after it leaves it the document's token. Before the boundary
// it answered the rule's tree, which the settlement then repaired.
func TestAnEditWithNoOperationBeforeTheSettlementAnswersTheTokenOfTheTreeWithTheBaseEmailLinks(t *testing.T) {
	t.Parallel()
	for _, shape := range unwritableAddresses {
		t.Run(shape, func(t *testing.T) {
			service, artifactID, _, _ := roomTypedByBrowser(t, "First.\n\n"+shape+"\n")
			token := documentToken(t, service, artifactID)
			requireBaseLink(t, "the room after the edit with no operation", liveTree(t, service, artifactID))
			requireTokenSurvivesSettlement(t, service, artifactID, "the edit with no operation", token)
		})
	}
}

// An edit refused for a stale document precondition, with operations or none, names the document's
// current token, which is the token of the tree with the base's link (the refusal is checked after
// the repair before mutate): an edit under it is applied, and the token that edit answers is the
// document's once the settlement is done. Before the boundary the refusal named the rule's tree, the
// edit under it answered a token of that tree, and the settlement then repaired it.
func TestAPreconditionRefusalBeforeTheSettlementNamesTheTokenOfTheTreeWithTheBaseEmailLinks(t *testing.T) {
	t.Parallel()
	stale := tokenOfMarkdown(t, "Another document altogether.\n")
	for _, shape := range unwritableAddresses {
		for _, row := range []struct {
			name string
			ops  []model.EditOp
		}{
			{name: "an edit", ops: []model.EditOp{{Op: "replace", Find: "First.", With: "First, again."}}},
			{name: "an edit with no operation"},
		} {
			t.Run(row.name+" of "+shape, func(t *testing.T) {
				service, artifactID, _, _ := roomTypedByBrowser(t, "First.\n\n"+shape+"\n")
				_, err := joinedApplyOps(service, artifactID, row.ops, tokenBoundaryWriter, &model.EditPrecondition{Document: stale})
				var refused *ErrPreconditionFailed
				if !errors.As(err, &refused) || refused.CurrentDocument == "" {
					t.Fatalf("the edit under a stale token = %v, want a refusal naming the current token", err)
				}
				later := []model.EditOp{{Op: "insert", After: "end", Markdown: "A later paragraph.\n"}}
				outcome, err := joinedApplyOps(service, artifactID, later, tokenBoundaryWriter, &model.EditPrecondition{Document: refused.CurrentDocument})
				if err != nil {
					t.Fatalf("an edit under the token the refusal named was refused: %v", err)
				}
				requireBaseLink(t, "the room after the edit", liveTree(t, service, artifactID))
				requireTokenSurvivesSettlement(t, service, artifactID, "the edit under the refusal's token", outcome.Token)
			})
		}
	}
}

// An agent reads the document's text and token (GET /text) on the process that holds the room, and
// uploads its change of that text (ReplaceText) naming the token, as every upload names the token
// of the version it replaces. The upload checks that token inside its mutation against the tree
// the write starts from, the one the repair before mutate leaves (applyLiveOperation), so the read
// must answer that tree's token: it runs the settlement first (readBeforeAnswer), and the upload
// under its token is applied. With the read answering the room's tree as the rule left it, the
// upload's repair before mutate moved the tree the token is checked against, and the upload was
// refused as stale with no write between the read and the upload.
func TestAnUploadUnderTheTokenAReadAnswersBeforeTheSettlementIsApplied(t *testing.T) {
	t.Parallel()
	for _, shape := range unwritableAddresses {
		t.Run(shape, func(t *testing.T) {
			service, artifactID, _, _ := roomTypedByBrowser(t, "First.\n\n"+shape+"\n")
			if service.srv.GetDoc(artifactID) == nil {
				t.Fatal("this process holds no room of the document, so nothing here is tested")
			}
			markdown, token, err := service.TextWithToken(context.Background(), artifactID)
			if err != nil {
				t.Fatalf("read the document's text and token: %v", err)
			}
			upload := strings.Replace(markdown, "First.", "First, uploaded.", 1)
			if upload == markdown {
				t.Fatalf("the read answered %q, which holds no \"First.\" for the upload to change", markdown)
			}
			canonical, err := joinedReplaceTextNaming(service, artifactID, upload, tokenBoundaryWriter, &model.EditPrecondition{Document: token})
			if err != nil {
				t.Fatalf("an upload under the token the read answered was refused: %v", err)
			}
			waitForDocumentText(t, service, artifactID, canonical)
		})
	}
}

// A version taken in a write's transaction before the settlement - a snapshot after an edit through
// the edit route, a snapshot as the anchor route takes one after a comment's quote (MarkQuote) or
// after a comment's mark_id (JoinWrite), a snapshot and a named version after a comment's margin
// record (ProjectMark), and a named version - gives the room the base's link in that transaction
// first (the write's own repair, or captureRepairedTextAndAuthors), so the room holds the base's
// link once the transaction commits and the version holds the room's tree: its markdown is that
// tree's rendering and reads back as it, its token is that tree's, and its block index is that
// markdown's. A second snapshot finds the version holding the room and writes none, a read answers
// the version's token, the settlement after it leaves the room and that token as they are, and an
// edit under the token is applied. Before the boundary the version stored the base's links
// (versionedEmailLinks) while the room kept the rule's tree until its settlement, so the version
// and the room named two trees.
func TestAVersionBeforeTheSettlementGivesTheRoomTheBaseEmailLinks(t *testing.T) {
	t.Parallel()
	record := MarkRecord{Kind: "comment", By: ActorRef(tokenBoundaryWriter), CreatedAt: "2026-11-19T00:00:00Z", Text: "About this."}
	for _, shape := range unwritableAddresses {
		for _, row := range []struct {
			name    string
			version func(ctx context.Context, service *Service, artifactID string) (VersionResult, error)
		}{
			{name: "a snapshot after an edit", version: func(ctx context.Context, service *Service, artifactID string) (VersionResult, error) {
				if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "First.", With: "First, again."}}, tokenBoundaryWriter, nil); err != nil {
					return VersionResult{}, err
				}
				return service.SnapshotVersion(ctx, artifactID, tokenBoundaryWriter)
			}},
			{name: "a snapshot after a comment's quote", version: func(ctx context.Context, service *Service, artifactID string) (VersionResult, error) {
				ctx = WithCommentMarks(ctx)
				if _, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: "c1", By: tokenBoundaryWriter}, "First.", nil); err != nil {
					return VersionResult{}, err
				}
				return service.SnapshotVersion(ctx, artifactID, tokenBoundaryWriter)
			}},
			{name: "a snapshot after a comment's mark", version: func(ctx context.Context, service *Service, artifactID string) (VersionResult, error) {
				ctx = WithCommentMarks(ctx)
				if err := service.JoinWrite(ctx, artifactID); err != nil {
					return VersionResult{}, err
				}
				return service.SnapshotVersion(ctx, artifactID, tokenBoundaryWriter)
			}},
			{name: "a snapshot after a margin record", version: func(ctx context.Context, service *Service, artifactID string) (VersionResult, error) {
				ctx = WithCommentMarks(ctx)
				if err := service.ProjectMark(ctx, artifactID, "c1", record, tokenBoundaryWriter); err != nil {
					return VersionResult{}, err
				}
				return service.SnapshotVersion(ctx, artifactID, tokenBoundaryWriter)
			}},
			{name: "a named version", version: func(ctx context.Context, service *Service, artifactID string) (VersionResult, error) {
				return service.NamedVersion(ctx, artifactID, "Named before the settlement", tokenBoundaryWriter)
			}},
			{name: "a named version after a margin record", version: func(ctx context.Context, service *Service, artifactID string) (VersionResult, error) {
				if err := service.ProjectMark(ctx, artifactID, "c1", record, tokenBoundaryWriter); err != nil {
					return VersionResult{}, err
				}
				return service.NamedVersion(ctx, artifactID, "Named before the settlement", tokenBoundaryWriter)
			}},
		} {
			t.Run(row.name+" of "+shape, func(t *testing.T) {
				service, artifactID, _, _ := roomTypedByBrowser(t, "First.\n\n"+shape+"\n")
				version := writeJoinedVersion(t, service, func(ctx context.Context) (VersionResult, error) {
					return row.version(ctx, service, artifactID)
				})
				room := liveTree(t, service, artifactID)
				requireBaseLink(t, "the room after the version", room)
				rendering, offsets, err := pmdoc.RenderWithBlockOffsets(room)
				if err != nil {
					t.Fatalf("render the room's tree: %v", err)
				}
				stored := latestVersionMarkdown(t, service, artifactID)
				if stored != rendering {
					t.Errorf("the version stores %q, where the room's tree renders to %q", stored, rendering)
				}
				// A comment's mark is an anchor, which no rendering writes, so the version reads back
				// as the room's tree without it.
				requireReadsBackAs(t, "the version", stored, pmdoc.StripAnchorMarks(room))
				versionToken := latestVersionToken(t, service, artifactID)
				if roomToken, err := nodeToken(room); err != nil || versionToken != roomToken {
					t.Errorf("the version's token is %q, where the room's tree's is %q (%v)", versionToken, roomToken, err)
				}
				requireIndexedBlocks(t, service, artifactID, rendering, offsets)
				// A snapshot of the same room holds the version just stored, so it writes none.
				var again VersionResult
				if err := joinedWrite(service, func(ctx context.Context) error {
					var err error
					again, err = service.SnapshotVersion(ctx, artifactID, tokenBoundaryWriter)
					return err
				}); err != nil {
					t.Fatalf("snapshot the room again: %v", err)
				}
				if again.Wrote || again.Version.Number != version.Version.Number {
					t.Errorf("a second snapshot wrote %t, version %d, where the latest version %d holds the room", again.Wrote, again.Version.Number, version.Version.Number)
				}
				_, read, err := service.TextWithToken(context.Background(), artifactID)
				if err != nil {
					t.Fatalf("read the document's token: %v", err)
				}
				if read != versionToken {
					t.Errorf("a read after the version answers the token %s, where the version's is %s", read, versionToken)
				}
				settleCurrentGeneration(t, service, artifactID)
				if err := service.roomFailure(artifactID); err != nil {
					t.Fatalf("the settlement failed the room: %v", err)
				}
				requireSettledAtLatestVersion(t, service, artifactID)
				settled := liveTree(t, service, artifactID)
				requireBaseLink(t, "the settled room", settled)
				requireReadsBackAs(t, "the latest version", latestVersionMarkdown(t, service, artifactID), pmdoc.StripAnchorMarks(settled))
				if token := documentToken(t, service, artifactID); token != read {
					t.Errorf("a read before the settlement answered the token %s, and the document's token after it is %s", read, token)
				}
				later := []model.EditOp{{Op: "insert", After: "end", Markdown: "A later paragraph.\n"}}
				if _, err := joinedApplyOps(service, artifactID, later, tokenBoundaryWriter, &model.EditPrecondition{Document: read}); err != nil {
					t.Errorf("an edit under the token the read answered was refused: %v", err)
				}
			})
		}
	}
}

// A read whose every settlement meets a new address the renderer cannot write - a person types one
// more each time a settlement has read the tree it versions (afterSettleVersionRead), after the
// repair that settlement wrote - runs three settlements in all, then answers the room as it stands
// and logs one line naming the room and the attempts. Before the boundary the read ran none.
func TestAReadSettlesUnwritableEmailLinksThreeTimesAtMostBeforeItAnswers(t *testing.T) {
	t.Parallel()
	shape := unwritableAddresses[0]
	logs, logger := testLogger(slog.LevelWarn)
	service, artifactID, browser, _ := roomTypedByBrowserTo(t, "First.\n\n"+shape+"\n", logger)
	var settlements atomic.Int32
	service.afterSettleVersionRead = func(room string) {
		if room != artifactID {
			return
		}
		typed := settlements.Add(1)
		tree, err := pmdoc.Parse("First.\n\n" + strings.Repeat(shape+"\n\n", int(typed)+1))
		if err != nil {
			t.Errorf("parse the next typing: %v", err)
			return
		}
		typeAsBrowser(t, service, artifactID, browser, tree)
	}
	began := time.Now()
	_, _, err := service.TextWithToken(context.Background(), artifactID)
	service.afterSettleVersionRead = nil
	if err != nil {
		t.Fatalf("the read: %v", err)
	}
	if ran := settlements.Load(); ran < 1 || ran > 3 {
		t.Errorf("the read ran %d settlements that wrote the base's links, want between 1 and 3", ran)
	}
	lines := logs.Lines("email links still do not read back after its settlements")
	if strings.Count(lines, "\n") != 1 || !strings.Contains(lines, "room="+artifactID) || !strings.Contains(lines, "attempts=3") {
		t.Errorf("the read logged %q after %s, want one line naming room=%s and attempts=3", lines, time.Since(began).Round(time.Millisecond), artifactID)
	}
}

// Two envoy-dispatch processes serve one database: a person on task B types or pastes an address
// the renderer cannot write as the email rule reads it, task B's room appends it, and its
// settlement has not run (pairTypedOnTaskB). Task A holds no room of the document and its record
// owes nothing, while the store holds the rule's tree and owes the settlement (settlementPending).
// Every token task A answers then - a read of the text, with its blocks or not, an agent's edit of
// other text, an edit with no operation, a snapshot and a named version - names the tree the
// document stores once both processes' settlements have run, and an edit on task A under it is
// applied: task A's gate reads the store's row where its record says nothing (settlementOwed), so
// its read runs the settlement first and its writes give their fork the base's link. A version
// task A writes reads back as the tree it stores, and a read answers its token. With the record
// alone in the gate, task A answered the rule's tree, which the settlement then moved.
func TestATokenAnotherProcessAnswersBeforeTheSettlementOfUnwritableEmailLinksIsTheStoredTree(t *testing.T) {
	t.Parallel()
	record := MarkRecord{Kind: "comment", By: ActorRef(tokenBoundaryWriter), CreatedAt: "2026-11-19T00:00:00Z", Text: "About this."}
	for _, shape := range unwritableAddresses {
		for _, row := range []struct {
			name   string
			answer func(t *testing.T, service *Service, artifactID string) string
		}{
			{name: "a read of the text", answer: func(t *testing.T, service *Service, artifactID string) string {
				_, token, err := service.TextWithToken(context.Background(), artifactID)
				if err != nil {
					t.Fatalf("read the document's token on task A: %v", err)
				}
				return token
			}},
			{name: "a read of the text with its blocks", answer: func(t *testing.T, service *Service, artifactID string) string {
				_, token, _, err := service.TextWithTokenAndBlocks(context.Background(), artifactID)
				if err != nil {
					t.Fatalf("read the document's token and blocks on task A: %v", err)
				}
				return token
			}},
			{name: "an edit of other text", answer: func(t *testing.T, service *Service, artifactID string) string {
				outcome, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "First.", With: "First, again."}}, tokenBoundaryWriter, nil)
				if err != nil {
					t.Fatalf("the edit on task A was refused: %v", err)
				}
				return outcome.Token
			}},
			{name: "an edit with no operation", answer: func(t *testing.T, service *Service, artifactID string) string {
				return documentToken(t, service, artifactID)
			}},
			{name: "a snapshot", answer: func(t *testing.T, service *Service, artifactID string) string {
				return versionOnTaskA(t, service, artifactID, func(ctx context.Context) (VersionResult, error) {
					return service.SnapshotVersion(ctx, artifactID, tokenBoundaryWriter)
				})
			}},
			{name: "a snapshot after a margin record", answer: func(t *testing.T, service *Service, artifactID string) string {
				return versionOnTaskA(t, service, artifactID, func(ctx context.Context) (VersionResult, error) {
					if err := service.ProjectMark(WithCommentMarks(ctx), artifactID, "c1", record, tokenBoundaryWriter); err != nil {
						return VersionResult{}, err
					}
					return service.SnapshotVersion(WithCommentMarks(ctx), artifactID, tokenBoundaryWriter)
				})
			}},
			{name: "a named version", answer: func(t *testing.T, service *Service, artifactID string) string {
				return versionOnTaskA(t, service, artifactID, func(ctx context.Context) (VersionResult, error) {
					return service.NamedVersion(ctx, artifactID, "Named on task A before the settlement", tokenBoundaryWriter)
				})
			}},
		} {
			t.Run(row.name+" of "+shape, func(t *testing.T) {
				pair := pairTypedOnTaskB(t, "First.\n\n"+shape+"\n")
				token := row.answer(t, pair.taskA, pair.artifactID)
				for _, task := range []*Service{pair.taskA, pair.taskB} {
					settleCurrentGeneration(t, task, pair.artifactID)
					if err := task.roomFailure(pair.artifactID); err != nil {
						t.Fatalf("a settlement failed its room: %v", err)
					}
				}
				stored := persistedProofTree(t, pair.database, pair.artifactID)
				requireBaseLink(t, "the stored document after both settlements", stored)
				if settled, err := nodeToken(stored); err != nil || settled != token {
					t.Errorf("task A answered the token %s, and the document's token after both settlements is %s (%v)", token, settled, err)
				}
				later := []model.EditOp{{Op: "insert", After: "end", Markdown: "A later paragraph.\n"}}
				if _, err := joinedApplyOps(pair.taskA, pair.artifactID, later, tokenBoundaryWriter, &model.EditPrecondition{Document: token}); err != nil {
					t.Errorf("an edit on task A under the token it answered was refused: %v", err)
				}
			})
		}
	}
}

// pairTypedOnTaskB is a document served by two processes over one database (newSeededProcessPair),
// seeded "First.\n" and settled on task A, whose room is then closed (Evict), over which a browser
// on task B typed markdown's tree (typeAsBrowser), which task B's room appended: the store holds
// that tree and owes its settlement, which neither process runs (each settles an hour on). It
// fails unless task A then holds no room of the document and its record owes nothing, while the
// store's row owes the settlement.
func pairTypedOnTaskB(t *testing.T, markdown string) processPair {
	t.Helper()
	ctx := context.Background()
	pair := newSeededProcessPair(t, "First.\n")
	settleCurrentGeneration(t, pair.taskA, pair.artifactID)
	if err := pair.taskA.Evict(ctx, pair.artifactID); err != nil {
		t.Fatalf("close task A's room: %v", err)
	}
	browser := connectBrowser(t, pair.serverB.URL, pair.artifactID, "bob")
	typed, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("Parse(%q): %v", markdown, err)
	}
	typeAsBrowser(t, pair.taskB, pair.artifactID, browser, typed)
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	if pair.taskA.srv.GetDoc(pair.artifactID) != nil {
		t.Fatal("task A holds a room of the document, so nothing here is tested")
	}
	if pair.taskA.owesSettlement(pair.artifactID) {
		t.Fatal("task A's record owes the document a settlement, so nothing here is tested")
	}
	if owed, err := settlementPending(ctx, pair.database.Pool, pair.artifactID); err != nil || !owed {
		t.Fatalf("the store owes the document a settlement = %t (%v), want true after task B's append", owed, err)
	}
	if _, href := runHolding(persistedProofTree(t, pair.database, pair.artifactID), laterAddress); href != "" {
		t.Fatalf("the store links %s already, where the browser typed it unlinked", laterAddress)
	}
	return pair
}

// A version taken on task A while task A's room stands behind the durable head - task A loaded its
// room, then a person on task B typed or pasted an address the renderer cannot write as the email
// rule reads it, and task B's room appended it (leaveTaskABehind) - is taken from the stored
// document, which holds the rule's tree. Task A's own room holds no `@`, so the repair before the
// version (repairUnjoinedEmailLinks) judges the stored document with the room's unstored updates
// merged in, not the room, and opens the repair's write first; a room that falls behind only
// after that judgment is captured from the store (captureLiveTextAndAuthors's fromStore). Either
// way the version holds the stored tree with the base's email links where its own do not read
// back, so its markdown reads back as the tree its token names; once both processes' settlements
// have run, the stored tree's token is the version's, a read on task A answers it, and an edit on
// task A under it is applied. Versioned from the stored tree as it is, the version's markdown
// read back as another tree.
func TestAVersionOfARoomBehindTheHeadHoldsTheStoredTreeWithTheBaseEmailLinks(t *testing.T) {
	t.Parallel()
	bob := model.Actor{Kind: "user", ID: "bob"}
	for _, shape := range unwritableAddresses {
		for _, row := range []struct {
			name    string
			version func(ctx context.Context, service *Service, artifactID string) (VersionResult, error)
		}{
			{name: "a snapshot", version: func(ctx context.Context, service *Service, artifactID string) (VersionResult, error) {
				return service.SnapshotVersion(ctx, artifactID, tokenBoundaryWriter)
			}},
			{name: "a named version", version: func(ctx context.Context, service *Service, artifactID string) (VersionResult, error) {
				return service.NamedVersion(ctx, artifactID, "Named on task A behind the head", tokenBoundaryWriter)
			}},
		} {
			t.Run(row.name+" of "+shape, func(t *testing.T) {
				pair := newProcessPair(t)
				pair.leaveTaskABehind(t, 1, bob, shape+"\n")
				stored := persistedProofTree(t, pair.database, pair.artifactID)
				if _, href := runHolding(stored, laterAddress); href != "" {
					t.Fatalf("the store links %s already, where the browser typed it unlinked", laterAddress)
				}
				want, changed, err := pmdoc.FallBackEmailLinks(stored)
				if err != nil || !changed {
					t.Fatalf("FallBackEmailLinks(the stored tree) = changed %t, %v; the test needs a tree whose email links do not read back", changed, err)
				}
				writeJoinedVersion(t, pair.taskA, func(ctx context.Context) (VersionResult, error) {
					return row.version(ctx, pair.taskA, pair.artifactID)
				})
				requireReadsBackAs(t, "task A's version", latestVersionMarkdown(t, pair.taskA, pair.artifactID), want)
				versionToken := latestVersionToken(t, pair.taskA, pair.artifactID)
				if wantToken, err := nodeToken(want); err != nil || versionToken != wantToken {
					t.Errorf("task A's version's token is %q, where the stored tree with the base's links has %q (%v)", versionToken, wantToken, err)
				}
				for _, task := range []*Service{pair.taskA, pair.taskB} {
					settleCurrentGeneration(t, task, pair.artifactID)
					if err := task.roomFailure(pair.artifactID); err != nil {
						t.Fatalf("a settlement failed its room: %v", err)
					}
				}
				if settled, err := nodeToken(persistedProofTree(t, pair.database, pair.artifactID)); err != nil || settled != versionToken {
					t.Errorf("the document's token after both settlements is %s, where task A's version's is %s (%v)", settled, versionToken, err)
				}
				_, read, err := pair.taskA.TextWithToken(context.Background(), pair.artifactID)
				if err != nil {
					t.Fatalf("read the document's token on task A: %v", err)
				}
				if read != versionToken {
					t.Errorf("a read on task A answers the token %s, where task A's version's is %s", read, versionToken)
				}
				later := []model.EditOp{{Op: "insert", After: "end", Markdown: "A later paragraph.\n"}}
				if _, err := joinedApplyOps(pair.taskA, pair.artifactID, later, tokenBoundaryWriter, &model.EditPrecondition{Document: versionToken}); err != nil {
					t.Errorf("an edit on task A under the version's token was refused: %v", err)
				}
			})
		}
	}
}

// writeJoinedVersion writes the version write makes on service in a joined transaction of its own
// (joinedWrite) and fails unless that transaction committed and stored a version, which it
// returns. It is not writeVersion, the version write a request runs (block_index_fence_test.go).
func writeJoinedVersion(t *testing.T, service *Service, write func(ctx context.Context) (VersionResult, error)) VersionResult {
	t.Helper()
	var version VersionResult
	if err := joinedWrite(service, func(ctx context.Context) error {
		var err error
		version, err = write(ctx)
		return err
	}); err != nil {
		t.Fatalf("write the version: %v", err)
	}
	if !version.Wrote {
		t.Fatal("the transaction stored no version")
	}
	return version
}

// versionOnTaskA writes the version write makes on service (writeJoinedVersion) and fails unless
// its markdown reads back as the tree the store then holds, its token is that tree's, and a read
// on service then answers that token; it returns that token.
func versionOnTaskA(t *testing.T, service *Service, artifactID string, write func(ctx context.Context) (VersionResult, error)) string {
	t.Helper()
	writeJoinedVersion(t, service, write)
	stored := persistedProofTree(t, service.store, artifactID)
	requireReadsBackAs(t, "task A's version", latestVersionMarkdown(t, service, artifactID), pmdoc.StripAnchorMarks(stored))
	versionToken := latestVersionToken(t, service, artifactID)
	if storedToken, err := nodeToken(stored); err != nil || versionToken != storedToken {
		t.Errorf("task A's version's token is %q, where the stored tree's is %q (%v)", versionToken, storedToken, err)
	}
	_, read, err := service.TextWithToken(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the document's token on task A: %v", err)
	}
	if read != versionToken {
		t.Errorf("a read on task A after its version answers the token %s, where the version's is %s", read, versionToken)
	}
	return read
}

// requireTokenSurvivesSettlement settles artifactID's document and fails unless its token is then
// token, the one what answered, and unless a later edit under that token is applied.
func requireTokenSurvivesSettlement(t *testing.T, service *Service, artifactID, what, token string) {
	t.Helper()
	settleCurrentGeneration(t, service, artifactID)
	if err := service.roomFailure(artifactID); err != nil {
		t.Fatalf("the settlement failed the room: %v", err)
	}
	if settled := documentToken(t, service, artifactID); settled != token {
		t.Errorf("%s answered the token %s, and the document's token after the settlement is %s", what, token, settled)
	}
	later := []model.EditOp{{Op: "insert", After: "end", Markdown: "Another later paragraph.\n"}}
	if _, err := joinedApplyOps(service, artifactID, later, tokenBoundaryWriter, &model.EditPrecondition{Document: token}); err != nil {
		t.Errorf("an edit under the token %s answered was refused: %v", what, err)
	}
}

// latestVersionToken is the document token artifactID's latest version stored.
func latestVersionToken(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	var token string
	if err := service.store.Pool.QueryRow(context.Background(), `
		select document_token from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, artifactID).Scan(&token); err != nil {
		t.Fatalf("read the latest version's token: %v", err)
	}
	return token
}

// tokenOfMarkdown is the document token of markdown's tree, a token no row's document holds.
func tokenOfMarkdown(t *testing.T, markdown string) string {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("Parse(%q): %v", markdown, err)
	}
	token, err := nodeToken(tree)
	if err != nil {
		t.Fatalf("token of %q: %v", markdown, err)
	}
	return token
}

// blockTokens is each block's token by its id.
func blockTokens(blocks []model.ArtifactBlock) map[string]string {
	tokens := make(map[string]string, len(blocks))
	for _, block := range blocks {
		tokens[block.ID] = block.Token
	}
	return tokens
}

// Every answer Dispatch gives for a document while an address the renderer cannot write as the
// email rule reads it waits for its settlement names one tree, and every edit under a token it
// answered is applied: the table of plan section 7 of INFRA-4848, room states against events, each
// cell a subtest named <room state>/<event> (tokenTableRows against tokenTableColumns, and the
// column of uploads past the decode cap, uploadsPastTheDecodeCap). A room owes where its tree
// holds such an address, which a person typed or pasted (tokenTableOwed), and no settlement has
// run. The revived tests above hold some of the cells too, each shape apart.
func TestEveryAnswerBeforeTheSettlementNamesOneTree(t *testing.T) {
	// Not parallel: its seven uploads past the decode cap each decode a history of about maxUpdateItems items, as TestAnUploadPastTheDecodeCapRebuildsTheDocument's does, one after another: alone they peaked at 408 MiB resident under GOGC=20, and its other 63 cells, run beside each other, at 326 MiB (a 2-CPU pod, 2026-12-01).
	uploadsPastTheDecodeCap(t)
	for _, row := range tokenTableRows {
		for _, column := range tokenTableColumns {
			t.Run(row.name+"/"+column.name, func(t *testing.T) {
				t.Parallel()
				column.run(t, row)
			})
		}
	}
}

// tokenTableOwed is the text a person typed or pasted in each room state that owes: after its
// first paragraph, the deep review's two tester shapes (unwritableAddresses), a paragraph each, so
// the base's link on laterAddress is owed twice.
var tokenTableOwed = "First.\n\n" + unwritableAddresses[0] + "\n\n" + unwritableAddresses[1] + "\n"

// tokenTableProcess is where a room state's typing was recorded (arrangeTokenTableRoom).
type tokenTableProcess int

const (
	// tokenTableHere is the process each event runs on: its room holds the typing, and its record
	// owes the settlement.
	tokenTableHere tokenTableProcess = iota
	// tokenTableElsewhere is a second process over the database, whose room holds the typing and
	// whose record owes the settlement. The event's process holds a room of the document too,
	// loaded before the typing and behind the durable head since (no catch-up runs), and its
	// record owes nothing: it reads the store's row (settlementOwed).
	tokenTableElsewhere
	// tokenTableStoreAlone is a second process that stored the typing and closed its room, so no
	// process holds a room of the document and the store's row alone says it owes a settlement to
	// the event's process, whose record owes nothing.
	tokenTableStoreAlone
)

// tokenTableRow is a room state of the table: the markdown of the tree a person typed over
// "First.\n", which process recorded it, whether the room owes the base's email links, whether
// the person keeps typing new such addresses while a read settles, and whether the settlement has
// run.
type tokenTableRow struct {
	name                       string
	markdown                   string
	process                    tokenTableProcess
	owes, keepsTyping, settled bool
}

var tokenTableRows = []tokenTableRow{
	{name: "no @", markdown: "First.\n\nPlain words, and no address.\n"},
	{name: "a link the renderer writes", markdown: "First.\n\nWrite to bob-smith@example.com today.\n"},
	{name: "owed, recorded by this process", markdown: tokenTableOwed, owes: true},
	{name: "owed, recorded by another process", markdown: tokenTableOwed, process: tokenTableElsewhere, owes: true},
	{name: "owed, the store's row alone", markdown: tokenTableOwed, process: tokenTableStoreAlone, owes: true},
	{name: "a person keeps typing new such addresses", markdown: tokenTableOwed, owes: true, keepsTyping: true},
	{name: "settled", markdown: tokenTableOwed, settled: true},
}

// tokenTableColumn is an event of the table: run arranges the rooms it needs in row's state and
// fails unless the event's answer names the tree the table says.
type tokenTableColumn struct {
	name string
	run  func(t *testing.T, row tokenTableRow)
}

var tokenTableColumns = []tokenTableColumn{
	// A read of the text and its token (GET /text), and with each block's token
	// (GET /text?blocks=true): a room that owes settles first and answers the settled token; any
	// other answers the room's token and runs no settlement. The person who keeps typing gets at
	// most readSettleAttempts settlements, one warning, and an answer.
	{name: "GET text", run: func(t *testing.T, row tokenTableRow) {
		arrangeTokenTableRoom(t, row, true).requireReadAnswer(t, "the read of the text", false)
		arrangeTokenTableRoom(t, row, true).requireReadAnswer(t, "the read of the text with its blocks", true)
	}},
	// A read of the blocks (GET /artifacts/{id}/blocks, Blocks), each with the token a block
	// precondition passes, as the read of the text.
	{name: "GET blocks", run: func(t *testing.T, row tokenTableRow) {
		arrangeTokenTableRoom(t, row, true).requireBlocksAnswer(t)
	}},
	// An agent's edit with operations, which repairs its fork first where the room owes, and
	// answers the token of the tree it stores.
	{name: "an edit with operations", run: func(t *testing.T, row tokenTableRow) {
		room := arrangeTokenTableRoom(t, row, true)
		room.typeThroughReads(t)
		outcome, err := joinedApplyOps(room.service, room.artifactID, []model.EditOp{{Op: "replace", Find: "First.", With: "First, again."}}, tokenBoundaryWriter, nil)
		if err != nil {
			t.Fatalf("the edit was refused: %v", err)
		}
		room.requireNamesTree(t, "the edit", outcome.Token)
		room.requireTokenStands(t, "the edit", outcome.Token)
	}},
	// An edit with no operation, which answers the document's token as the next edit's
	// precondition, the room's repair given first where it owes one.
	{name: "an edit with none", run: func(t *testing.T, row tokenTableRow) {
		room := arrangeTokenTableRoom(t, row, true)
		room.typeThroughReads(t)
		outcome, err := joinedApplyOps(room.service, room.artifactID, nil, tokenBoundaryWriter, nil)
		if err != nil {
			t.Fatalf("the edit with no operation was refused: %v", err)
		}
		room.requireNamesTree(t, "the edit with no operation", outcome.Token)
		room.requireTokenStands(t, "the edit with no operation", outcome.Token)
	}},
	// An edit refused on a stale document precondition, with operations or none, names the token
	// the document holds once every settlement has run, and an edit under it is applied, before
	// that settlement (the token that edit answers then stands) and after it.
	{name: "an edit refused on a stale precondition", run: func(t *testing.T, row tokenTableRow) {
		stale := tokenOfMarkdown(t, "Another document altogether.\n")
		for _, edit := range []struct {
			name string
			ops  []model.EditOp
		}{
			{name: "an edit", ops: []model.EditOp{{Op: "replace", Find: "First.", With: "First, again."}}},
			{name: "an edit with no operation"},
		} {
			for _, settledFirst := range []bool{false, true} {
				room := arrangeTokenTableRoom(t, row, true)
				room.typeThroughReads(t)
				_, err := joinedApplyOps(room.service, room.artifactID, edit.ops, tokenBoundaryWriter, &model.EditPrecondition{Document: stale})
				var refused *ErrPreconditionFailed
				if !errors.As(err, &refused) || refused.CurrentDocument == "" {
					t.Fatalf("%s under a stale token = %v, want a refusal naming the current token", edit.name, err)
				}
				what := "the refusal of " + edit.name
				if settledFirst {
					room.requireTokenStands(t, what, refused.CurrentDocument)
					continue
				}
				later := []model.EditOp{{Op: "insert", After: "end", Markdown: "A later paragraph.\n"}}
				outcome, err := joinedApplyOps(room.service, room.artifactID, later, tokenBoundaryWriter, &model.EditPrecondition{Document: refused.CurrentDocument})
				if err != nil {
					t.Fatalf("an edit under the token %s named was refused: %v", what, err)
				}
				what = "the edit under the token " + what + " named"
				room.requireNamesTree(t, what, outcome.Token)
				room.requireTokenStands(t, what, outcome.Token)
			}
		}
	}},
	// An agent reads the text and its token (GET /text) and uploads its change of that text naming
	// the token: the upload is applied, and the settlement after it leaves what it stored.
	{name: "an upload under a read token", run: func(t *testing.T, row tokenTableRow) {
		room := arrangeTokenTableRoom(t, row, true)
		room.typeThroughReads(t)
		ctx := context.Background()
		markdown, token, err := room.service.TextWithToken(ctx, room.artifactID)
		if err != nil {
			t.Fatalf("read the document's text and token: %v", err)
		}
		upload := strings.Replace(markdown, "First.", "First, uploaded.", 1)
		if upload == markdown {
			t.Fatalf("the read answered %q, which holds no \"First.\" for the upload to change", markdown)
		}
		canonical, err := joinedReplaceTextNaming(room.service, room.artifactID, upload, tokenBoundaryWriter, &model.EditPrecondition{Document: token})
		if err != nil {
			t.Fatalf("an upload under the token the read answered was refused: %v", err)
		}
		waitForDocumentText(t, room.service, room.artifactID, canonical)
		room.settleAll(t)
		text, read, err := room.service.TextWithToken(ctx, room.artifactID)
		if err != nil {
			t.Fatalf("read the document after the upload: %v", err)
		}
		if text != canonical {
			t.Errorf("the document reads %q once every settlement has run, where the upload stored %q", text, canonical)
		}
		if row.owes || row.settled {
			requireBaseLinks(t, "the document after the upload", room.tree(t))
		}
		room.requireEditUnder(t, "the read after the upload", read)
	}},
	// A snapshot and a named version, each holding the document's tree, its token the one a read
	// then answers, which stands.
	{name: "a snapshot or a named version", run: func(t *testing.T, row tokenTableRow) {
		for _, version := range []struct {
			name  string
			write func(ctx context.Context, service *Service, artifactID string) (VersionResult, error)
		}{
			{name: "a snapshot", write: func(ctx context.Context, service *Service, artifactID string) (VersionResult, error) {
				return service.SnapshotVersion(ctx, artifactID, tokenBoundaryWriter)
			}},
			{name: "a named version", write: func(ctx context.Context, service *Service, artifactID string) (VersionResult, error) {
				return service.NamedVersion(ctx, artifactID, "Named before the settlement", tokenBoundaryWriter)
			}},
		} {
			room := arrangeTokenTableRoom(t, row, true)
			room.typeThroughReads(t)
			room.requireVersionNamesTree(t, version.name, func(ctx context.Context) (VersionResult, error) {
				return version.write(ctx, room.service, room.artifactID)
			})
		}
	}},
	// The snapshot the anchor route takes after a comment's quote (MarkQuote), after a comment's
	// mark_id (JoinWrite), and after a comment's margin record (ProjectMark), as a version.
	{name: "MarkQuote, JoinWrite, ProjectMark", run: func(t *testing.T, row tokenTableRow) {
		record := MarkRecord{Kind: "comment", By: ActorRef(tokenBoundaryWriter), CreatedAt: "2026-11-19T00:00:00Z", Text: "About this."}
		for _, mark := range []struct {
			name  string
			write func(ctx context.Context, service *Service, artifactID string) error
		}{
			{name: "a snapshot after a comment's quote (MarkQuote)", write: func(ctx context.Context, service *Service, artifactID string) error {
				_, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: "c1", By: tokenBoundaryWriter}, "First.", nil)
				return err
			}},
			{name: "a snapshot after a comment's mark (JoinWrite)", write: func(ctx context.Context, service *Service, artifactID string) error {
				return service.JoinWrite(ctx, artifactID)
			}},
			{name: "a snapshot after a margin record (ProjectMark)", write: func(ctx context.Context, service *Service, artifactID string) error {
				return service.ProjectMark(ctx, artifactID, "c1", record, tokenBoundaryWriter)
			}},
		} {
			room := arrangeTokenTableRoom(t, row, true)
			room.typeThroughReads(t)
			room.requireVersionNamesTree(t, mark.name, func(ctx context.Context) (VersionResult, error) {
				ctx = WithCommentMarks(ctx)
				if err := mark.write(ctx, room.service, room.artifactID); err != nil {
					return VersionResult{}, err
				}
				return room.service.SnapshotVersion(ctx, room.artifactID, tokenBoundaryWriter)
			})
		}
	}},
	// A read at a past time (as_of), which answers the newest version then from the store, as
	// api's versionAtTheCut reads it, rendered by docs.VersionRenderingBlocks: it answers the
	// stored version and runs no settlement, owed or not.
	{name: "an as-of read", run: func(t *testing.T, row tokenTableRow) {
		room := arrangeTokenTableRoom(t, row, true)
		room.typeThroughReads(t)
		versions, pending := room.versionsAndPending(t)
		before := room.tree(t)
		markdown := latestVersionMarkdown(t, room.service, room.artifactID)
		rendered, _, err := VersionRenderingBlocks(markdown)
		if err != nil {
			t.Fatalf("read the newest version's blocks: %v", err)
		}
		if rendered != markdown {
			t.Errorf("the read at a past time answers %q, where the version stores %q", rendered, markdown)
		}
		if latest, owed := room.versionsAndPending(t); latest != versions || owed != pending {
			t.Errorf("the read at a past time moved the latest version from %d to %d and the owed settlement from %t to %t", versions, latest, pending, owed)
		}
		if after := room.tree(t); !after.EqualWithBlockIDs(before) {
			t.Errorf("the read at a past time changed the document from %s to %s", linkSummary(before), linkSummary(after))
		}
	}},
}

// decodeCapColumn is the event of uploadsPastTheDecodeCap.
const decodeCapColumn = "an upload past the decode cap"

// uploadsPastTheDecodeCap runs the table's column of uploads past the decode cap, a row after
// another, over one ballast (decodeCapBallast) built for the first row that runs: an upload whose
// live state would pass the cap rebuilds the document's history from the tree the upload stores,
// its own tiers (pmdoc.ParseWritten) whatever the room owed, and answers that tree's token, which
// stands. An upload's rebuild needs every room of the document closed (rebuildUpload), and a
// room's last browser leaving runs its settlement (settleLastPeer), so each row is typed by a
// peer's edit with no browser connected (arrangeTokenTableRoom), and every room of the document
// is closed before the upload: the record that owes the settlement stays.
func uploadsPastTheDecodeCap(t *testing.T) {
	t.Helper()
	var ballast []byte
	for _, row := range tokenTableRows {
		t.Run(row.name+"/"+decodeCapColumn, func(t *testing.T) {
			if ballast == nil {
				ballast = decodeCapBallast(t)
			}
			room := arrangeTokenTableRoom(t, row, false)
			room.typeThroughReads(t)
			ctx := context.Background()
			for _, service := range room.services() {
				if service.srv.GetDoc(room.artifactID) == nil {
					continue
				}
				if err := service.Evict(ctx, room.artifactID); err != nil {
					t.Fatalf("close a room of the document: %v", err)
				}
			}
			appendUpdates(t, NewPgVersioned(room.database), room.artifactID, ballast)
			versions := latestVersionNumber(t, room.service, room.artifactID)
			var written WrittenText
			if err := joinedWrite(room.service, func(ctx context.Context) (err error) {
				written, err = WriteDocumentText(ctx, room.service, room.artifactID, tokenTableUpload, model.Actor{Kind: "user", ID: "alice"}, nil, false, nil)
				return err
			}); err != nil {
				t.Fatalf("the upload past the decode cap was refused: %v", err)
			}
			if history := historyCountOf(t, room.service, room.artifactID); history.rows != 1 {
				t.Fatalf("the stored history holds %d updates after the upload, want the one its rebuild seeded", history.rows)
			}
			if latest := latestVersionNumber(t, room.service, room.artifactID); latest != versions+1 || latestVersionMarkdown(t, room.service, room.artifactID) != written.Markdown {
				t.Errorf("the latest version after the upload is %d, want %d holding the upload's markdown", latest, versions+1)
			}
			stored := persistedProofTree(t, room.database, room.artifactID)
			want, _, err := pmdoc.ParseWritten(tokenTableUpload, nil)
			if err != nil {
				t.Fatalf("the upload's own reading: %v", err)
			}
			if !stored.Equal(want) {
				t.Errorf("the rebuilt history holds %.600s, where the upload's own tiers read it as %.600s", linkSummary(stored), linkSummary(want))
			}
			requireBaseLinks(t, "the rebuilt document", stored)
			versionToken := latestVersionToken(t, room.service, room.artifactID)
			if now := treeToken(t, stored); versionToken != now {
				t.Errorf("the upload's version stored the token %s, where the rebuilt document's tree has %s", versionToken, now)
			}
			room.requireTokenStands(t, "the upload past the decode cap", versionToken)
		})
	}
}

// tokenTableUploadParagraphs is how many paragraphs tokenTableUpload holds past its first three:
// at three items or more each, past the room decodeCapBallast leaves under the cap.
const tokenTableUploadParagraphs = 4096

// tokenTableUpload is the upload past the decode cap: both of unwritableAddresses, which the
// upload's own tiers store with the base's link on laterAddress, and tokenTableUploadParagraphs
// paragraphs more.
var tokenTableUpload = "First, uploaded.\n\n" + unwritableAddresses[0] + "\n\n" + unwritableAddresses[1] + "\n\n" +
	strings.Repeat("Filler.\n\n", tokenTableUploadParagraphs)

// decodeCapBallastItems is how many items decodeCapBallast holds: 8,192 fewer than the decode cap
// (maxUpdateItems), so a stored history holding it and its document's few hundred items still
// loads, and tokenTableUpload's items take the live state over it past the cap.
const decodeCapBallastItems = maxUpdateItems - 8192

// decodeCapBallast is one update of a client of its own, 7, that holds decodeCapBallastItems
// items under a root no reader of the document reads, one character each, every one written before
// the one before it so that none merges with another. Appended to a document's history it takes
// that history to within a few thousand items of the decode cap and leaves its tree as it was, as
// the items a hundred whole versions deleted do (TestAnUploadPastTheDecodeCapRebuildsTheDocument),
// for one document of that many items, built once.
func decodeCapBallast(t *testing.T) []byte {
	t.Helper()
	doc := crdt.New(crdt.WithClientID(7))
	text := doc.GetText("decode-cap-ballast")
	const batch = 1 << 16
	for written := 0; written < decodeCapBallastItems; written += batch {
		doc.Transact(func(txn *crdt.Transaction) {
			for range min(batch, decodeCapBallastItems-written) {
				text.Insert(txn, 0, "x", nil)
			}
		})
	}
	update := crdt.EncodeStateAsUpdateV1(doc, nil)
	if items, ok := updateItems(update); !ok || items != decodeCapBallastItems {
		t.Fatalf("the ballast holds %d items (one client %t), want %d", items, ok, decodeCapBallastItems)
	}
	return update
}

// tokenTableRoom is a document in one of the table's room states (arrangeTokenTableRoom): service
// is the process each event runs on, other the second process over the same database where the
// row has one, browser the person's browser where the person typed in one, and logs what the
// processes logged at warning level and above.
type tokenTableRoom struct {
	row        tokenTableRow
	service    *Service
	other      *Service
	database   *store.Store
	artifactID string
	browser    *docstest.Peer
	logs       *storetest.LockedLog
}

// arrangeTokenTableRoom is a document seeded "First.\n" and settled, over which a person typed
// row's markdown, in the room state row names. bySocket types it in a browser connected to the
// room (typeAsBrowser); otherwise a peer's edit gives the room the same tree with no browser
// connected (editAsPeer), so the room can close with no last browser's settlement. Every process
// settles an hour on, so a settlement runs only where the row or the event runs it. It fails
// unless the document is then in row's state.
func arrangeTokenTableRoom(t *testing.T, row tokenTableRow, bySocket bool) tokenTableRoom {
	t.Helper()
	ctx := context.Background()
	typed, err := pmdoc.Parse(row.markdown)
	if err != nil {
		t.Fatalf("Parse(%q): %v", row.markdown, err)
	}
	logs, logger := testLogger(slog.LevelWarn)
	room := tokenTableRoom{row: row, logs: logs}
	switch row.process {
	case tokenTableHere:
		room.service, room.artifactID = newTestServiceTo(t, logger)
		room.service.settle = time.Hour
		room.database = room.service.store
		seedServiceText(t, room.service, room.artifactID, "First.\n")
		settleCurrentGeneration(t, room.service, room.artifactID)
		room.browser = room.typeOn(t, room.service, "", typed, bySocket)
	case tokenTableElsewhere:
		pair := newSeededProcessPairTo(t, "First.\n", logger)
		room.service, room.other, room.database, room.artifactID = pair.taskA, pair.taskB, pair.database, pair.artifactID
		settleCurrentGeneration(t, room.service, room.artifactID)
		if err := room.service.warmLiveDocument(ctx, room.artifactID); err != nil {
			t.Fatalf("load task A's room: %v", err)
		}
		room.browser = room.typeOn(t, room.other, pair.serverB.URL, typed, bySocket)
		if !roomBehind(t, room.service, room.artifactID) {
			t.Fatal("task A's room stands at the head after the typing on task B, so nothing here is tested")
		}
	case tokenTableStoreAlone:
		room.service, room.artifactID = newTestServiceTo(t, logger)
		room.service.settle = time.Hour
		room.database = room.service.store
		room.other = newTestServiceOnTo(t, room.database, logger)
		room.other.settle = time.Hour
		seedServiceText(t, room.service, room.artifactID, "First.\n")
		settleCurrentGeneration(t, room.service, room.artifactID)
		if err := room.service.Evict(ctx, room.artifactID); err != nil {
			t.Fatalf("close the event's process's room: %v", err)
		}
		room.typeOn(t, room.other, "", typed, false)
		if err := room.other.Evict(ctx, room.artifactID); err != nil {
			t.Fatalf("close the second process's room: %v", err)
		}
		if room.other.srv.GetDoc(room.artifactID) != nil {
			t.Fatal("the second process still holds a room of the document, so nothing here is tested")
		}
	}
	if row.settled {
		room.settleAll(t)
		requireBaseLinks(t, "the settled document", room.tree(t))
		return room
	}
	if _, href := runHolding(room.tree(t), laterAddress); row.owes && href != "" {
		t.Fatalf("the document links %s already, where the person typed it unlinked", laterAddress)
	}
	if row.process != tokenTableHere {
		if resident := room.service.srv.GetDoc(room.artifactID) != nil; resident != (row.process == tokenTableElsewhere) {
			t.Fatalf("the event's process holds a room of the document = %t, so nothing here is tested", resident)
		}
		if room.service.owesSettlement(room.artifactID) {
			t.Fatal("the event's process's record owes the document a settlement, so nothing here is tested")
		}
		if owed, err := settlementPending(ctx, room.database.Pool, room.artifactID); err != nil || !owed {
			t.Fatalf("the store owes the document a settlement = %t (%v), want true after the typing", owed, err)
		}
	}
	return room
}

// typeOn gives service's room typed as a person's typing or paste reaches it: in a browser
// connected to serverURL (service's own server where it is ""), which it returns, where bySocket,
// and otherwise by a peer's edit with no browser connected. It returns once service's appends of
// it have landed.
func (room tokenTableRoom) typeOn(t *testing.T, service *Service, serverURL string, typed *pmdoc.Node, bySocket bool) *docstest.Peer {
	t.Helper()
	var browser *docstest.Peer
	if bySocket {
		if serverURL == "" {
			serverURL = newTestServer(t, service).URL
		}
		browser = connectBrowser(t, serverURL, room.artifactID, "bob")
		typeAsBrowser(t, service, room.artifactID, browser, typed)
	} else {
		if err := service.warmLiveDocument(context.Background(), room.artifactID); err != nil {
			t.Fatalf("load the document's room: %v", err)
		}
		editAsPeer(t, service, room.artifactID, func(*pmdoc.Node) *pmdoc.Node { return typed })
	}
	waitForLandedAppends(t, service, room.artifactID)
	return browser
}

// typeMore is the person typing on: the event's process's room takes typed as typeOn gave it the
// first tree, with no wait for its appends, since the person types while a settlement runs.
func (room tokenTableRoom) typeMore(t *testing.T, typed *pmdoc.Node) {
	t.Helper()
	if room.browser != nil {
		typeAsBrowser(t, room.service, room.artifactID, room.browser, typed)
		return
	}
	editAsPeer(t, room.service, room.artifactID, func(*pmdoc.Node) *pmdoc.Node { return typed })
}

// readWhileTyping runs read, a read that answers the document's token, while the person keeps
// typing: once each settlement it runs has read the tree it versions (afterSettleVersionRead), the
// person types one more paragraph holding an address the renderer cannot write. It fails unless
// the read ran one settlement or more and readSettleAttempts at most, and logged one line naming
// the room and the attempts.
func (room tokenTableRoom) readWhileTyping(t *testing.T, read func() error) {
	t.Helper()
	var typed atomic.Int32
	room.service.afterSettleVersionRead = func(artifactID string) {
		if artifactID != room.artifactID {
			return
		}
		more := typed.Add(1)
		markdown := room.row.markdown + "\n" + strings.Repeat(unwritableAddresses[0]+"\n\n", int(more))
		tree, err := pmdoc.Parse(markdown)
		if err != nil {
			t.Errorf("Parse(%q): %v", markdown, err)
			return
		}
		room.typeMore(t, tree)
	}
	err := read()
	room.service.afterSettleVersionRead = nil
	if err != nil {
		t.Fatalf("the read while the person keeps typing: %v", err)
	}
	if ran := typed.Load(); ran < 1 || ran > readSettleAttempts {
		t.Errorf("the read ran %d settlements that the person typed after, want between 1 and %d", ran, readSettleAttempts)
	}
	lines := room.logs.Lines("email links still do not read back after its settlements")
	if strings.Count(lines, "\n") != 1 || !strings.Contains(lines, "room="+room.artifactID) || !strings.Contains(lines, "attempts=3") {
		t.Errorf("the read logged %q, want one line naming room=%s and attempts=3", lines, room.artifactID)
	}
}

// typeThroughReads is, for the row whose person keeps typing, a read of the document's text while
// they type (readWhileTyping), which leaves the room as the last typing left it, owing again: the
// state each event of that row but the reads then meets.
func (room tokenTableRoom) typeThroughReads(t *testing.T) {
	t.Helper()
	if !room.row.keepsTyping {
		return
	}
	room.readWhileTyping(t, func() error {
		_, _, err := room.service.TextWithToken(context.Background(), room.artifactID)
		return err
	})
}

// requireReadAnswer reads the document's text and token, with each block's token where
// withBlocks, on the event's process, and fails unless the read settled first where the room owes
// and ran no settlement where it does not, and answered the token of the document's tree then,
// which stands with each block's token. For the person who keeps typing, it fails unless the read
// bounded its settlements (readWhileTyping) and answered the room as the last typing left it.
func (room tokenTableRoom) requireReadAnswer(t *testing.T, what string, withBlocks bool) {
	t.Helper()
	ctx := context.Background()
	var token string
	var blocks map[string]string
	read := func() error {
		var err error
		if !withBlocks {
			_, token, err = room.service.TextWithToken(ctx, room.artifactID)
			return err
		}
		var listed []model.ArtifactBlock
		_, token, listed, err = room.service.TextWithTokenAndBlocks(ctx, room.artifactID)
		blocks = blockTokens(listed)
		return err
	}
	if room.row.keepsTyping {
		room.readWhileTyping(t, read)
		if now := treeToken(t, room.tree(t)); token != now {
			t.Errorf("%s answered the token %s, where the room as the last typing left it has %s", what, token, now)
		}
		return
	}
	versions, pending := room.versionsAndPending(t)
	if err := read(); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	room.requireSettledIfOwed(t, what, versions, pending)
	room.requireNamesTree(t, what, token)
	if withBlocks {
		room.settleAll(t)
		_, _, settled, err := room.service.TextWithTokenAndBlocks(ctx, room.artifactID)
		if err != nil {
			t.Fatalf("read the settled document's blocks: %v", err)
		}
		if settledTokens := blockTokens(settled); !maps.Equal(blocks, settledTokens) {
			t.Errorf("%s answered the block tokens %v, and the settled document's are %v", what, blocks, settledTokens)
		}
	}
	room.requireTokenStands(t, what, token)
}

// requireBlocksAnswer reads the document's blocks on the event's process (Blocks), and fails
// unless the read settled first where the room owes and ran no settlement where it does not, and
// answered the blocks of the document's tree then, each with the token it has once every
// settlement has run, which an edit guarded by it passes. For the person who keeps typing, it
// fails unless the read bounded its settlements (readWhileTyping) and answered the blocks of the
// room as the last typing left it.
func (room tokenTableRoom) requireBlocksAnswer(t *testing.T) {
	t.Helper()
	const what = "the read of the blocks"
	ctx := context.Background()
	var blocks []model.ArtifactBlock
	read := func() error {
		var err error
		blocks, err = room.service.Blocks(ctx, room.artifactID)
		return err
	}
	if room.row.keepsTyping {
		room.readWhileTyping(t, read)
		requireBlocksOf(t, what, blocks, room.tree(t))
		return
	}
	versions, pending := room.versionsAndPending(t)
	if err := read(); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	room.requireSettledIfOwed(t, what, versions, pending)
	tree := room.tree(t)
	if room.row.owes || room.row.settled {
		requireBaseLinks(t, "the document after "+what, tree)
	}
	requireBlocksOf(t, what, blocks, tree)
	if len(blocks) == 0 {
		return
	}
	// An edit guarded by the token of the block the person typed last, which holds laterAddress
	// where the room owed it, inserting after that block.
	guard := blocks[len(blocks)-1]
	edit := []model.EditOp{{Op: "insert", After: "block:" + guard.ID, Markdown: "A later paragraph.\n"}}
	precondition := model.EditPrecondition{Blocks: []model.EditBlockPrecondition{{ID: guard.ID, Token: guard.Token}}}
	if _, err := joinedApplyOps(room.service, room.artifactID, edit, tokenBoundaryWriter, &precondition); err != nil {
		t.Errorf("an edit guarded by the block token %s answered was refused: %v", what, err)
	}
	room.settleAll(t)
	settled, err := room.service.Blocks(ctx, room.artifactID)
	if err != nil {
		t.Fatalf("read the settled document's blocks: %v", err)
	}
	settledTokens := blockTokens(settled)
	for _, block := range blocks {
		if settledTokens[block.ID] != block.Token {
			t.Errorf("%s answered the token %s for block %s, and the settled document's is %q", what, block.Token, block.ID, settledTokens[block.ID])
		}
	}
}

// requireBlocksOf fails unless blocks, which what answered, are tree's blocks, each with that
// block's token.
func requireBlocksOf(t *testing.T, what string, blocks []model.ArtifactBlock, tree *pmdoc.Node) {
	t.Helper()
	_, held, err := documentBlocks(tree)
	if err != nil {
		t.Fatalf("the blocks of the document's tree: %v", err)
	}
	if answered, now := blockTokens(blocks), blockTokens(held); len(blocks) == 0 || !maps.Equal(answered, now) {
		t.Errorf("%s answered the block tokens %v, where the document's tree has %v", what, answered, now)
	}
}

// requireSettledIfOwed fails unless what, a read, ran a settlement before it answered where the
// room owes, and none where it does not: it moved the latest version from versions where the room
// owes, and left it and whether the store owes a settlement (pending) as they were otherwise.
func (room tokenTableRoom) requireSettledIfOwed(t *testing.T, what string, versions int, pending bool) {
	t.Helper()
	latest, owed := room.versionsAndPending(t)
	switch {
	case room.row.owes && latest == versions:
		t.Errorf("%s ran no settlement before it answered: the latest version is still %d", what, latest)
	case !room.row.owes && (latest != versions || owed != pending):
		t.Errorf("%s ran a settlement: it moved the latest version from %d to %d and the owed settlement from %t to %t", what, versions, latest, pending, owed)
	}
}

// requireVersionNamesTree runs write, a version's write, in a joined transaction of its own, and
// fails unless the latest version then names the tree a read answers next, which settles first
// where the document owes (readBeforeAnswer), and whose token stands (requireTokenStands): the
// latest version's markdown reads back as the document's tree as the event's process then holds it
// (tokenTableRoom.tree), anchors aside, and a version write wrote stores that tree's token. Where
// write wrote none, as a snapshot writes none where the latest version holds the rendering
// (snapshotVersion), that version stores the token of the tree before the event's anchors, which
// no rendering writes, as at main.
func (room tokenTableRoom) requireVersionNamesTree(t *testing.T, what string, write func(ctx context.Context) (VersionResult, error)) {
	t.Helper()
	var version VersionResult
	if err := joinedWrite(room.service, func(ctx context.Context) error {
		var err error
		version, err = write(ctx)
		return err
	}); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	markdown, versionToken := latestVersionMarkdown(t, room.service, room.artifactID), latestVersionToken(t, room.service, room.artifactID)
	_, read, err := room.service.TextWithToken(context.Background(), room.artifactID)
	if err != nil {
		t.Fatalf("read the document's token after %s: %v", what, err)
	}
	room.requireNamesTree(t, "the read after "+what, read)
	tree := room.tree(t)
	requireReadsBackAs(t, "the latest version after "+what, markdown, pmdoc.StripAnchorMarks(tree))
	switch {
	case version.Wrote && versionToken != read:
		t.Errorf("the version %s wrote stored the token %s, where a read after it answers %s", what, versionToken, read)
	case !version.Wrote && versionToken != treeToken(t, pmdoc.StripAnchorMarks(tree)):
		t.Errorf("the latest version, which %s wrote none over, stored the token %s, where the document's tree, anchors aside, has %s", what, versionToken, treeToken(t, pmdoc.StripAnchorMarks(tree)))
	}
	room.requireTokenStands(t, what, read)
}

// requireNamesTree fails unless token, which what answered, is the token of the document's tree as
// the event's process holds it now (tokenTableRoom.tree), and unless that tree holds the base's
// link on laterAddress where the room owed it or was settled.
func (room tokenTableRoom) requireNamesTree(t *testing.T, what, token string) {
	t.Helper()
	tree := room.tree(t)
	if room.row.owes || room.row.settled {
		requireBaseLinks(t, "the document after "+what, tree)
	}
	if now := treeToken(t, tree); token != now {
		t.Errorf("%s answered the token %s, where the document's tree has %s", what, token, now)
	}
}

// requireTokenStands runs every process's settlement, and fails unless the document's token is
// then token, which what answered, and unless an edit under it is applied.
func (room tokenTableRoom) requireTokenStands(t *testing.T, what, token string) {
	t.Helper()
	room.settleAll(t)
	if room.row.owes || room.row.settled {
		requireBaseLinks(t, "the settled document", room.tree(t))
	}
	if settled := room.settledToken(t); settled != token {
		t.Errorf("%s answered the token %s, and the document's token once every settlement has run is %s", what, token, settled)
	}
	room.requireEditUnder(t, what, token)
}

// requireEditUnder fails unless an edit on the event's process under token, which what answered,
// is applied.
func (room tokenTableRoom) requireEditUnder(t *testing.T, what, token string) {
	t.Helper()
	later := []model.EditOp{{Op: "insert", After: "end", Markdown: "A later paragraph.\n"}}
	if _, err := joinedApplyOps(room.service, room.artifactID, later, tokenBoundaryWriter, &model.EditPrecondition{Document: token}); err != nil {
		t.Errorf("an edit under the token %s answered was refused: %v", what, err)
	}
}

// services is every process over the document: the event's, then the second where there is one.
func (room tokenTableRoom) services() []*Service {
	if room.other == nil {
		return []*Service{room.service}
	}
	return []*Service{room.service, room.other}
}

// settleAll runs each process's settlement of the document, and fails if one failed its room.
func (room tokenTableRoom) settleAll(t *testing.T) {
	t.Helper()
	for _, service := range room.services() {
		settleCurrentGeneration(t, service, room.artifactID)
		if err := service.roomFailure(room.artifactID); err != nil {
			t.Fatalf("a settlement failed its room: %v", err)
		}
	}
}

// tree is the document's tree as the event's process holds it: its room's where its room holds
// the typing, and the store's otherwise, which a read of it here would not load a room for.
func (room tokenTableRoom) tree(t *testing.T) *pmdoc.Node {
	t.Helper()
	if room.row.process == tokenTableHere {
		return liveTree(t, room.service, room.artifactID)
	}
	return persistedProofTree(t, room.database, room.artifactID)
}

// settledToken is the document's token once every settlement has run: the one an edit with no
// operation answers where the event's process's room holds the document, and the stored tree's
// otherwise.
func (room tokenTableRoom) settledToken(t *testing.T) string {
	t.Helper()
	if room.row.process == tokenTableHere {
		return documentToken(t, room.service, room.artifactID)
	}
	return treeToken(t, persistedProofTree(t, room.database, room.artifactID))
}

// versionsAndPending is the document's latest version number and whether the store owes it a
// settlement.
func (room tokenTableRoom) versionsAndPending(t *testing.T) (int, bool) {
	t.Helper()
	owed, err := settlementPending(context.Background(), room.database.Pool, room.artifactID)
	if err != nil {
		t.Fatalf("read whether the document owes a settlement: %v", err)
	}
	return latestVersionNumber(t, room.service, room.artifactID), owed
}

// treeToken is tree's document token.
func treeToken(t *testing.T, tree *pmdoc.Node) string {
	t.Helper()
	token, err := nodeToken(tree)
	if err != nil {
		t.Fatalf("the document token of %s: %v", linkSummary(tree), err)
	}
	return token
}

// requireBaseLinks fails unless tree, what names, holds the base's reading of each run of
// laterAddress, one at least: the address alone in a text node under a link to it.
func requireBaseLinks(t *testing.T, what string, tree *pmdoc.Node) {
	t.Helper()
	linked, other := 0, 0
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "text" && strings.Contains(node.Text, laterAddress) {
			if node.Text == laterAddress && linkHref(node) == "mailto:"+laterAddress {
				linked++
			} else {
				other++
			}
		}
		return true
	})
	if linked == 0 || other > 0 {
		t.Errorf("%s holds %.800s, where the base links each %s whole", what, linkSummary(tree), laterAddress)
	}
}
