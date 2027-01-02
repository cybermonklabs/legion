//go:build testhooks

package docs

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type ownerLockTracer struct {
	readings, wholeVersions atomic.Uint64
	mu                      sync.Mutex
	open                    map[*pgx.Conn]ownerLockHold
	done                    []ownerLockHold
}

type ownerLockHold struct {
	statements       []string
	workAtLock, work uint64
}

func (u *ownerLockTracer) workDone() uint64 { return pmdoc.RenderWork() + u.readings.Load() }

func (u *ownerLockTracer) codec() doctext.Codec {
	return doctexttest.Codec{ReadFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
		for _, piece := range pieces {
			u.readings.Add(1)
			if piece.Source == doctext.Stored && piece.Place == doctext.Whole {
				u.wholeVersions.Add(1)
			}
		}
		return doctext.Go().Read(ctx, pieces)
	}}
}

func (u *ownerLockTracer) sent(conn *pgx.Conn, statements ...string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, statement := range statements {
		hold, locked := u.open[conn]
		switch {
		case statement == "commit" || statement == "rollback":
			if locked {
				hold.work = u.workDone() - hold.workAtLock
				u.done = append(u.done, hold)
				delete(u.open, conn)
			}
		case locked:
			hold.statements = append(hold.statements, statement)
			u.open[conn] = hold
		case strings.Contains(statement, store.OwnerLockStatement):
			if u.open == nil {
				u.open = map[*pgx.Conn]ownerLockHold{}
			}
			u.open[conn] = ownerLockHold{workAtLock: u.workDone()}
		}
	}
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

func (u *ownerLockTracer) writing(table string) []ownerLockHold {
	u.mu.Lock()
	defer u.mu.Unlock()
	var writers []ownerLockHold
	for _, hold := range u.done {
		if slices.ContainsFunc(hold.statements, func(statement string) bool { return strings.Contains(statement, "insert into "+table) }) {
			writers = append(writers, hold)
		}
	}
	return writers
}

//nolint:paralleltest // pmdoc.RenderWork counts the renders of every goroutine of the process: a pass renders the document that it loads in another one, and a test beside this one would add its own.
func TestAPassReadsAndRendersBeforeItTakesTheLock(t *testing.T) {
	database, writer := blockIndexService(t)
	const uneditedParagraph = "\nA remark that [never closes.\n"
	document := createOwedDocument(t, database, writer, "CORE-1", "", "spec", citedSpec+uneditedParagraph, "")
	settle(t, database, document)
	if tick := reconcileBlockIndex(t, writer, ""); tick.Documents != 1 {
		t.Fatalf("indexing version 1: tick = %#v, want one document", tick)
	}
	edits := [][2]string{{"Other paragraph", "Another paragraph"}, {"Ship it", "Ship it now"}, {"Another paragraph", "One more paragraph"}}
	for _, edit := range edits {
		writeAsAnOlderBuild(t, database, writer, document, edit[0], edit[1])
	}
	tree := liveTree(t, writer, document)
	before := pmdoc.RenderWork()
	if _, err := pmdoc.Render(tree); err != nil {
		t.Fatalf("render the document: %v", err)
	}
	if pmdoc.RenderWork() == before {
		t.Fatal("the render of the document did no render work, so this test would not see one under the lock")
	}

	statements := &ownerLockTracer{}
	passing := blockIndexProcess(t, storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = statements }), "")
	passing.codec = statements.codec()
	if tick := reconcileBlockIndex(t, passing, ""); tick.Documents != 1 {
		t.Fatalf("the pass over three versions that no pass indexed: tick = %#v, want one document", tick)
	}
	if read := statements.wholeVersions.Load(); read < uint64(len(edits)) {
		t.Fatalf("the pass read %d whole versions: want each of the %d that no pass indexed, or this test proves nothing", read, len(edits))
	}
	if version := blockIndexAt(t, database, document); version == nil || *version != 4 {
		t.Fatalf("the blocks stand at version %v after the pass, want 4", version)
	}

	passes := statements.writing("document_indexed_versions")
	if len(passes) != 1 {
		t.Fatalf("%d transactions under an owner's lock recorded an indexed version, want the pass's one", len(passes))
	}
	if work := passes[0].work; work != 0 {
		t.Errorf("under the lock, the pass read or rendered %d times: want none", work)
	}
	versionText := regexp.MustCompile(`artifact_version_text\(`)
	event := regexp.MustCompile(`(?i)\b(from|join)\s+events\b`)
	// The pass appends its own event under the lock, and that statement reads the newest one of the issue.
	appends := regexp.MustCompile(`(?i)\binsert\s+into\s+events\b`)
	ownEvents := store.TupleCausesSQL("tuple_rows")
	for _, statement := range passes[0].statements {
		if versionText.MatchString(statement) {
			t.Errorf("under the lock, the pass reads the text of a version:\n%s", statement)
		}
		if event.MatchString(strings.ReplaceAll(statement, ownEvents, "")) && !appends.MatchString(statement) {
			t.Errorf("under the lock, the pass reads an event:\n%s", statement)
		}
	}
}
