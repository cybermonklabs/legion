package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	ygws "github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	regionBlock         = ":::ask{#region urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
	transportBlock      = ":::ask{#transport urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- REST: Matches the platform.\n- gRPC: Streams.\n:::\n"
	otherTransportBlock = ":::ask{#transport urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- NATS: Already deployed.\n- Kafka: Durable.\n:::\n"
	freshBlock          = ":::ask{#fresh urgency=\"med\" multiple=\"false\"}\nShould the copy ask this?\n:::\n"
)

// If this test fails because it is brittle, delete it.
func TestWritingIssueAskStatesReachesTheAsksBlocksAndTheirCopiesAlone(t *testing.T) {
	t.Parallel()
	service, original := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, original, "Context\n\n"+regionBlock+"\n"+transportBlock+"\n"+shipBlock)
	settleCurrentGeneration(t, service, original)
	region := blockAskOn(t, service, original, "region")
	transport := blockAskOn(t, service, original, "transport")
	ship := blockAskOn(t, service, original, "ship")
	answerAskOnItsNode(t, service, ship.ID, model.AskAnswer{User: "alice", Selected: []string{"Yes"}, At: time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)})

	copied := createIssueDocument(t, service.store, 1, "# Copy")
	seedServiceText(t, service, copied, "Context\n\n"+regionBlock+"\n"+otherTransportBlock+"\n"+shipBlock)
	settleCurrentGeneration(t, service, copied)
	if count := asksOn(t, service, copied); count != 1 {
		t.Fatalf("the copy opened %d asks, want one, its own transport question", count)
	}
	requireCopiedStates(t, service, copied,
		`#region state="open" `+copiedFrom(t, service, region.ID, original)+"\n",
		`#ship state="answered" answered_by="alice" answered_at="2026-10-08T12:00:00Z" selected=["Yes"] `+copiedFrom(t, service, ship.ID, original)+"\n",
		`#transport state="open"`+"\n")
	regionCopy := `:::ask{#region urgency="med" multiple="false" ` + copiedFrom(t, service, region.ID, original) + `}`
	regionCopyResolved := strings.Replace(regionCopy, ` copied_from=`, ` state="resolved" copied_from=`, 1)
	live := documentText(t, service, copied)
	for _, opener := range []string{
		regionCopy,
		`:::ask{#ship urgency="med" multiple="false" state="answered" answered_by="alice" answered_at="2026-10-08T12:00:00Z" ` + copiedFrom(t, service, ship.ID, original) + `}`,
		`:::ask{#transport urgency="med" multiple="false"}`,
	} {
		if !strings.Contains(live, opener) {
			t.Fatalf("the copy's live document lacks %q:\n%s", opener, live)
		}
	}
	asker := model.Actor{Kind: "session", ID: "fresh-asking-session"}
	writeThroughLedger(t, service, copied, asker, freshBlock, withoutVersion)
	writeBlockState(t, service, copied, "fresh", pmdoc.AskStateResolved)

	originalBefore := documentText(t, service, original)
	copiedBefore := documentText(t, service, copied)
	versionsBefore := documentVersions(t, service, original, copied)
	closer := model.Actor{Kind: "user", ID: "carol"}
	withdrawn := []model.Ask{withdrawnAsk(region, closer), withdrawnAsk(transport, closer)}

	writeIssueAskStates(t, service, withdrawn, closer, nil)
	originalWant := strings.NewReplacer(
		`:::ask{#region urgency="med" multiple="false"}`, `:::ask{#region urgency="med" multiple="false" state="resolved"}`,
		`:::ask{#transport urgency="med" multiple="false"}`, `:::ask{#transport urgency="med" multiple="false" state="resolved"}`,
	).Replace(originalBefore)
	copiedWant := strings.Replace(copiedBefore, regionCopy, regionCopyResolved, 1)
	if originalWant == originalBefore || copiedWant == copiedBefore {
		t.Fatalf("the documents lack the blocks this test withdraws:\n%s\n%s", originalBefore, copiedBefore)
	}
	requireText(t, service, original, originalWant)
	requireText(t, service, copied, copiedWant)

	writeIssueAskStates(t, service, withdrawn, closer, &LateStates{})
	freshResolved := `:::ask{#fresh urgency="med" multiple="false" state="resolved"}`
	if !strings.Contains(copiedWant, freshResolved) {
		t.Fatalf("the copy lacks the unindexed block holding a state:\n%s", copiedWant)
	}
	copiedWant = strings.Replace(copiedWant, freshResolved, `:::ask{#fresh urgency="med" multiple="false"}`, 1)
	requireText(t, service, original, originalWant)
	requireText(t, service, copied, copiedWant)

	if count := asksOn(t, service, copied); count != 1 {
		t.Fatalf("the copy holds %d asks after the writes, want its one", count)
	}
	if versions := documentVersions(t, service, original, copied); !reflect.DeepEqual(versions, versionsBefore) {
		t.Fatalf("the writes changed the stored versions:\n%v\nwant\n%v", versions, versionsBefore)
	}
	if pending := pendingAuthorRows(t, service.store, original); len(pending) != 0 {
		t.Fatalf("the original's pending authors = %+v, want none", pending)
	}
	if pending := pendingAuthorRows(t, service.store, copied); !reflect.DeepEqual(pending, []model.Actor{asker}) {
		t.Fatalf("the copy's pending authors = %+v, want %+v alone", pending, asker)
	}
}

