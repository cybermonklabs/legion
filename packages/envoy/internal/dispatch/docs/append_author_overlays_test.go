package docs

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// An append's writes are queued on the transaction's write phase, so the tables they write hold
// nothing of them until that phase runs, and a read the same transaction makes afterwards reads
// the ledger's overlay beside the table (transactionPendingAuthors,
// transactionRecordedAskAuthors). Each table's insert is queued in one place, which records the
// overlay with it (queuePendingAuthors, queueAskAuthors), so the append's rows are in the overlay
// as the writers that queue the same statements on their own put theirs there.
//
// No production read consults the durable ask authors after an append of its own transaction
// today: the one settlement that reads them reconciles before it flushes the room's updates
// (settleRoomWithin). These tests are at the level that does exercise both halves - the real
// append, then the real read, in one joined transaction - so a queue site that records no overlay
// is caught where it is made rather than when a caller's order changes.

// browserUpdateBytes is an encoded document update, what a room hands its store for an append.
func browserUpdateBytes() []byte {
	doc := crdt.New()
	doc.GetXmlFragment(fragmentName)
	return crdt.EncodeStateAsUpdateV1(doc, nil)
}

// appendCredit is one browser update's in-flight credit of artifactID's room, as the room's
// update observer leaves it for the update's append (newUpdateCredit): authors, whom the edit
// credits, and askAuthors, the ask blocks its render first showed with the author named for each.
// The credit lands at the end of the test, which takes its record out of the room's in-flight
// credits as a committed append does (UpdateCredit.landed).
func appendCredit(t *testing.T, service *Service, artifactID string, authors []model.Actor, askAuthors map[string]model.Actor) *UpdateCredit {
	t.Helper()
	state := service.lockState(artifactID)
	record := &inflightCredit{seq: state.creditSeq.Add(1), authors: make(map[string]model.Actor, len(authors))}
	for _, author := range authors {
		record.authors[actorKey(author)] = author
	}
	state.inflight[record.seq] = record
	service.unlockState(artifactID, state)
	credit := &UpdateCredit{service: service, room: artifactID, state: state, record: record, askAuthors: askAuthors}
	testcleanup.Add(t, credit.landed)
	return credit
}

// The append of an update whose render first showed an ask block queues that block's author
// (doc_ask_block_authors) among its own writes. A read of the durable ask authors in the same
// transaction - the read a settlement makes of them (transactionRecordedAskAuthors) - finds the
// author the append queued, which the table holds no row of until the write phase has run, and
// the commit leaves the row. The update is a browser's, never typed in a session, so the row
// carries no person-typed mark even where a typed API write's transaction appends it.
func TestAnAppendsAskBlockAuthorIsReadBackInItsOwnTransaction(t *testing.T) {
	t.Parallel()
	for _, personTyped := range []bool{false, true} {
		t.Run(fmt.Sprintf("in a person-typed transaction %t", personTyped), func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "First.\n")
			bob := model.Actor{Kind: "session", ID: "session-bob"}
			credit := appendCredit(t, service, artifactID, nil, map[string]model.Actor{"bob-ask": bob})

			var recorded map[string]model.Actor
			var typed map[string]bool
			if err := joinedWrite(service, func(ctx context.Context) error {
				if personTyped {
					ctx = store.WithPersonTyped(ctx)
				}
				tx, _ := txFromContext(ctx)
				if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
					return err
				}
				if _, _, err := service.persistence.AppendRoomUpdatesTx(ctx, tx, artifactID, nil, []BrowserUpdate{
					{Update: browserUpdateBytes(), ContentChanged: true, Credit: credit, Observed: time.Now()},
				}); err != nil {
					return err
				}
				var rows int
				if err := tx.QueryRow(ctx, `select count(*) from doc_ask_block_authors where artifact_id = $1`, artifactID).Scan(&rows); err != nil {
					return err
				}
				if rows != 0 {
					return fmt.Errorf("the table holds %d author rows before the write phase, want none", rows)
				}
				var err error
				recorded, typed, err = transactionRecordedAskAuthors(ctx, tx, artifactID)
				return err
			}); err != nil {
				t.Fatalf("append the update and read its ask block authors back: %v", err)
			}

			if recorded["bob-ask"] != bob || typed["bob-ask"] {
				t.Fatalf("the transaction reads authors %+v, typed %+v; want bob-ask as bob without a session-typed mark", recorded, typed)
			}
			stored, storedTyped, err := readRecordedAskAuthors(context.Background(), service.store.Pool, artifactID)
			if err != nil {
				t.Fatalf("read the committed ask authors: %v", err)
			}
			if stored["bob-ask"] != bob || storedTyped["bob-ask"] {
				t.Fatalf("the commit stored authors %+v, typed %+v; want bob-ask as bob without a session-typed mark", stored, storedTyped)
			}
		})
	}
}

