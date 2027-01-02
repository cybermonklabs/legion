package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/poolguard"
)

type releasingSnapshotArgument struct {
	read    *ReadSnapshot
	refused bool
}

func (a *releasingSnapshotArgument) Value() (driver.Value, error) {
	func() {
		defer func() {
			_, a.refused = recover().(*RefusedMethodError)
		}()
		a.read.Release(context.Background())
	}()
	return "held", nil
}

func TestASnapshotArgumentCannotReleaseItsConnection(t *testing.T) {
	t.Parallel()
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	})
	ctx := poolguard.WithTransactionTracking(t.Context())
	read, err := database.Pool.ReadSnapshot(ctx, &pgx.Batch{})
	if err != nil {
		t.Fatal(err)
	}
	defer read.Release(context.Background())
	read.HoldUntilRelease()
	argument := &releasingSnapshotArgument{read: read}
	var middle pgx.Batch
	middle.Queue("select $1::text", argument)
	if err := read.Tx().SendBatch(ctx, &middle).Close(); err != nil {
		t.Fatal(err)
	}
	if !argument.refused || database.Pool.Stat().AcquiredConns() != 1 || !poolguard.HoldsPooledConnection(ctx) {
		t.Fatalf("a middle batch's argument release refused=%t acquired=%d held=%t", argument.refused, database.Pool.Stat().AcquiredConns(), poolguard.HoldsPooledConnection(ctx))
	}
	argument.refused = false
	var last pgx.Batch
	last.Queue("select $1::text", argument)
	if err := read.Commit(ctx, &last); err != nil {
		t.Fatal(err)
	}
	if !argument.refused {
		t.Fatal("closing argument released its connection")
	}
	read.Release(ctx)
	if database.Pool.Stat().AcquiredConns() != 0 || poolguard.HoldsPooledConnection(ctx) {
		t.Fatal("Release kept the connection after encoding")
	}
}

func TestASnapshotThatTakesNoConnectionMarksNone(t *testing.T) {
	t.Parallel()
	refused := errors.New("snapshot acquisition refused")
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.PrepareConn = func(context.Context, *pgx.Conn) (bool, error) { return true, refused }
	})
	ctx := poolguard.WithTransactionTracking(t.Context())
	if read, err := database.Pool.ReadSnapshot(ctx, &pgx.Batch{}); read != nil || !errors.Is(err, refused) {
		t.Fatalf("read=%v, %v, want the acquisition refusal", read, err)
	}
	if poolguard.HoldsPooledConnection(ctx) || database.Pool.Stat().AcquiredConns() != 0 {
		t.Fatal("a Snapshot that took no connection marked or retained one")
	}
}