// If this test fails because it is brittle, delete it.
func TestWritingIssueAskStatesWritesTheFirstOfTwoBlocksUnderAnAsksID(t *testing.T) {
	t.Parallel()
	service, original := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, original, "Context\n\n"+regionBlock)
	settleCurrentGeneration(t, service, original)
	region := blockAskOn(t, service, original, "region")
	appendLiveBlock(t, service, original, regionBlock)
	pastedBefore := documentText(t, service, original)
	if count := strings.Count(pastedBefore, ":::ask{#region "); count != 2 {
		t.Fatalf("the document holds %d blocks under region, want the ask's and its pasted copy:\n%s", count, pastedBefore)
	}
	closer := model.Actor{Kind: "user", ID: "carol"}
	withdrawn := []model.Ask{withdrawnAsk(region, closer)}
	resolved := `:::ask{#region urgency="med" multiple="false" state="resolved"}`

	writeIssueAskStates(t, service, withdrawn, closer, nil)
	want := strings.Replace(pastedBefore, `:::ask{#region urgency="med" multiple="false"}`, resolved, 1)
	if want == pastedBefore {
		t.Fatalf("the document lacks the ask's open block:\n%s", pastedBefore)
	}
	requireText(t, service, original, want)

	writeIssueAskStates(t, service, withdrawn, closer, &LateStates{})
	requireText(t, service, original, want)
	if count := asksOn(t, service, original); count != 1 {
		t.Fatalf("the document holds %d asks after the writes, want its one", count)
	}
}

func appendLiveBlock(t *testing.T, service *Service, artifactID, markdown string) {
	t.Helper()
	pasted, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse the pasted block: %v", err)
	}
	err = service.srv.Apply(context.Background(), artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		fragment := doc.GetXmlFragment(fragmentName)
		tree, err := treeOf(doc)
		if err != nil {
			t.Errorf("read live tree: %v", err)
			return
		}
		tree.Children = append(tree.Children, pasted.Children...)
		transact(func(txn *crdt.Transaction) {
			if err := pmdoc.Update(txn, fragment, tree); err != nil {
				t.Errorf("paste the block: %v", err)
			}
		})
	})
	if err != nil {
		t.Fatalf("apply the paste: %v", err)
	}
}

func TestWritingIssueAskStatesLeavesTheLatestEditSourceAlone(t *testing.T) {
	t.Parallel()
	session := model.Actor{Kind: "session", ID: "late-asking-session"}
	closer := model.Actor{Kind: "user", ID: "carol"}
	editor := model.Actor{Kind: "user", ID: "erin"}
	for _, test := range []struct {
		name    string
		version ledgerWriteVersion
		edit    bool
		want    model.Actor
		pending []model.Actor
	}{
		{name: "the close's write alone", version: withoutVersion, want: session, pending: []model.Actor{session}},
		{name: "after the session's edit wrote its own version", version: withSnapshotVersion, want: session},
		{name: "after an edit in the same transaction", version: withoutVersion, edit: true, want: editor, pending: []model.Actor{session, editor}},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "Context\n\n"+regionBlock)
			settleCurrentGeneration(t, service, artifactID)
			region := blockAskOn(t, service, artifactID, "region")
			writeThroughLedger(t, service, artifactID, session, freshBlock, test.version)

			err := joinedWrite(service, func(ctx context.Context) error {
				tx, _ := txFromContext(ctx)
				if err := store.LockOwner(ctx, tx, store.IssueOwner("DOC-1")); err != nil {
					return fmt.Errorf("lock the issue: %w", err)
				}
				if test.edit {
					if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "Erin's paragraph.\n"}}, editor, nil); err != nil {
						return fmt.Errorf("apply the edit: %w", err)
					}
				}
				return service.WriteIssueAskStates(ctx, "DOC-1", []model.Ask{withdrawnAsk(region, closer)}, closer, &LateStates{})
			})
			if err != nil {
				t.Fatalf("write the close's ask states: %v", err)
			}
			requireLatestEditSource(t, service, artifactID, test.want)
			pending := pendingAuthorRows(t, service.store, artifactID)
			if len(pending) != len(test.pending) || slices.Contains(pending, closer) {
				t.Fatalf("pending authors = %+v, want %+v", pending, test.pending)
			}
			for _, author := range test.pending {
				if !slices.Contains(pending, author) {
					t.Fatalf("pending authors = %+v, want %+v", pending, test.pending)
				}
			}
		})
	}
}

func TestReopeningAnIssueRestoresTheLatestEditSourceOfARoomLoadedWhileClosed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		holdAppend bool
	}{
		{name: "the next load takes the row's source"},
		{name: "a load while the record still holds an append keeps the restored source", holdAppend: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			ctx := context.Background()
			seedServiceText(t, service, artifactID, "Context\n\n"+regionBlock)
			settleCurrentGeneration(t, service, artifactID)
			region := blockAskOn(t, service, artifactID, "region")
			session := model.Actor{Kind: "session", ID: "reopened-session"}
			writeThroughLedger(t, service, artifactID, session, freshBlock, withSnapshotVersion)
			closeTestIssue(t, service)
			closer := model.Actor{Kind: "user", ID: "carol"}
			writeIssueAskStates(t, service, []model.Ask{withdrawnAsk(region, closer)}, closer, &LateStates{})
			load := func(what string) {
				t.Helper()
				if err := service.srv.Apply(withOwnerVerified(ctx), artifactID, func(*crdt.Doc, func(func(*crdt.Transaction))) {}); err != nil && !errors.Is(err, ygws.ErrNoChanges) {
					t.Fatalf("load %s: %v", what, err)
				}
			}
			load("the closed issue's room")
			if service.srv.GetDoc(artifactID) == nil || !service.roomClosed(artifactID) {
				t.Fatal("the closed issue's room is not resident and flagged closed")
			}
			if row.holdAppend {
				state := service.room(artifactID)
				state.mu.Lock()
				state.durableAppends.Add(1)
				state.mu.Unlock()
				defer func() {
					state.mu.Lock()
					state.durableAppends.Add(-1)
					service.unlockState(artifactID, state)
				}()
			}

			reopenTestIssue(t, service)
			waitForNoLiveDocument(t, service, artifactID)
			load("the reopened issue's room")
			if service.roomClosed(artifactID) {
				t.Fatal("the reopened issue's room is flagged closed")
			}
			requireLatestEditSource(t, service, artifactID, session)
		})
	}
}

