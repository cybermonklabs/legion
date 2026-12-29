package docs

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// ownerLockTracer is a tracer that keeps, for each transaction, the statements that it
// sent once it had asked for an owner's lock.
type ownerLockTracer struct {
	mu   sync.Mutex
	open map[*pgx.Conn][]string
	done [][]string
}

func (u *ownerLockTracer) sent(conn *pgx.Conn, statements ...string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, statement := range statements {
		held, locked := u.open[conn]
		switch {
		case statement == "commit" || statement == "rollback":
			if locked {
				u.done = append(u.done, held)
				delete(u.open, conn)
			}
		case locked:
			u.open[conn] = append(held, statement)
		case strings.Contains(statement, "public.owner_lock("):
			if u.open == nil {
				u.open = map[*pgx.Conn][]string{}
			}
			u.open[conn] = []string{}
		}
	}
}

func (u *ownerLockTracer) holding() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.open) > 0
}

func (u *ownerLockTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	u.sent(conn, data.SQL)
	return ctx
}

func (*ownerLockTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (u *ownerLockTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		u.sent(conn, queued.SQL)
	}
	return ctx
}

func (*ownerLockTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {
}

func (*ownerLockTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (u *ownerLockTracer) writing(table string) [][]string {
	u.mu.Lock()
	defer u.mu.Unlock()
	var writers [][]string
	for _, statements := range u.done {
		if slices.ContainsFunc(statements, func(statement string) bool { return strings.Contains(statement, "insert into "+table) }) {
			writers = append(writers, statements)
		}
	}
	return writers
}

func TestAPassReadsAndRendersBeforeItTakesTheLock(t *testing.T) {
	t.Parallel()
	database, writer := blockIndexService(t)
	document := indexedSpec(t, database, writer)
	for _, edit := range [][2]string{{"Other paragraph", "Another paragraph"}, {"Ship it", "Ship it now"}, {"Another paragraph", "One more paragraph"}} {
		writeAsAnOlderBuild(t, database, writer, document, edit[0], edit[1])
	}

	statements := &ownerLockTracer{}
	passing := blockIndexProcess(t, storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = statements }), "")
	if tick := reconcileBlockIndex(t, passing, ""); tick.Documents != 1 {
		t.Fatalf("the pass over three versions that no pass indexed: tick = %#v, want one document", tick)
	}
	if version := blockIndexAt(t, database, document); version == nil || *version != 4 {
		t.Fatalf("the blocks stand at version %v after the pass, want 4", version)
	}

	passes := statements.writing("document_indexed_versions")
	if len(passes) != 1 {
		t.Fatalf("%d transactions under an owner's lock recorded an indexed version, want the pass's one", len(passes))
	}
	versionText := regexp.MustCompile(`artifact_version_text\(`)
	event := regexp.MustCompile(`(?i)\b(from|join)\s+events\b`)
	for _, statement := range passes[0] {
		if versionText.MatchString(statement) {
			t.Errorf("under the lock, the pass reads the text of a version:\n%s", statement)
		}
		if event.MatchString(statement) {
			t.Errorf("under the lock, the pass reads an event:\n%s", statement)
		}
	}
}
