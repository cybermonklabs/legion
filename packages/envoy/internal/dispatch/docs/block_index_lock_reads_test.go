//go:build testhooks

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

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type ownerLockTracer struct {
	mu   sync.Mutex
	open map[*pgx.Conn]ownerLockHold
	done []ownerLockHold
	// beforeStatement runs before each statement is noted and sent.
	beforeStatement func(statement string)
}

type ownerLockHold struct {
	statements               []string
	workAtLock, renderedWork uint64
}

func (u *ownerLockTracer) sent(conn *pgx.Conn, statements ...string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, statement := range statements {
		hold, locked := u.open[conn]
		switch {
		case statement == "commit" || statement == "rollback":
			if locked {
				hold.renderedWork = pmdoc.RenderWork() - hold.workAtLock
				u.done = append(u.done, hold)
				delete(u.open, conn)
			}
		case locked:
			hold.statements = append(hold.statements, statement)
			u.open[conn] = hold
		case strings.Contains(statement, "public.owner_lock("):
			if u.open == nil {
				u.open = map[*pgx.Conn]ownerLockHold{}
			}
			u.open[conn] = ownerLockHold{workAtLock: pmdoc.RenderWork()}
		}
	}
}

func (u *ownerLockTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if u.beforeStatement != nil {
		u.beforeStatement(data.SQL)
	}
	u.sent(conn, data.SQL)
	return ctx
}

func (*ownerLockTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (u *ownerLockTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		if u.beforeStatement != nil {
			u.beforeStatement(queued.SQL)
		}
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
	wholeRender := pmdoc.RenderWork() - before

	statements := &ownerLockTracer{}
	passing := blockIndexProcess(t, storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = statements }), "")
	before = pmdoc.RenderWork()
	if tick := reconcileBlockIndex(t, passing, ""); tick.Documents != 1 {
		t.Fatalf("the pass over three versions that no pass indexed: tick = %#v, want one document", tick)
	}
	if work := pmdoc.RenderWork() - before; wholeRender == 0 || work < uint64(len(edits))*wholeRender {
		t.Fatalf("the pass did render work of %d, and the render of one whole version is work of %d: want each of %d versions rendered, or this test proves nothing",
			work, wholeRender, len(edits))
	}
	if version := blockIndexAt(t, database, document); version == nil || *version != 4 {
		t.Fatalf("the blocks stand at version %v after the pass, want 4", version)
	}

	passes := statements.writing("document_indexed_versions")
	if len(passes) != 1 {
		t.Fatalf("%d transactions under an owner's lock recorded an indexed version, want the pass's one", len(passes))
	}
	if work := passes[0].renderedWork; work != 0 {
		t.Errorf("under the lock, the pass did render work of %d on the paragraph that no edit changed, which only the render of a whole version reaches (work of %d each): want none",
			work, wholeRender)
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

// nodeReads notes the blocks whose pages a statement reads by their node, until an owner's lock is asked for.
type nodeReads struct {
	ownerLockTracer
	beforeLock []string
}

func (r *nodeReads) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "b.node_id = added.node") && !r.asked() {
		for _, arg := range data.Args {
			blocks, _ := arg.([]string)
			r.beforeLock = append(r.beforeLock, blocks...)
		}
	}
	return r.ownerLockTracer.TraceQueryStart(ctx, conn, data)
}

func TestAPassReadsThePagesOfTheListedBlocksBeforeItTakesTheLock(t *testing.T) {
	t.Parallel()
	database, writer := batchService(t)
	d := newBatchedDocument(t, database, writer, "read-ahead", "A paragraph.\n\n"+requirements(3))
	reads := &nodeReads{}
	d.watch(blockIndexProcess(t, storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = reads }), ""))
	d.requirePass(testwait.Context(t), t, "the first index")
	slices.Sort(reads.beforeLock)
	if want := []string{"r0", "r1", "r2"}; !slices.Equal(reads.beforeLock, want) {
		t.Errorf("before the lock, the pass read the pages of the blocks %v, want those of the %d requirements: %v", reads.beforeLock, len(want), want)
	}
}