func TestASettlementAfterAReleasingCloseAndAReopenNamesTheLatestEditor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		version ledgerWriteVersion
	}{
		{name: "the session's edit still owed its version", version: withoutVersion},
		{name: "the session's edit already versioned", version: withSnapshotVersion},
	} {
		t.Run(row.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			ctx := context.Background()
			seedServiceText(t, service, artifactID, "Context\n\n"+regionBlock)
			settleCurrentGeneration(t, service, artifactID)
			region := blockAskOn(t, service, artifactID, "region")
			session := model.Actor{Kind: "session", ID: "reopened-session"}
			writeThroughLedger(t, service, artifactID, session, freshBlock, row.version)
			if service.srv.GetDoc(artifactID) == nil {
				t.Fatal("the edited document's room is not resident")
			}

			closer := model.Actor{Kind: "user", ID: "carol"}
			writeIssueAskStates(t, service, []model.Ask{withdrawnAsk(region, closer)}, closer, &LateStates{})
			closeTestIssue(t, service)
			waitFor(t, 30*time.Second, "the closed issue's room state to be released", func() bool {
				state := service.lockExistingState(artifactID)
				if state == nil {
					return true
				}
				service.unlockState(artifactID, state)
				return false
			})

			reopenTestIssue(t, service)
			reopener := model.Actor{Kind: "user", ID: "dave"}
			writeIssueAskStates(t, service, []model.Ask{region}, reopener, nil)
			versionsBefore := len(documentVersions(t, service, artifactID))
			if err := service.SettleIssueDocuments(poolguard.WithTransactionTracking(ctx), "DOC-1"); err != nil {
				t.Fatalf("settle the reopened issue's documents: %v", err)
			}

			if ask := blockAskOn(t, service, artifactID, "fresh"); ask.State != "open" || ask.Author != session {
				t.Fatalf("the settled block's ask is %s by %+v, want open by %+v", ask.State, ask.Author, session)
			}
			if row.version == withSnapshotVersion {
				return
			}
			if versions := len(documentVersions(t, service, artifactID)); versions != versionsBefore+1 {
				t.Fatalf("the settlement left %d versions, want %d: one more than before it", versions, versionsBefore+1)
			}
			if authors := latestVersionAuthors(t, service, artifactID); slices.Contains(authors, closer) || slices.Contains(authors, reopener) {
				t.Fatalf("the settlement's version lists %+v, want neither %+v nor %+v", authors, closer, reopener)
			}
			var eventActor model.Actor
			if err := service.store.Pool.QueryRow(ctx, `
				select actor from events where issue_key = 'DOC-1' and type = 'artifact.version' order by seq desc limit 1
			`).Scan(&eventActor); err != nil {
				t.Fatalf("read the settlement's version event: %v", err)
			}
			if eventActor != session {
				t.Fatalf("the settlement's version event names %+v, want %+v", eventActor, session)
			}
		})
	}
}

