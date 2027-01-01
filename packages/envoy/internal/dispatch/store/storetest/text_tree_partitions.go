package storetest

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// DropTextTreePartition drops from database the text_trees partition of display-tree version, for
// a test of a boot or a store that finds none: a clone of Open's template holds the partition of
// this build's version. It fails t where database holds no such partition.
func DropTextTreePartition(t testing.TB, database *store.Store, version int) {
	t.Helper()
	partition := pgx.Identifier{"public", fmt.Sprintf("text_trees_v%d", version)}.Sanitize()
	if _, err := database.Pool.Exec(context.Background(), `drop table `+partition); err != nil {
		t.Fatalf("drop the partition of display-tree version %d: %v", version, err)
	}
}

func LeaveTextTreePartitionPending(t testing.TB, database *store.Store, name string) {
	t.Helper()
	ctx := context.Background()
	connect := func() *pgx.Conn {
		t.Helper()
		conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatal(err)
		}
		return conn
	}
	holder := connect()
	defer func() { _ = holder.Close(context.Background()) }()
	detacher := connect()
	defer func() { _ = detacher.Close(context.Background()) }()
	held, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := held.Exec(ctx, `select from public.text_trees limit 0`); err != nil {
		t.Fatalf("hold a lock on text_trees: %v", err)
	}
	if _, err := detacher.Exec(ctx, `set statement_timeout = '1s'`); err != nil {
		t.Fatal(err)
	}
	_, err = detacher.Exec(ctx, `alter table public.text_trees detach partition `+pgx.Identifier{"public", name}.Sanitize()+` concurrently`)
	if !store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("the detach of %s beside a holder of text_trees answered %v, want its statement timeout %s", name, err, pgerrcode.QueryCanceled)
	}
	if err := held.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	partitions, err := store.TextTreePartitions(ctx, database.Pool)
	if err != nil {
		t.Fatalf("read the partitions of text_trees: %v", err)
	}
	for _, p := range partitions {
		if p.Name == name && p.DetachPending {
			return
		}
	}
	t.Fatalf("control: %s is not pending after the interrupted detach: %+v", name, partitions)
}