// A declaration keeps the first registration. Wording changes keep that first actor but
// replace the mark, including over a stored row or an earlier queued change.
func TestAQueuedAskBlockAuthorKeepsTheFirstActorAndLatestChangedMark(t *testing.T) {
	t.Parallel()
	first := model.Actor{Kind: "session", ID: "session-first"}
	later := model.Actor{Kind: "session", ID: "session-later"}
	for _, tc := range []struct {
		name   string
		stored []queuedAskAuthor
		queued []queuedAskAuthor
		want   queuedAskAuthor
	}{
		{"typed declaration queued first", nil, []queuedAskAuthor{{first, true, false}, {later, false, false}}, queuedAskAuthor{first, true, false}},
		{"untyped declaration queued first", nil, []queuedAskAuthor{{first, false, false}, {later, true, false}}, queuedAskAuthor{first, false, false}},
		{"typed declaration stored first", []queuedAskAuthor{{first, true, false}}, []queuedAskAuthor{{later, false, false}}, queuedAskAuthor{first, true, false}},
		{"untyped declaration stored first", []queuedAskAuthor{{first, false, false}}, []queuedAskAuthor{{later, true, false}}, queuedAskAuthor{first, false, false}},
		{"typed then untyped queued change", nil, []queuedAskAuthor{{first, true, true}, {later, false, true}}, queuedAskAuthor{first, false, true}},
		{"untyped then typed queued change", nil, []queuedAskAuthor{{first, false, true}, {later, true, true}}, queuedAskAuthor{first, true, true}},
		{"typed stored then untyped change", []queuedAskAuthor{{first, true, false}}, []queuedAskAuthor{{later, false, true}}, queuedAskAuthor{first, false, true}},
		{"untyped stored then typed change", []queuedAskAuthor{{first, false, false}}, []queuedAskAuthor{{later, true, true}}, queuedAskAuthor{first, true, true}},
		{"changed mark survives later declaration", []queuedAskAuthor{{first, true, false}}, []queuedAskAuthor{{later, false, true}, {later, true, false}}, queuedAskAuthor{first, false, true}},
		{"last queued change overrides stored and queued marks", []queuedAskAuthor{{first, false, false}}, []queuedAskAuthor{{later, true, true}, {later, false, true}, {later, true, true}}, queuedAskAuthor{first, true, true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			record := func(ctx context.Context, author queuedAskAuthor) error {
				tx, _ := txFromContext(ctx)
				if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
					return err
				}
				var plan appendPlan
				if err := queueAskAuthorRows(ctx, tx, &plan, artifactID, map[string]model.Actor{
					"ask": author.actor, "": author.actor, "bad\x00id": author.actor,
				}, author.personTyped, author.changed); err != nil {
					return err
				}
				return plan.send(ctx, tx)
			}
			if len(tc.stored) > 0 {
				if err := joinedWrite(service, func(ctx context.Context) error {
					return record(ctx, tc.stored[0])
				}); err != nil {
					t.Fatalf("store the first author: %v", err)
				}
			}
			var recorded map[string]model.Actor
			var typed map[string]bool
			if err := joinedWrite(service, func(ctx context.Context) error {
				for _, author := range tc.queued {
					if err := record(ctx, author); err != nil {
						return err
					}
				}
				tx, _ := txFromContext(ctx)
				var rows int
				if err := tx.QueryRow(ctx, `select count(*) from doc_ask_block_authors where artifact_id = $1`, artifactID).Scan(&rows); err != nil {
					return err
				}
				if rows != len(tc.stored) {
					return fmt.Errorf("the table holds %d author rows before the write phase, want %d", rows, len(tc.stored))
				}
				var err error
				recorded, typed, err = transactionRecordedAskAuthors(ctx, tx, artifactID)
				return err
			}); err != nil {
				t.Fatalf("queue the authors and read them back: %v", err)
			}
			if len(recorded) != 1 || recorded["ask"] != tc.want.actor || typed["ask"] != tc.want.personTyped {
				t.Fatalf("the transaction reads authors %+v, typed %+v; want ask as %+v", recorded, typed, tc.want)
			}
			stored, storedTyped, err := readRecordedAskAuthors(context.Background(), service.store.Pool, artifactID)
			if err != nil {
				t.Fatalf("read the committed ask authors: %v", err)
			}
			if !reflect.DeepEqual(stored, recorded) || !reflect.DeepEqual(storedTyped, typed) {
				t.Fatalf("the committed authors %+v, typed %+v differ from the overlay authors %+v, typed %+v", stored, storedTyped, recorded, typed)
			}
		})
	}
}