func requireLatestEditSource(t *testing.T, service *Service, artifactID string, want model.Actor) {
	t.Helper()
	ctx := context.Background()
	owed, lastActor, err := readOwedSettlement(ctx, service.store.Pool, artifactID)
	if err != nil || !owed || lastActor == nil || *lastActor != want {
		t.Fatalf("the pending settlement (owed %t, %v) names %+v, want %+v", owed, err, lastActor, want)
	}
	owedAuthors, err := readPendingAuthors(ctx, service.store.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the pending authors: %v", err)
	}
	durableLatest, err := readLastPerson(ctx, service.store.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the latest person sender: %v", err)
	}
	state := service.lockState(artifactID)
	credit := settlementAuthors(state, owedAuthors, lastActor, false, durableLatest, everyCredit)
	service.unlockState(artifactID, state)
	if credit.actor != want {
		t.Fatalf("settlement names %+v, want %+v", credit.actor, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestWritingIssueAskStatesReachesAClosedIssuesDocuments(t *testing.T) {
	t.Parallel()
	for _, resident := range []bool{true, false} {
		name := "no resident room"
		if resident {
			name = "a resident room flagged closed"
		}
		t.Run(name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			ctx := context.Background()
			seedServiceText(t, service, artifactID, "Context\n\n"+regionBlock)
			settleCurrentGeneration(t, service, artifactID)
			region := blockAskOn(t, service, artifactID, "region")
			before := documentText(t, service, artifactID)
			closeTestIssue(t, service)
			if resident {
				if err := service.srv.Apply(withOwnerVerified(ctx), artifactID, func(*crdt.Doc, func(func(*crdt.Transaction))) {}); err != nil && !errors.Is(err, ygws.ErrNoChanges) {
					t.Fatalf("load the closed issue's room: %v", err)
				}
				if service.srv.GetDoc(artifactID) == nil || !service.roomClosed(artifactID) {
					t.Fatal("the closed issue's room is not resident and flagged closed")
				}
			} else if service.srv.GetDoc(artifactID) != nil {
				t.Fatal("the closed issue's room is still resident")
			}
			if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Context", With: "Edited"}}, model.Actor{Kind: "user", ID: "alice"}, nil); !errors.Is(err, ErrIssueClosed) {
				t.Fatalf("an ordinary write to the closed issue's document = %v, want ErrIssueClosed", err)
			}

			closer := model.Actor{Kind: "user", ID: "carol"}
			writeIssueAskStates(t, service, []model.Ask{withdrawnAsk(region, closer)}, closer, nil)
			want := strings.Replace(before,
				`:::ask{#region urgency="med" multiple="false"}`, `:::ask{#region urgency="med" multiple="false" state="resolved"}`, 1)
			if want == before {
				t.Fatalf("the document lacks the withdrawn block:\n%s", before)
			}
			requireText(t, service, artifactID, want)
			closeDocumentRoom(t, service, artifactID)
			requireText(t, service, artifactID, want)
		})
	}
}

func TestWritingAReopensAskStatesBackLeavesNoVersionToWrite(t *testing.T) {
	t.Parallel()
	service, original := newTestService(t)
	service.settle = time.Hour
	ctx := context.Background()
	seedServiceText(t, service, original, "Context\n\n"+regionBlock)
	settleCurrentGeneration(t, service, original)
	region := blockAskOn(t, service, original, "region")
	copied := createIssueDocument(t, service.store, 1, "# Copy")
	seedServiceText(t, service, copied, "Copied context\n\n"+regionBlock)
	settleCurrentGeneration(t, service, copied)
	documents := []string{original, copied}
	for _, document := range documents {
		requireSettledAtLatestVersion(t, service, document)
	}
	versionsBefore := documentVersions(t, service, documents...)

	closer := model.Actor{Kind: "user", ID: "carol"}
	withdrawn := withdrawnAsk(region, closer)
	writeIssueAskStates(t, service, []model.Ask{withdrawn}, closer, nil)
	resolution, _ := json.Marshal(withdrawn.Resolution)
	if _, err := service.store.Pool.Exec(ctx, `update asks set state = 'resolved', resolution = $2 where id = $1`, region.ID, resolution); err != nil {
		t.Fatalf("withdraw the region ask: %v", err)
	}
	closeTestIssue(t, service)
	for _, document := range documents {
		if text := documentText(t, service, document); !strings.Contains(text, `state="resolved"`) {
			t.Fatalf("the closed issue's document reads the withdrawn block open:\n%s", text)
		}
	}

	reopenTestIssue(t, service)
	if _, err := service.store.Pool.Exec(ctx, `update asks set state = 'open', answer = null, resolution = null where id = $1`, region.ID); err != nil {
		t.Fatalf("restore the region ask: %v", err)
	}
	reopener := model.Actor{Kind: "user", ID: "dave"}
	writeIssueAskStates(t, service, []model.Ask{blockAskOn(t, service, original, "region")}, reopener, nil)
	for _, document := range documents {
		if text, latest := documentText(t, service, document), latestVersionMarkdown(t, service, document); text != latest {
			t.Fatalf("the reopened document renders\n%s\nwant its latest version\n%s", text, latest)
		}
		if pending := pendingAuthorRows(t, service.store, document); len(pending) != 0 {
			t.Fatalf("the reopened document's pending authors = %+v, want none: neither %+v nor %+v made an edit", pending, closer, reopener)
		}
		settleCurrentGeneration(t, service, document)
		requireSettledAtLatestVersion(t, service, document)
	}
	if versions := documentVersions(t, service, documents...); !reflect.DeepEqual(versions, versionsBefore) {
		t.Fatalf("the close and reopen left versions\n%v\nwant\n%v", versions, versionsBefore)
	}
}

func TestSettlingAnIssuesDocumentsIndexesABlockWrittenWithinTheSettleDelay(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	ctx := context.Background()
	seedServiceText(t, service, artifactID, "# Decision\n\nContext.\n")
	untouched := createIssueDocument(t, service.store, 1, "# Untouched")
	actor := model.Actor{Kind: "session", ID: "settled-asking-session"}
	writeThroughLedger(t, service, artifactID, actor, freshBlock, withoutVersion)
	if count := asksOn(t, service, artifactID); count != 0 {
		t.Fatalf("the block was indexed before the settlement: %d asks", count)
	}

	if err := service.SettleIssueDocuments(poolguard.WithTransactionTracking(ctx), "DOC-1"); err != nil {
		t.Fatalf("settle the issue's documents: %v", err)
	}
	ask := blockAskOn(t, service, artifactID, "fresh")
	if ask.State != "open" || ask.Author != actor {
		t.Fatalf("the settled block's ask is %s by %+v, want open by %+v", ask.State, ask.Author, actor)
	}
	requireSettledAtLatestVersion(t, service, artifactID)
	if versions := documentVersions(t, service, untouched); len(versions) != 1 {
		t.Fatalf("the document that owed nothing has versions %v, want its first alone", versions)
	}
}

func TestSettlingAnIssuesDocumentsRefusesToRunInsideATransaction(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "# Decision\n\nContext.\n")
	writeThroughLedger(t, service, artifactID, model.Actor{Kind: "session", ID: "waiting-session"}, freshBlock, withoutVersion)

	ctx := poolguard.WithTransactionTracking(context.Background())
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the caller's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := service.SettleIssueDocuments(ctx, "DOC-1"); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("settling inside a tracked transaction = %v, want ErrNestedAcquire", err)
	}
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if err := service.SettleIssueDocuments(joined, "DOC-1"); !errors.Is(err, errSettleJoined) {
		t.Fatalf("settling inside a joined transaction = %v, want errSettleJoined", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("end the caller's transaction: %v", err)
	}
	if count := asksOn(t, service, artifactID); count != 0 {
		t.Fatalf("a refused settlement indexed %d asks", count)
	}
	owed, err := settlementPending(context.Background(), service.store.Pool, artifactID)
	if err != nil || !owed {
		t.Fatalf("the document owes a settlement = %t (%v), want true", owed, err)
	}
}

