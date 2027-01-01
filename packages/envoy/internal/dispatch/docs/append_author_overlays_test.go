package docs

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func browserUpdateBytes() []byte {
	doc := crdt.New()
	doc.GetXmlFragment(fragmentName)
	return crdt.EncodeStateAsUpdateV1(doc, nil)
}

func appendCredit(t *testing.T, service *Service, artifactID string, authors []model.Actor, askAuthors map[string]model.Actor) *UpdateCredit {
	t.Helper()
	state := service.lockState(artifactID)
	record := &inflightCredit{seq: state.creditSeq.Add(1), authors: make(map[string]model.Actor, len(authors)), askAuthors: askAuthors}
	for _, author := range authors {
		record.authors[actorKey(author)] = author
	}
	state.inflight[record.seq] = record
	service.unlockState(artifactID, state)
	credit := &UpdateCredit{service: service, room: artifactID, state: state, record: record}
	testcleanup.Add(t, credit.landed)
	return credit
}

func TestTheLastAuthorOfAnAppendsQuestionIsReadBackInItsOwnTransaction(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n")
	alice, bob := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "user", ID: "bob"}
	recordAuthorAsEarlierRelease(t, service.store, artifactID, "reused-ask", alice)
	removed := appendCredit(t, service, artifactID, nil, map[string]model.Actor{"reused-ask": alice})
	written := appendCredit(t, service, artifactID, nil, map[string]model.Actor{"reused-ask": bob})

	var recorded map[string]model.Actor
	if err := joinedWrite(service, func(ctx context.Context) error {
		tx, _ := txFromContext(ctx)
		if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
			return err
		}
		if _, _, err := service.persistence.AppendRoomUpdatesTx(ctx, tx, artifactID, nil, []BrowserUpdate{
			{Update: browserUpdateBytes(), ContentChanged: true, Credit: removed, Observed: time.Now()},
			{Update: browserUpdateBytes(), ContentChanged: true, Credit: written, Observed: time.Now()},
		}); err != nil {
			return err
		}
		var err error
		recorded, err = transactionRecordedAskAuthors(ctx, tx, artifactID)
		return err
	}); err != nil {
		t.Fatalf("append the update and read its ask block authors back: %v", err)
	}

	if recorded["reused-ask"] != bob {
		t.Fatalf("the transaction reads the durable ask authors as %+v, want reused-ask as bob: its own append queued that row", recorded)
	}
	if stored := recordedAskAuthors(t, service.store, artifactID); stored["reused-ask"] != bob {
		t.Fatalf("doc_ask_block_authors after the commit = %+v, want reused-ask as bob", stored)
	}
}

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
		name   string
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