// Room state supplies an actor, not a person-typed mark. A stamp must still read the mark of
// the previous id, including when that row is queued, without replacing the carried actor.
func TestAStampedAskAuthorKeepsItsTypedMarkWhenTheRoomAlreadyCarriedItsActor(t *testing.T) {
	t.Parallel()
	for _, previousTyped := range []bool{false, true} {
		for _, contextTyped := range []bool{false, true} {
			t.Run(fmt.Sprintf("previous typed %t context typed %t", previousTyped, contextTyped), func(t *testing.T) {
				service, artifactID := newTestService(t)
				original := model.Actor{Kind: "session", ID: "session-original"}
				carried := model.Actor{Kind: "session", ID: "session-carried"}
				var recorded map[string]model.Actor
				var typed map[string]bool
				if err := joinedWrite(service, func(ctx context.Context) error {
					tx, _ := txFromContext(ctx)
					if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
						return err
					}
					var plan appendPlan
					if err := queueAskAuthors(ctx, tx, &plan, artifactID, map[string]model.Actor{"previous": original}, previousTyped); err != nil {
						return err
					}
					if err := plan.send(ctx, tx); err != nil {
						return err
					}
					if contextTyped {
						ctx = store.WithPersonTyped(ctx)
					}
					if err := recordStampedAskAuthors(ctx, tx, artifactID,
						[]stampedAsk{{previous: "previous", minted: "minted"}},
						map[string]model.Actor{"minted": carried}); err != nil {
						return err
					}
					var err error
					recorded, typed, err = transactionRecordedAskAuthors(ctx, tx, artifactID)
					return err
				}); err != nil {
					t.Fatalf("queue the author, stamp and read back: %v", err)
				}
				if recorded["minted"] != carried || typed["minted"] != previousTyped {
					t.Fatalf("the stamp queued authors %+v, typed %+v; want minted as the carried actor with original mark %t", recorded, typed, previousTyped)
				}
				stored, storedTyped, err := readRecordedAskAuthors(context.Background(), service.store.Pool, artifactID)
				if err != nil {
					t.Fatalf("read the stamped author after the commit: %v", err)
				}
				if !reflect.DeepEqual(stored, recorded) || !reflect.DeepEqual(storedTyped, typed) {
					t.Fatalf("the commit stored authors %+v, typed %+v; want the overlay authors %+v, typed %+v", stored, storedTyped, recorded, typed)
				}
			})
		}
	}
}