func TestWritingIssueAskStatesNeedsAJoinedTransaction(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	if err := service.WriteIssueAskStates(context.Background(), "DOC-1", nil, model.Actor{Kind: "user", ID: "carol"}, &LateStates{}); !errors.Is(err, errUnjoined) {
		t.Fatalf("an unjoined write = %v, want errUnjoined", err)
	}
}

func withdrawnAsk(ask model.Ask, closer model.Actor) model.Ask {
	ask.State = "resolved"
	ask.Answer = nil
	ask.Resolution = &model.AskResolution{Kind: "withdrawn", Actor: closer, Reason: "Withdrawn by the close of DOC-1.", At: time.Now().UTC()}
	return ask
}

func writeIssueAskStates(t *testing.T, service *Service, asks []model.Ask, actor model.Actor, late *LateStates) {
	t.Helper()
	err := joinedWrite(service, func(ctx context.Context) error {
		tx, _ := txFromContext(ctx)
		if err := store.LockOwner(ctx, tx, store.IssueOwner("DOC-1")); err != nil {
			return fmt.Errorf("lock the issue: %w", err)
		}
		return service.WriteIssueAskStates(ctx, "DOC-1", asks, actor, late)
	})
	if err != nil {
		t.Fatalf("write the issue's ask states: %v", err)
	}
}

func documentText(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	text, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}
	return text
}

func documentVersions(t *testing.T, service *Service, documents ...string) []string {
	t.Helper()
	rows, err := service.store.Pool.Query(context.Background(), `
		select artifact_id::text, number, markdown from artifact_versions
		where artifact_id::text = any($1) order by artifact_id, number
	`, documents)
	if err != nil {
		t.Fatalf("read the documents' versions: %v", err)
	}
	defer rows.Close()
	var versions []string
	for rows.Next() {
		var document, markdown string
		var number int
		if err := rows.Scan(&document, &number, &markdown); err != nil {
			t.Fatalf("scan a document version: %v", err)
		}
		versions = append(versions, fmt.Sprintf("%s #%d %q", document, number, markdown))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the documents' versions: %v", err)
	}
	return versions
}

func latestVersionMarkdown(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	var markdown string
	if err := service.store.Pool.QueryRow(context.Background(), `
		select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, artifactID).Scan(&markdown); err != nil {
		t.Fatalf("read the latest version: %v", err)
	}
	return markdown
}

func requireSettledAtLatestVersion(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	owed, err := settlementPending(context.Background(), service.store.Pool, artifactID)
	if err != nil || owed {
		t.Fatalf("the document owes a settlement = %t (%v), want false", owed, err)
	}
	if text, latest := documentText(t, service, artifactID), latestVersionMarkdown(t, service, artifactID); text != latest {
		t.Fatalf("the settled document renders\n%s\nwant its latest version\n%s", text, latest)
	}
}

func setEarlierReleasesAskAttributes(node *pmdoc.Node, ask model.Ask) {
	view := pmdoc.AskOf(node)
	view.SetState(pmdoc.AskState(ask.State))
	if ask.State != asks.StateAnswered || ask.Answer == nil {
		return
	}
	view.SetAnsweredBy(ask.Answer.User)
	view.SetAnsweredAt(asks.AnsweredAtValue(ask.Answer.At))
	view.SetSelected(ask.Answer.Selected)
	if ask.Answer.Text != nil {
		view.SetAnswer(*ask.Answer.Text)
	}
}

func writeEarlierReleasesAskAttributes(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read of the document's asks: %v", err)
	}
	defer tx.Rollback(ctx)
	rows, err := loadAskBlocks(ctx, tx, artifactID)
	if err != nil {
		t.Fatalf("read the document's asks: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("end the read of the document's asks: %v", err)
	}
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if ask, indexed := rows[node.ID()]; indexed {
				setEarlierReleasesAskAttributes(node, ask)
			}
			return true
		})
		return tree
	})
	waitForLandedAppends(t, service, artifactID)
}

func writeBlockState(t *testing.T, service *Service, artifactID, blockID string, state pmdoc.AskState) {
	t.Helper()
	editLiveTreeUnder(withLifecycleWrite(withOwnerVerified(context.Background())), t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if node.ID() == blockID {
				pmdoc.AskOf(node).SetState(state)
			}
			return true
		})
		return tree
	})
	waitForLandedAppends(t, service, artifactID)
}

func storeEarlierReleasesVersion(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	writeEarlierReleasesAskAttributes(t, service, artifactID)
	storeLiveTextAsTheLatestVersion(t, service, artifactID)
}

func storeLiveTextAsTheLatestVersion(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	markdown := residentRoomMarkdown(t, service, artifactID)
	if markdown == "" {
		t.Fatal("no room holds the document, so its live text is not there to store")
	}
	if _, err := service.store.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = $2
		where artifact_id = $1 and number = (select max(number) from artifact_versions where artifact_id = $1)
	`, artifactID, markdown); err != nil {
		t.Fatalf("store the live document's text as the latest version: %v", err)
	}
}

