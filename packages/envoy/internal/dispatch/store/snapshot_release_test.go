package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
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
	read, err := database.Pool.TakeReadSnapshot(ctx, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer read.Release(context.Background())
	argument := &releasingSnapshotArgument{read: read}
	var first pgx.Batch
	first.Queue("select $1::text", argument)
	if err := read.Begin(ctx, &first); err != nil {
		t.Fatal(err)
	}
	if !argument.refused || database.Pool.Stat().AcquiredConns() != 1 || !poolguard.HoldsPooledConnection(ctx) {
		t.Fatalf("opening argument release refused=%t acquired=%d held=%t", argument.refused, database.Pool.Stat().AcquiredConns(), poolguard.HoldsPooledConnection(ctx))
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

func TestAFailedSnapshotTakeMarksNoConnection(t *testing.T) {
	t.Parallel()
	refused := errors.New("snapshot acquisition refused")
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.PrepareConn = func(context.Context, *pgx.Conn) (bool, error) { return true, refused }
	})
	ctx := poolguard.WithTransactionTracking(t.Context())
	if read, err := database.Pool.TakeReadSnapshot(ctx, time.Second); read != nil || !errors.Is(err, refused) {
		t.Fatalf("take=%v, %v, want the acquisition refusal", read, err)
	}
	if poolguard.HoldsPooledConnection(ctx) || database.Pool.Stat().AcquiredConns() != 0 {
		t.Fatal("a failed take marked or retained a connection")
	}
}