func TestABrowserWordingChangeClearsOnlyRecordedBlocksMarks(t *testing.T) {
	t.Parallel()
	for _, storedFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("stored first %t", storedFirst), func(t *testing.T) {
			service, artifactID := newTestService(t)
			actor := model.Actor{Kind: "session", ID: "original"}
			register := func(ctx context.Context) error {
				tx, _ := txFromContext(ctx)
				if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
					return err
				}
				var plan appendPlan
				if err := queueAskAuthors(ctx, tx, &plan, artifactID, map[string]model.Actor{
					"changed": actor, "unchanged": actor,
				}, true); err != nil {
					return err
				}
				return plan.send(ctx, tx)
			}
			if storedFirst {
				if err := joinedWrite(service, register); err != nil {
					t.Fatalf("store the initial origins: %v", err)
				}
			}
			var recorded map[string]model.Actor
			var typed map[string]bool
			if err := joinedWrite(service, func(ctx context.Context) error {
				tx, _ := txFromContext(ctx)
				if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
					return err
				}
				if !storedFirst {
					if err := register(ctx); err != nil {
						return err
					}
				}
				var plan appendPlan
				if err := queueBrowserAskChanges(ctx, tx, &plan, artifactID, map[string]struct{}{
					"changed": {}, "missing": {}, "": {}, "bad\x00id": {},
				}); err != nil {
					return err
				}
				if err := plan.send(ctx, tx); err != nil {
					return err
				}
				var err error
				recorded, typed, err = transactionRecordedAskAuthors(ctx, tx, artifactID)
				return err
			}); err != nil {
				t.Fatalf("queue the browser change and read its origins: %v", err)
			}
			if len(recorded) != 2 || recorded["changed"] != actor || recorded["unchanged"] != actor || typed["changed"] || !typed["unchanged"] {
				t.Fatalf("browser origins = %+v, marks %+v; want only changed and unchanged with their original actors, marks false and true", recorded, typed)
			}
			stored, marks, err := readRecordedAskAuthors(context.Background(), service.store.Pool, artifactID)
			if err != nil {
				t.Fatalf("read committed browser origins: %v", err)
			}
			if !reflect.DeepEqual(stored, recorded) || !reflect.DeepEqual(marks, typed) {
				t.Fatalf("stored origins %+v, marks %+v differ from queued origins %+v, marks %+v", stored, marks, recorded, typed)
			}
		})
	}
}

// The append of a credited update queues the edit's pending authors (doc_pending_authors) among
// its own writes. A read of R in the same transaction - the read a version makes of it after it
// has stored the room's updates (transactionPendingAuthors) - finds the author the append queued,
// which the table holds no row of until the write phase has run, and the commit leaves the row.
func TestAnAppendsPendingAuthorIsReadBackInItsOwnTransaction(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n")
	bob := model.Actor{Kind: "user", ID: "bob"}
	credit := appendCredit(t, service, artifactID, []model.Actor{bob}, nil)

	var owed map[string]model.Actor
	if err := joinedWrite(service, func(ctx context.Context) error {
		tx, _ := txFromContext(ctx)
		if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
			return err
		}
		if _, _, err := service.persistence.AppendRoomUpdatesTx(ctx, tx, artifactID, nil, []BrowserUpdate{
			{Update: browserUpdateBytes(), ContentChanged: true, Credit: credit, Observed: time.Now()},
		}); err != nil {
			return err
		}
		var err error
		owed, err = transactionPendingAuthors(ctx, tx, artifactID)
		return err
	}); err != nil {
		t.Fatalf("append the update and read its pending authors back: %v", err)
	}

	if owed[actorKey(bob)] != bob {
		t.Fatalf("the transaction reads the pending authors as %+v, want bob: its own append queued his row", owed)
	}
	stored, err := readPendingAuthors(context.Background(), service.store.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the pending authors back: %v", err)
	}
	if stored[actorKey(bob)] != bob {
		t.Fatalf("doc_pending_authors after the commit = %+v, want bob", stored)
	}
}