type queryHook struct {
	matches func(sql string) bool
	start   func(context.Context) context.Context
	end     func()
}

type hookedQueryKey struct{}

func (h *queryHook) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !h.matches(data.SQL) {
		return ctx
	}
	if h.start != nil {
		ctx = h.start(ctx)
	}
	return context.WithValue(ctx, hookedQueryKey{}, true)
}

func (h *queryHook) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(hookedQueryKey{}) != nil && h.end != nil {
		h.end()
	}
}

func readsOwedWork(sql string) bool {
	return strings.HasPrefix(strings.TrimSpace(sql), "select") && strings.Contains(sql, "doc_settlements_pending")
}

func listsOwedWork(sql string) bool {
	return readsOwedWork(sql) && strings.Contains(sql, "issue_key")
}

func newIssuePassService(t *testing.T, tracer pgx.QueryTracer) *Service {
	t.Helper()
	database := storetest.Open(t)
	if tracer != nil {
		database = storetest.TracedStore(t, database, tracer)
	}
	deps := testServiceDeps(database)
	deps.Settle, deps.TestHooks, deps.IssueSettleBudget = time.Hour, true, time.Minute
	return newSeamService(t, deps)
}

func createIssueDocuments(t *testing.T, service *Service, count int) []string {
	t.Helper()
	documents := make([]string, count)
	for index := range documents {
		documents[index] = createIssueDocument(t, service.store, 1, "# Settled")
	}
	slices.Sort(documents)
	return documents
}

func seedSettled(t *testing.T, service *Service, markdown string, documents ...string) {
	t.Helper()
	for _, document := range documents {
		seedServiceText(t, service, document, markdown)
		settleCurrentGeneration(t, service, document)
	}
}

func typeUnstored(t *testing.T, service *Service, artifactID, markdown string) {
	t.Helper()
	author := model.Actor{Kind: "user", ID: "typing-author"}
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("open the document to type in it: %v", err)
	}
	service.addConnection(artifactID, 1, author)
	editAsPeer(t, service, artifactID, appendBlocks(t, markdown))
	service.removeConnection(artifactID, 1)
	if !service.hasDurableAppend(artifactID) {
		t.Fatal("the store has the edit already, want it held in this process")
	}
}

func holdEdit(t *testing.T, service *Service, artifactID, markdown string) (store func()) {
	t.Helper()
	if err := service.HoldRoomPersistenceUntilFlush(artifactID, time.Hour); err != nil {
		t.Fatal(err)
	}
	release := func() { service.hooks.releaseFlushHold(artifactID) }
	testcleanup.Add(t, release)
	typeUnstored(t, service, artifactID, markdown)
	return func() {
		release()
		waitForLandedAppends(t, service, artifactID)
	}
}

func requireOwes(t *testing.T, service *Service, artifactID string, want bool) {
	t.Helper()
	if owes, err := settlementPending(context.Background(), service.store.Pool, artifactID); err != nil || owes != want {
		t.Fatalf("document %s owes a settlement: %t, %v; want %t", artifactID, owes, err, want)
	}
}

func TestSettlingAnIssuesDocumentsAsksForThemAtOnce(t *testing.T) {
	t.Parallel()
	type sent struct{ settle, ask int64 }
	counts := map[int]sent{}
	for _, count := range []int{3, 30} {
		counter := &storetest.StatementCounter{}
		service := newIssuePassService(t, counter)
		documents := createIssueDocuments(t, service, count)
		ctx := context.Background()
		start := counter.Count()
		if err := service.SettleIssueDocuments(ctx, "DOC-1"); err != nil {
			t.Fatal(err)
		}
		settled := counter.Count()
		owes, err := IssueOwesSettlement(ctx, service.store.Pool, "DOC-1")
		if err != nil || owes {
			t.Fatalf("an issue of %d settled documents owes a settlement: %t, %v; want false", count, owes, err)
		}
		counts[count] = sent{settle: settled - start, ask: counter.Count() - settled}
		seedServiceText(t, service, documents[count-1], "Context.\n")
		if owes, err := IssueOwesSettlement(ctx, service.store.Pool, "DOC-1"); err != nil || !owes {
			t.Fatalf("an issue whose last document owes a settlement owes one: %t, %v; want true", owes, err)
		}
	}
	if counts[3] != counts[30] {
		t.Fatalf("statements with 3 settled documents: %+v, with 30: %+v; want the same", counts[3], counts[30])
	}
}

func TestSettlingAnIssuesDocumentsKeepsAnEditStoredWhileItAsks(t *testing.T) {
	t.Parallel()
	var store func()
	var once sync.Once
	service := newIssuePassService(t, &queryHook{matches: readsOwedWork, end: func() {
		if store != nil {
			once.Do(store)
		}
	}})
	documents := createIssueDocuments(t, service, 2)
	seedSettled(t, service, "Context.\n", documents...)
	store = holdEdit(t, service, documents[1], freshBlock)
	if err := service.SettleIssueDocuments(context.Background(), "DOC-1"); err != nil {
		t.Fatal(err)
	}
	if ask := blockAskOn(t, service, documents[1], "fresh"); ask.State != "open" {
		t.Fatalf("the question of the edit is %s, want open", ask.State)
	}
	requireOwes(t, service, documents[1], false)
}

