package docs

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestDocumentRoomLockIsTakenOncePerTransaction(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	room := createDocument(t, database, "Room ownership.")
	trace := &statementTracer{}
	traced := storetest.TracedStore(t, database, trace)
	service := &Service{}
	for _, mode := range []string{"Join", "joinAtOnce", "settlement"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			tx, err := traced.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			var ledger *Ledger
			switch mode {
			case "Join":
				ctx, ledger = service.Join(ctx, tx)
			case "joinAtOnce":
				ctx, ledger = service.joinAtOnce(ctx, tx)
			case "settlement":
				ledger = &Ledger{service: service, writer: tx, ownTx: true}
				ctx = withLedger(ctx, ledger)
			}
			defer ledger.Discard()
			start := trace.mark()
			if _, _, err := headUnderDocumentLock(ctx, tx, room); err != nil {
				t.Fatal(err)
			}
			cached := ledger.lockedRooms[room]
			if mode != "joinAtOnce" && cached == nil {
				t.Fatal("the head read left no append-gate read to consume")
			}
			ledger.membersAhead = map[string]roomMembersRead{room: {members: []string{"stale-peer"}}}
			if err := lockDocumentRoom(ctx, tx, room); err != nil {
				t.Fatal(err)
			}
			if _, stale := ledger.membersAhead[room]; stale {
				t.Fatal("a repeated room take kept stale room membership")
			}
			if ledger.lockedRooms[room] != cached {
				t.Fatal("a repeated room take replaced the unconsumed append-gate read")
			}
			if mode != "joinAtOnce" {
				locked, read := takeLockedRoom(ctx, tx, room)
				if !locked || read != cached {
					t.Fatal("consuming the append-gate read lost the held room or its cached read")
				}
			}
			if err := lockDocumentRoom(ctx, tx, room); err != nil {
				t.Fatal(err)
			}
			if mode == "joinAtOnce" {
				ledger.sealed = true
				if err := lockDocumentRoom(ctx, tx, room); err != nil {
					t.Fatal(err)
				}
			} else if err := ledger.runQueue(ctx, func(sealed context.Context) error {
				return lockDocumentRoom(sealed, tx, room)
			}); err != nil {
				t.Fatal(err)
			}
			if got := roomLockStatements(trace, tx.Conn(), room, start); got != 1 {
				t.Fatalf("room SQL takes in one transaction = %d, want 1 across cached, consumed and sealed phases", got)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			fresh, err := traced.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer fresh.Rollback(ctx)
			start = trace.mark()
			if err := lockDocumentRoom(ctx, fresh, room); err != nil {
				t.Fatal(err)
			}
			if got := roomLockStatements(trace, fresh.Conn(), room, start); got != 1 {
				t.Fatalf("room SQL takes in a fresh transaction using the old context = %d, want 1", got)
			}
			ledger.Discard()
			if ledger.lockedRooms != nil {
				t.Fatal("Discard retained room ownership")
			}
		})
	}
}

func roomLockStatements(trace *statementTracer, conn *pgx.Conn, room string, since int) int {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	count := 0
	for _, trip := range trace.trips[since:] {
		if trip.conn != conn {
			continue
		}
		for _, statement := range trip.statements {
			if strings.Contains(statement.sql, "pg_advisory_xact_lock(hashtext($1))") && statement.names(room) {
				count++
			}
		}
	}
	return count
}
