package docs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"
)

func TestShadowPrefixUsesTheHeldTransactionAndRestoresItsTimeout(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local statement_timeout = '37s'`); err != nil {
		t.Fatal(err)
	}
	history, err := readHistoryHead(ctx, tx, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	shadow := &roomShadow{service: service, room: artifactID, prefix: persistence.Version(history.head), generation: history.generation, readBound: time.Second}
	state, err := shadow.readPrefix(prefixRead{ctx: ctx, conn: tx})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := buildFork(1, state)
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := renderFragmentMarkdown(doc.GetXmlFragment(fragmentName))
	if err != nil || markdown != "First.\n\nSecond.\n" {
		t.Fatalf("prefix markdown=%q error=%v", markdown, err)
	}
	assertPrefixCallerTimeout(t, tx, "37s")
	shadow.room = "not-a-document-uuid"
	if _, err := shadow.readPrefix(prefixRead{ctx: ctx, conn: tx}); err == nil {
		t.Fatal("an invalid document id returned a prefix")
	}
	assertPrefixCallerTimeout(t, tx, "37s")
}

func TestShadowPrefixRejectsAReplacedGenerationAtTheSameHead(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	closeDocumentRoom(t, service, artifactID)
	before, err := service.persistence.historyHead(t.Context(), artifactID)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.persistence.PruneAfter(t.Context(), artifactID, persistence.Version(before.head), nil); err != nil {
		t.Fatal(err)
	}
	after, err := service.persistence.historyHead(t.Context(), artifactID)
	if err != nil {
		t.Fatal(err)
	}
	if after.head != before.head || after.generation <= before.generation {
		t.Fatalf("history before=%+v after=%+v; want the same head and a newer generation", before, after)
	}
	shadow := &roomShadow{service: service, room: artifactID, prefix: persistence.Version(before.head), generation: before.generation, readBound: time.Second}
	if _, err := shadow.readPrefix(prefixRead{ctx: t.Context()}); !errors.Is(err, errPrefixFolded) {
		t.Fatalf("earlier generation prefix error=%v; want errPrefixFolded", err)
	}
	shadow.generation = after.generation
	if _, err := shadow.readPrefix(prefixRead{ctx: t.Context()}); err != nil {
		t.Fatalf("current generation prefix: %v", err)
	}
}

func TestAPrefixReadOnAHeldConnectionEndsAtItsOneBound(t *testing.T) {
	t.Parallel()
	const (
		bound = 3 * time.Second
		slow  = 2400 * time.Millisecond
		slack = 1200 * time.Millisecond
	)
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local statement_timeout = '37s'`); err != nil {
		t.Fatal(err)
	}
	history, err := readHistoryHead(ctx, tx, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	shadow := &roomShadow{service: service, room: artifactID, prefix: persistence.Version(history.head), generation: history.generation, readBound: bound}
	letGo := func() {}
	defer func() { letGo() }()
	conn := &prefixStallingConn{shadowConn: tx, before: func(statement int) {
		switch statement {
		case 1:
			time.Sleep(slow)
		case 2:
			locker, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			letGo = func() { _ = locker.Rollback(ctx) }
			if _, err := locker.Exec(ctx, `lock table doc_guarded_ranges in access exclusive mode`); err != nil {
				t.Fatal(err)
			}
		}
	}}
	start := time.Now()
	_, err = shadow.readPrefix(prefixRead{ctx: ctx, conn: conn})
	took := time.Since(start)
	letGo()
	if err == nil {
		t.Fatal("the locked prefix read returned before its bound")
	}
	if conn.statements < 2 {
		t.Fatalf("only %d statements ran before failure: %v", conn.statements, err)
	}
	if took > bound+slack {
		t.Errorf("the read took %s, want within its single bound of %s: %v", took, bound, err)
	}
	assertPrefixCallerTimeout(t, tx, "37s")
}

func assertPrefixCallerTimeout(t *testing.T, tx pgx.Tx, want string) {
	t.Helper()
	var timeout string
	if err := tx.QueryRow(context.Background(), `select current_setting('statement_timeout')`).Scan(&timeout); err != nil {
		t.Fatalf("the prefix read broke its caller's transaction: %v", err)
	}
	if timeout != want {
		t.Fatalf("the prefix read left statement_timeout=%q, want %q", timeout, want)
	}
}

type prefixStallingConn struct {
	shadowConn
	before     func(int)
	statements int
}

func (c *prefixStallingConn) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.statements++
	c.before(c.statements)
	return c.shadowConn.Query(ctx, sql, args...)
}

func (c *prefixStallingConn) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.statements++
	c.before(c.statements)
	return c.shadowConn.QueryRow(ctx, sql, args...)
}