func TestSettlingAnIssuesDocumentsWaitsForAnEditThatArrivesWhileAnotherSettles(t *testing.T) {
	t.Parallel()
	service := newIssuePassService(t, nil)
	documents := createIssueDocuments(t, service, 2)
	first, second := documents[0], documents[1]
	seedSettled(t, service, "Context.\n", second)
	seedServiceText(t, service, first, "Context.\n")
	service.AfterSettleLockForTest(onFirst(first, func() {
		if err := service.HoldRoomPersistence(second, 2*time.Second); err != nil {
			t.Error(err)
		}
		typeUnstored(t, service, second, freshBlock)
	}))
	if err := service.SettleIssueDocuments(context.Background(), "DOC-1"); err != nil {
		t.Fatal(err)
	}
	if ask := blockAskOn(t, service, second, "fresh"); ask.State != "open" {
		t.Fatalf("the question that arrived while the first document settled is %s, want open", ask.State)
	}
}

func TestSettlingAnIssuesDocumentsReachesACopyThatItsSettlementMarks(t *testing.T) {
	t.Parallel()
	service := newIssuePassService(t, nil)
	documents := createIssueDocuments(t, service, 4)
	copyBefore, source, copyAfter, asking := documents[0], documents[1], documents[2], documents[3]
	seedSettled(t, service, "Context.\n\n"+regionBlock, source, copyBefore, copyAfter)
	editAsBrowserPeer(t, service, source, 1, model.Actor{Kind: "user", ID: "typing-author"}, removeBlockWithID("region"))
	waitForLandedAppends(t, service, source)
	seedServiceText(t, service, asking, "Context.\n\n"+freshBlock)
	retracted := blockAskOn(t, service, source, "region").ID
	mark := latestEventID(t, service.store)

	if err := service.SettleIssueDocuments(context.Background(), "DOC-1"); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, event := range eventsAfter(t, service.store, mark) {
		if strings.HasPrefix(event.kind, "ask.") {
			got = append(got, event.kind+" "+event.id)
		}
	}
	want := []string{
		"ask.resolved " + retracted,
		"ask.opened " + blockAskOn(t, service, copyAfter, "region").ID,
		"ask.opened " + blockAskOn(t, service, asking, "fresh").ID,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the events of the settlement = %q, want %q", got, want)
	}
	requireOwes(t, service, copyBefore, true)
}

func TestSettlingAnIssuesDocumentsAsksAgainAfterAFailedQuery(t *testing.T) {
	t.Parallel()
	var failed atomic.Bool
	service := newIssuePassService(t, &queryHook{matches: listsOwedWork, start: func(ctx context.Context) context.Context {
		if !failed.CompareAndSwap(false, true) {
			return ctx
		}
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		return cancelled
	}})
	document := createIssueDocuments(t, service, 1)[0]
	seedServiceText(t, service, document, "Context.\n\n"+freshBlock)
	if err := service.SettleIssueDocuments(context.Background(), "DOC-1"); err != nil {
		t.Fatal(err)
	}
	if !failed.Load() {
		t.Fatal("no query for the documents that owe work ran")
	}
	if ask := blockAskOn(t, service, document, "fresh"); ask.State != "open" {
		t.Fatalf("the question behind the failed query is %s, want open", ask.State)
	}
}

func TestSettlingAnIssuesDocumentsSettlesARetiredOneAndLeavesADeletedOne(t *testing.T) {
	t.Parallel()
	service := newIssuePassService(t, nil)
	documents := createIssueDocuments(t, service, 2)
	retired, deleted := documents[0], documents[1]
	seedServiceText(t, service, retired, "Context.\n")
	seedServiceText(t, service, deleted, "Context.\n")
	retireAsItStands(t, service.store, retired, "the first document")
	if err := deleteDocument(context.Background(), service.store, "DOC-1", deleted); err != nil {
		t.Fatal(err)
	}
	if err := service.SettleIssueDocuments(context.Background(), "DOC-1"); err != nil {
		t.Fatal(err)
	}
	requireOwes(t, service, retired, false)
	requireOwes(t, service, deleted, true)
}

func askStateWriteOpens(t *testing.T, service *Service, ctx context.Context, asks []model.Ask, late *LateStates) []string {
	t.Helper()
	var opened []string
	service.afterForkRead = func(room string) { opened = append(opened, room) }
	defer func() { service.afterForkRead = nil }()
	if err := service.WriteIssueAskStates(ctx, "DOC-1", asks, model.Actor{Kind: "user", ID: "closer"}, late); err != nil {
		t.Fatalf("write the issue's ask states: %v", err)
	}
	slices.Sort(opened)
	return opened
}

func discardedAskStateWriteOpens(t *testing.T, service *Service, asks []model.Ask, late *LateStates) []string {
	t.Helper()
	tx, ledger := joinProbe(t, service)
	defer func() {
		ledger.Discard()
		_ = tx.Rollback(context.Background())
	}()
	return askStateWriteOpens(t, service, ledger.ReadContext(context.Background()), asks, late)
}

func changeIndex(t *testing.T, service *Service, statement, artifactID string) {
	t.Helper()
	if changed, err := service.store.Pool.Exec(context.Background(), statement, artifactID); err != nil || changed.RowsAffected() == 0 {
		t.Fatalf("%s changed %d rows: %v", statement, changed.RowsAffected(), err)
	}
}

