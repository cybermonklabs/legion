package docs

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheHeldHistoryCheckCutsTheGuardedPartsAsTheStoredCheckDoes holds a room's own batch's check
// of a replaced history (heldHistoryHolds, which reads the history as a load does and decodes it
// with no transaction open) to the answers of the check inside the appending transaction
// (storedHistoryHolds), over a history with a guarded part. Before that part's predecessor is
// stored, both refuse a run: the part waits for it. Once it is stored, a run of the part's client
// at its later clocks follows the part, so both admit the run where the part is valid and lands,
// and both refuse it where the judged landing refuses the part. The held check reads the rows into
// memory and, past a fold buffer of one byte, into a spool.
func TestTheHeldHistoryCheckCutsTheGuardedPartsAsTheStoredCheckDoes(t *testing.T) {
	t.Parallel()
	for _, invalid := range []bool{false, true} {
		for _, spooled := range []bool{false, true} {
			t.Run(fmt.Sprintf("invalid=%t/spooled=%t", invalid, spooled), func(t *testing.T) {
				t.Parallel()
				_, p, room, f := storeGuardedHistory(t, invalid, false)
				if spooled {
					p.foldBufferLimit = 1
				}
				ctx := context.Background()
				checks := func(run []byte) (stored, held bool) {
					t.Helper()
					head, err := p.Head(ctx, room)
					if err != nil {
						t.Fatal(err)
					}
					updates := []BrowserUpdate{{Update: run}}
					if stored, err = storedHistoryHolds(ctx, p.logger, p.pool(), room, int64(head), updates, p.maxPendingItems); err != nil {
						t.Fatalf("the stored check: %v", err)
					}
					if held, err = p.heldHistoryHolds(ctx, room, int64(head), updates); err != nil {
						t.Fatalf("the held check: %v", err)
					}
					return stored, held
				}
				if stored, held := checks(emptyUpdateV1); stored || held {
					t.Errorf("before the guarded part's predecessor: stored check %t, held check %t; want both false", stored, held)
				}
				appendUpdates(t, p, room, f.predecessor)
				if stored, held := checks(f.later); stored != !invalid || held != !invalid {
					t.Errorf("a run past the guarded part once its predecessor is stored: stored check %t, held check %t; want both %t", stored, held, !invalid)
				}
			})
		}
	}
}

// readsStoredBlob matches a statement that reads the bytes of a document's stored row, prune
// checkpoint or snapshot.
var readsStoredBlob = regexp.MustCompile(`(?is)\bselect\b.*\b(update|state)\s+from\s+doc_(updates|checkpoints|snapshots)\b`)

// TestARefusalReadsEachStoredBlobAloneBeforeItsWriteTransaction records every statement a refusal
// of a guarded part sends (RefuseGuarded) over a history with a prune checkpoint and a snapshot
// beside its rows. It reads each of those blobs in a statement of its own, with no transaction
// open, and its write transaction, from its begin to its commit, reads none of them: neither the
// length of the history nor the decode of its blobs runs inside that transaction.
func TestARefusalReadsEachStoredBlobAloneBeforeItsWriteTransaction(t *testing.T) {
	t.Parallel()
	db, _, room, f := storeGuardedHistory(t, true, true)
	ctx := context.Background()
	blob, err := mergeUpdates([][]byte{f.base, f.predecessor, f.update})
	if err != nil {
		t.Fatal(err)
	}
	head, err := NewPgVersioned(db).Head(ctx, room)
	if err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`insert into doc_checkpoints (artifact_id, ceiling, state) values ($1, $2, $3)`,
		`insert into doc_snapshots (artifact_id, version, state, name) values ($1, $2, $3, 'guarded')`,
	} {
		if _, err := db.Pool.Exec(ctx, sql, room, int64(head), blob); err != nil {
			t.Fatal(err)
		}
	}
	blobs := len(storedRows(t, db, room)) + 2
	sent := &storetest.SentStatements{}
	won, err := NewPgVersioned(storetest.SentStore(t, db, sent)).RefuseGuarded(ctx, room, []crdt.ID{{Client: f.client, Clock: f.clock}}, errors.New("membership"))
	if err != nil || len(won) != 1 {
		t.Fatalf("refusal = %v, %v; want the one client refused", won, err)
	}
	began, writing, reads := false, false, 0
	for _, statement := range sent.Statements() {
		sql := strings.TrimSpace(statement.SQL)
		switch {
		case strings.EqualFold(sql, "begin"):
			began, writing = true, true
		case strings.EqualFold(sql, "commit"), strings.EqualFold(sql, "rollback"):
			writing = false
		case readsStoredBlob.MatchString(sql):
			reads++
			if writing {
				t.Errorf("the refusal's write transaction read stored blobs: %s", sql)
			}
		}
	}
	if !began {
		t.Fatal("the refusal opened no write transaction")
	}
	if reads != blobs {
		t.Errorf("the refusal read its %d stored blobs in %d statements, want one statement each", blobs, reads)
	}
}