// A pending author this transaction has queued reads back in it as the table reads once the
// write phase has run (transactionPendingAuthors, readPendingAuthors): Proven only when every row
// of that author is, the rows the table held before and the rows the transaction queued alike.
// That holds for two rows of one author queued at two updates, in one statement or in two; a row
// queued at the update a row already queued holds, which the upsert merges
// (pendingAuthorsStatement); and a queued row beside, or over, a row the table holds, in either
// order. The read inside the transaction and the read once it has committed must both give the
// one author, so an overlay that kept the later row's mark as it stood fails where the table does
// not.
func TestAQueuedPendingAuthorIsProvenOnlyWhenEveryRowIs(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	ctx := context.Background()
	claimed := model.Actor{Kind: "session", ID: "judge-session"}
	proven := model.Actor{Kind: "session", ID: "judge-session", Proven: true}
	at := func(actor model.Actor, version persistence.Version) pendingAuthor {
		return pendingAuthor{actor: actor, writtenThrough: version}
	}
	for _, tc := range []struct {
		name string
		// stored is what the table holds before the transaction; queued is each upsert the
		// transaction queues, in order.
		stored []pendingAuthor
		queued [][]pendingAuthor
		want   model.Actor
	}{
		{"a claimed row and a proven one queued in one statement", nil, [][]pendingAuthor{{at(claimed, 5), at(proven, 6)}}, claimed},
		{"a proven row and a claimed one queued in one statement", nil, [][]pendingAuthor{{at(proven, 5), at(claimed, 6)}}, claimed},
		{"a proven row, then a claimed one queued at another update", nil, [][]pendingAuthor{{at(proven, 5)}, {at(claimed, 6)}}, claimed},
		{"a proven row, then a claimed one queued at the same update", nil, [][]pendingAuthor{{at(proven, 5)}, {at(claimed, 5)}}, claimed},
		{"a claimed row, then a proven one queued at the same update", nil, [][]pendingAuthor{{at(claimed, 5)}, {at(proven, 5)}}, claimed},
		{"two proven rows queued", nil, [][]pendingAuthor{{at(proven, 5)}, {at(proven, 5), at(proven, 6)}}, proven},
		{"a stored proven row, then a claimed one queued beside it", []pendingAuthor{at(proven, 4)}, [][]pendingAuthor{{at(claimed, 5)}}, claimed},
		{"a stored claimed row, then a proven one queued beside it", []pendingAuthor{at(claimed, 4)}, [][]pendingAuthor{{at(proven, 5)}}, claimed},
		{"a stored proven row, then a claimed one queued over it", []pendingAuthor{at(proven, 4)}, [][]pendingAuthor{{at(claimed, 4)}}, claimed},
		{"a stored claimed row, then a proven one queued over it", []pendingAuthor{at(claimed, 4)}, [][]pendingAuthor{{at(proven, 4)}}, claimed},
		{"a stored proven row, then proven ones queued beside and over it", []pendingAuthor{at(proven, 4)}, [][]pendingAuthor{{at(proven, 4), at(proven, 5)}}, proven},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := service.store.Pool.Exec(ctx, `delete from doc_pending_authors where artifact_id = $1`, artifactID); err != nil {
				t.Fatalf("clear the pending authors: %v", err)
			}
			if len(tc.stored) > 0 {
				tx, err := service.store.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin: %v", err)
				}
				defer tx.Rollback(ctx)
				if err := upsertPendingAuthors(ctx, tx, artifactID, tc.stored); err != nil {
					t.Fatalf("store %+v: %v", tc.stored, err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit the stored rows: %v", err)
				}
			}
			var owed map[string]model.Actor
			if err := joinedWrite(service, func(ctx context.Context) error {
				tx, _ := txFromContext(ctx)
				for _, authors := range tc.queued {
					if err := upsertPendingAuthors(ctx, tx, artifactID, authors); err != nil {
						return err
					}
				}
				// The queued rows are the ledger's alone until the write phase runs, so the read
				// below takes them from its overlay.
				var rows int
				if err := tx.QueryRow(ctx, `select count(*) from doc_pending_authors where artifact_id = $1`, artifactID).Scan(&rows); err != nil {
					return err
				}
				if rows != len(tc.stored) {
					return fmt.Errorf("the table holds %d rows before the write phase, want the %d stored", rows, len(tc.stored))
				}
				var err error
				owed, err = transactionPendingAuthors(ctx, tx, artifactID)
				return err
			}); err != nil {
				t.Fatalf("queue %+v and read the pending authors back: %v", tc.queued, err)
			}
			want := map[string]model.Actor{actorKey(tc.want): tc.want}
			if !reflect.DeepEqual(owed, want) {
				t.Fatalf("the transaction reads the pending authors as %+v, want %+v", owed, want)
			}
			stored, err := readPendingAuthors(ctx, service.store.Pool, artifactID)
			if err != nil {
				t.Fatalf("read the pending authors back: %v", err)
			}
			if !reflect.DeepEqual(stored, want) {
				t.Fatalf("doc_pending_authors after the commit reads %+v, want %+v", stored, want)
			}
		})
	}
}