func TestWritingIssueAskStatesOpensOnlyTheDocumentsThatCanShowThem(t *testing.T) {
	t.Parallel()
	counter := &storetest.StatementCounter{}
	service := newIssuePassService(t, counter)
	documents := createIssueDocuments(t, service, 7)
	source, copied, behind, unindexed, owing, nothing, retired := documents[0], documents[1], documents[2], documents[3], documents[4], documents[5], documents[6]
	elsewhere := createIssueDocument(t, service.store, 2, "# Settled")
	closer := model.Actor{Kind: "user", ID: "closer"}
	seedSettled(t, service, "Context.\n\n"+regionBlock, source)
	seedSettled(t, service, "Context.\n\n"+regionBlock+"\n"+transportBlock, copied, behind, unindexed)
	seedSettled(t, service, "Context.\n\n"+regionBlock, retired, elsewhere)
	seedSettled(t, service, "Context.\n\n"+freshBlock, nothing)
	seedServiceText(t, service, owing, "Context.\n")
	retireAsItStands(t, service.store, retired, "the retired copy")
	changeIndex(t, service, `delete from document_blocks where artifact_id = $1 and block_id = 'region'`, behind)
	changeIndex(t, service, `update document_block_versions set version = null where artifact_id = $1`, behind)
	changeIndex(t, service, `delete from document_blocks where artifact_id = $1`, unindexed)
	region := withdrawnAsk(blockAskOn(t, service, source, "region"), closer)

	withoutBlock := region
	withoutBlock.BlockID = nil
	_, ledger := joinProbe(t, service)
	before := counter.Count()
	if opened := askStateWriteOpens(t, service, ledger.ReadContext(context.Background()), []model.Ask{withoutBlock}, nil); len(opened) != 0 || counter.Count() != before {
		t.Errorf("a question with no block opened %q and sent %d statements, want none", opened, counter.Count()-before)
	}
	if opened, want := discardedAskStateWriteOpens(t, service, nil, &LateStates{Ended: []model.Ask{region}}), []string{behind, unindexed, owing}; !slices.Equal(opened, want) {
		t.Errorf("a repair with no open question opened %q, want %q: the documents whose index is behind or empty, and the one that owes a settlement", opened, want)
	}
	if opened, want := discardedAskStateWriteOpens(t, service, []model.Ask{region}, nil), []string{source, copied, behind, unindexed, owing}; !slices.Equal(opened, want) {
		t.Errorf("a question's state opened %q, want %q: the documents that can show it", opened, want)
	}

	writeIssueAskStates(t, service, []model.Ask{region}, closer, nil)
	for _, document := range append(documents, elsewhere) {
		shown := strings.Contains(storedMarkdown(t, service.store, document), `state="resolved"`)
		if want := slices.Contains([]string{source, copied, behind, unindexed}, document); shown != want {
			t.Errorf("document %d of the issue shows the question as resolved: %t, want %t", slices.Index(documents, document), shown, want)
		}
	}
}

func TestWritingIssueAskStatesOpensADocumentThatItsTransactionSettled(t *testing.T) {
	t.Parallel()
	service := newIssuePassService(t, nil)
	documents := createIssueDocuments(t, service, 2)
	settled, held := documents[0], documents[1]
	seedSettled(t, service, "Context.\n\n"+transportBlock, settled, held)
	holdEdit(t, service, held, freshBlock)
	_, ledger := joinProbe(t, service)
	ctx := ledger.ReadContext(context.Background())
	if err := service.PrepareIssueClose(ctx, "DOC-1", nil); err != nil {
		t.Fatalf("settle the held edit in the transaction: %v", err)
	}
	asked := slices.Collect(maps.Values(ledger.Asks.Blocks(held)))
	asked = slices.DeleteFunc(asked, func(ask model.Ask) bool { return *ask.BlockID != "fresh" })
	if len(asked) != 1 {
		t.Fatalf("the settlement opened %d questions of the held edit, want one", len(asked))
	}
	asked[0].State = "resolved"
	if opened := askStateWriteOpens(t, service, ctx, asked, nil); !slices.Equal(opened, []string{held}) {
		t.Fatalf("the question of the held edit opened %q, want its document %s alone", opened, held)
	}
	if markdown := ledger.live[held].markdown; !strings.Contains(markdown, `#fresh urgency="med" multiple="false" state="resolved"`) {
		t.Fatalf("the transaction left the document as %q, want the question resolved", markdown)
	}
}

func TestWritingIssueAskStatesOpensEveryDocumentForABlockIDThatNoIndexHolds(t *testing.T) {
	t.Parallel()
	service := newIssuePassService(t, nil)
	documents := createIssueDocuments(t, service, 3)
	source, copied, other := documents[0], documents[1], documents[2]
	long := strings.Replace(regionBlock, "#region", "#"+strings.Repeat("r", text.MaxBlockIDBytes+1), 1)
	seedSettled(t, service, long+"\n"+freshBlock, source, copied)
	seedSettled(t, service, transportBlock, other)
	closer := model.Actor{Kind: "user", ID: "closer"}
	asked := withdrawnAsk(blockAskOn(t, service, source, strings.Repeat("r", text.MaxBlockIDBytes+1)), closer)
	if opened := discardedAskStateWriteOpens(t, service, []model.Ask{asked}, nil); !slices.Equal(opened, documents) {
		t.Errorf("a question whose block id is in no index opened %q, want each document of the issue, %q", opened, documents)
	}
	writeIssueAskStates(t, service, []model.Ask{asked}, closer, nil)
	for _, document := range []string{source, copied} {
		if markdown := storedMarkdown(t, service.store, document); !strings.Contains(markdown, `state="resolved"`) {
			t.Errorf("document %s shows %q, want the question as resolved", document, markdown)
		}
	}
}
