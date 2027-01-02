package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygws "github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	regionBlock         = ":::ask{#region urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
	transportBlock      = ":::ask{#transport urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- REST: Matches the platform.\n- gRPC: Streams.\n:::\n"
	otherTransportBlock = ":::ask{#transport urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- NATS: Already deployed.\n- Kafka: Durable.\n:::\n"
	freshBlock          = ":::ask{#fresh urgency=\"med\" multiple=\"false\"}\nShould the copy ask this?\n:::\n"
)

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
			session := model.Actor{Kind: "session", ID: "reopened-session"}
			writeThroughLedger(t, service, artifactID, session, freshBlock, withSnapshotVersion)
			closeTestIssue(t, service)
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
			session := model.Actor{Kind: "session", ID: "reopened-session"}
			writeThroughLedger(t, service, artifactID, session, freshBlock, row.version)
			if service.srv.GetDoc(artifactID) == nil {
				t.Fatal("the edited document's room is not resident")
			}

			closeTestIssue(t, service)
			waitFor(t, 30*time.Second, "the close to arm the document's settlement again", func() bool {
				state := service.lockExistingState(artifactID)
				if state == nil {
					return false
				}
				defer service.unlockState(artifactID, state)
				return service.stopSettleTimer(state.settle)
			})
			if _, held := service.rooms.Load(artifactID); held {
				t.Fatal("the service still holds the state of a document with no room and no settlement armed")
			}

			reopenTestIssue(t, service)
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

func withdrawnAsk(ask asks.Ask, closer model.Actor) asks.Ask {
	ask.State = "resolved"
	ask.Answer = nil
	ask.Resolution = &model.AskResolution{Kind: "withdrawn", Actor: closer, Reason: "Withdrawn by the close of DOC-1.", At: time.Now().UTC()}
	return ask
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

func setEarlierReleasesAskAttributes(node *pmdoc.Node, ask asks.Ask) {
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

func TestAVersionHoldsNoServerAttributeOfABlockWithNoAskRowThatIsNoCopy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const head = "# Spec\n\n:::requirement{#r1}\nThe corpus is written once.\n:::\n"
	const rowless = "q-closed"
	const retitled = "Spec, retitled"
	issue := newSpecIssue(t, head)
	alice := connectBrowser(t, newTestServer(t, issue.service).URL, issue.spec, "alice")
	if _, err := issue.database.Pool.Exec(ctx, `update issues set closed_at = now() + interval '1 minute' where key = 'DOC-1'`); err != nil {
		t.Fatalf("close DOC-1 in the database alone: %v", err)
	}
	editAsBrowser(t, issue.service, issue.spec, alice, head+"\n:::ask{#"+rowless+" urgency=\"med\" multiple=\"false\"}\nWas this asked after the close?\n:::\n")
	settleCurrentGeneration(t, issue.service, issue.spec)
	writeBlockState(t, issue.service, issue.spec, rowless, pmdoc.AskStateResolved)
	storeLiveTextAsTheLatestVersion(t, issue.service, issue.spec)
	before, settled, _ := latestDocumentVersion(t, issue.database, issue.spec)
	if !strings.Contains(settled, `ask{#`+rowless+` urgency="med" multiple="false" state="resolved"`) {
		t.Fatalf("the stored version reads:\n%s\nwant alice's block resolved, as an earlier release's settlement saved it", settled)
	}
	if rows := askRowCount(t, issue.service, issue.spec, rowless); rows != 0 {
		t.Fatalf("alice's block has %d ask rows, want none", rows)
	}
	recorded, unsubscribe := observeBrowserUpdate(t, issue.service, issue.spec, alice)
	defer unsubscribe()
	typeOver(t, alice, "Spec", retitled)
	testwait.Receive(t, "the room to record alice's keystroke", recorded)
	waitForLandedAppends(t, issue.service, issue.spec)

	if _, err := commentAnchor(issue.service, issue.spec, "c1", "The corpus is written once.", model.Actor{Kind: "user", ID: "bob"}); err != nil {
		t.Fatalf("bob's comment on the closed issue: %v", err)
	}
	pinned, markdown, _ := latestDocumentVersion(t, issue.database, issue.spec)
	if pinned != before+1 || !strings.Contains(markdown, retitled) {
		t.Fatalf("bob's comment left version %d reading:\n%s\nwant version %d, which its anchor pins, holding alice's keystroke", pinned, markdown, before+1)
	}
	if want := ":::ask{#" + rowless + " urgency=\"med\" multiple=\"false\"}\n"; !strings.Contains(markdown, want) {
		t.Errorf("version %d reads:\n%s\nwant the block with no ask row, which is no copy, opening %q with no attribute the server owns", pinned, markdown, want)
	}
}

func TestARefusedWritesAnsweredAskRemovalsStandWhereTheBaseHeldThem(t *testing.T) {
	t.Parallel()
	const head = "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n\n"
	alice := model.Actor{Kind: "user", ID: "alice"}
	agent := model.Actor{Kind: "session", ID: "session-refused-removal"}
	edited := strings.Replace(head, "holds the corpus", "holds the whole corpus", 1)
	for _, row := range []struct {
		name         string
		browser      bool
		write        func(ctx context.Context, issue *specIssue) error
		refused      bool
		edit         bool
		beforeMarker bool
	}{
		{
			name: "a person's batch drop refused after its write", refused: true, edit: true, beforeMarker: true,
			write: func(ctx context.Context, issue *specIssue) error {
				_, err := issue.service.ApplyOps(ctx, issue.spec, []model.EditOp{{Op: "delete", Block: "q-own"}, insertRefusedAfterItsText}, alice, nil)
				return err
			},
		},
		{
			name: "a person's upload drop refused after its write", refused: true, edit: true, beforeMarker: true,
			write: func(ctx context.Context, issue *specIssue) error {
				_, err := issue.service.ReplaceText(ctx, issue.spec, head+insertRefusedAfterItsText.Markdown, alice, liveDocumentToken(issue.t, issue.service, issue.spec))
				return err
			},
		},
		{
			name: "an upload refused after deciding the room's removal", browser: true, refused: true,
			write: func(ctx context.Context, issue *specIssue) error {
				_, err := issue.service.ReplaceText(ctx, issue.spec, head+insertRefusedAfterItsText.Markdown, agent, liveDocumentToken(issue.t, issue.service, issue.spec))
				return err
			},
		},
		{
			name: "an upload taken after deciding the room's removal", browser: true, beforeMarker: true,
			write: func(ctx context.Context, issue *specIssue) error {
				_, err := issue.service.ReplaceText(ctx, issue.spec, edited, agent, liveDocumentToken(issue.t, issue.service, issue.spec))
				return err
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := newSpecIssue(t, head+specAskBlock("q-own", "Which store holds the corpus?"))
			ask := issue.answer(issue.spec, "q-own", "The database we run.")
			if row.browser {
				browserReplaceText(t, issue.service, issue.spec, head, alice)
			}
			var between time.Time
			if err := joinedWrite(issue.service, func(ctx context.Context) error {
				err := row.write(ctx, issue)
				if refused := errors.As(err, new(*ErrInvalidCICheck)); refused != row.refused || !refused && err != nil {
					t.Fatalf("the write answered %v, want the written tree's ci_check refusal %t", err, row.refused)
				}
				between = time.Now()
				versionActor := agent
				if row.edit {
					if _, err := issue.service.ApplyOps(ctx, issue.spec, []model.EditOp{{Op: "replace", Find: "The store holds the corpus.", With: "The store holds the whole corpus."}}, alice, nil); err != nil {
						return err
					}
					versionActor = alice
				}
				written, err := issue.service.SnapshotVersion(ctx, issue.spec, versionActor)
				if err != nil {
					return err
				}
				if !written.Wrote {
					t.Fatal("the write's snapshot wrote no version, so no removal is stated")
				}
				tx, _ := txFromContext(ctx)
				return causeInWritePhase(ctx, tx, written.Blocks, graphstore.NoEvent)
			}); err != nil {
				t.Fatalf("the write: %v", err)
			}
			held := heldRemovalsOf(t, issue.database, ask)
			if len(held) != 1 || !held[0].Asserted || held[0].ToID != "alice" || held[0].At.Before(between) != row.beforeMarker {
				t.Errorf("the ask %s holds the removals %+v, want one asserted to alice decided before %s %t", ask, held, between, row.beforeMarker)
			}
		})
	}
}

func writeBlockState(t *testing.T, service *Service, artifactID, blockID string, state pmdoc.AskState) {
	t.Helper()
	editLiveTreeUnder(withOwnerVerified(context.Background()), t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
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
