package refs

import (
	"cmp"
	"context"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestARebuildBesideAnEditKeepsTheEditsReferences(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	source := resolverSource(2)
	rebuildFixture(t, database, source, "ACME-1 is the issue this comment names.")
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		insertResolverIssue(t, tx, "ACME-2", 2)
	})

	gate := newReadGate("coalesce(edited_at, created_at) from comments where id")
	defer gate.releaseRebuild()
	rebuilt := gate.rebuild(t, ctx, database)

	owner := store.IssueOwner("ACME-1")
	probe := beginProbe(t, ctx, database.Pool, gate)
	locked := probeRefused(t, ctx, probe, gate, owner)

	edit := func(tx pgx.Tx) {
		lockOwnerOrFail(t, ctx, tx, owner)
		editText(t, ctx, tx,
			`update comments set body = $2 where id = $1::uuid`, "comment", source, editedComment, prefixAuthor)
	}
	gate.order(t, ctx, database.Pool, probe, locked, rebuilt, edit)

	wantRefs(t, database.Pool, "comment", source, []Target{{"issue", "ACME-2"}})
}

func TestARebuildBesideADocumentEditKeepsTheEditsReferences(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	var document string
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		createReferenceProject(t, tx, "ACME")
		insertResolverIssue(t, tx, "ACME-1", 1)
		insertResolverIssue(t, tx, "ACME-2", 2)
		document = insertScopeDocument(t, tx, "ACME-1", "spec", true)
		insertScopeVersion(t, tx, document, 1, "ACME-1 is the issue this document names.")
	})

	gate := newReadGate("from artifact_versions")
	defer gate.releaseRebuild()
	rebuilt := gate.rebuild(t, ctx, database)

	owner := store.IssueOwner("ACME-1")
	probe := beginProbe(t, ctx, database.Pool, gate)
	locked := probeRefused(t, ctx, probe, gate, owner)

	edit := func(tx pgx.Tx) {
		lockOwnerOrFail(t, ctx, tx, owner)
		if _, err := tx.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown) values ($1, 2, $2)
		`, document, editedDocument); err != nil {
			t.Fatalf("write the edited document version: %v", err)
		}
		writeEdges(t, ctx, tx, "artifact", document, editedDocument, model.Actor{})
	}
	gate.order(t, ctx, database.Pool, probe, locked, rebuilt, edit)

	wantRefs(t, database.Pool, "artifact", document, []Target{{"issue", "ACME-2"}})
}

func TestARebuildBesideAProjectDocumentEditKeepsTheEditsReferences(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	var document string
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		createReferenceProject(t, tx, "ACME")
		insertResolverIssue(t, tx, "ACME-1", 1)
		insertResolverIssue(t, tx, "ACME-2", 2)
		document = insertProjectDocument(t, tx, "ACME", "handbook")
		insertScopeVersion(t, tx, document, 1, "ACME-1 is the issue this project document names.")
	})

	gate := newReadGate("from artifact_versions")
	defer gate.releaseRebuild()
	rebuilt := gate.rebuild(t, ctx, database)

	owner := store.ArtifactOwner(document)
	probe := beginProbe(t, ctx, database.Pool, gate)
	locked := probeRefused(t, ctx, probe, gate, owner)

	edit := func(tx pgx.Tx) {
		lockOwnerOrFail(t, ctx, tx, owner)
		if _, err := tx.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown) values ($1, 2, $2)
		`, document, editedDocument); err != nil {
			t.Fatalf("write the edited project document version: %v", err)
		}
		writeEdges(t, ctx, tx, "artifact", document, editedDocument, model.Actor{})
	}
	gate.order(t, ctx, database.Pool, probe, locked, rebuilt, edit)

	wantRefs(t, database.Pool, "artifact", document, []Target{{"issue", "ACME-2"}})
}

func insertProjectDocument(t *testing.T, tx pgx.Tx, project, slug string) string {
	t.Helper()
	var id string
	if err := tx.QueryRow(context.Background(), `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ($1, $2, $2, 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`, project, slug).Scan(&id); err != nil {
		t.Fatalf("insert project document %s: %v", slug, err)
	}
	return id
}

const (
	editedComment  = "ACME-2 is the issue this comment names now."
	editedDocument = "ACME-2 is the issue this document names now."
)

type readGate struct {
	match   string
	once    sync.Once
	read    chan struct{}
	release chan struct{}
	freed   sync.Once
}

func newReadGate(match string) *readGate {
	return &readGate{match: match, read: make(chan struct{}), release: make(chan struct{})}
}

func (g *readGate) releaseRebuild() { g.freed.Do(func() { close(g.release) }) }

func (g *readGate) rebuild(t *testing.T, ctx context.Context, database *store.Store) chan error {
	t.Helper()
	gated := readGatePool{Pool: database.Pool, read: func(sql string) {
		if !strings.Contains(sql, g.match) {
			return
		}
		g.once.Do(func() { close(g.read) })
		<-g.release
	}}
	rebuilt := make(chan error, 1)
	go func() {
		_, err := RebuildAll(ctx, gated, testOrigins)
		rebuilt <- err
	}()
	testwait.Until(t, "the rebuild to read the text this row edits", func() (string, bool) {
		select {
		case <-g.read:
			return "read", true
		case err := <-rebuilt:
			t.Fatalf("the rebuild ended before it read the text this row edits: %v", err)
		default:
		}
		return "running, and not yet at its read of the text", false
	})
	return rebuilt
}

func (g *readGate) order(t *testing.T, ctx context.Context, pool Pool, probe pgx.Tx, locked bool, rebuilt chan error, edit func(pgx.Tx)) {
	t.Helper()
	if locked {
		_ = probe.Rollback(ctx)
		g.releaseRebuild()
		if err := testwait.Receive(t, "the rebuild to finish", rebuilt); err != nil {
			t.Fatalf("rebuild the references: %v", err)
		}
		writeInTx(t, ctx, pool, edit)
		return
	}
	edit(probe)
	if err := probe.Commit(ctx); err != nil {
		t.Fatalf("commit the edit: %v", err)
	}
	g.releaseRebuild()
	if err := testwait.Receive(t, "the rebuild to finish", rebuilt); err != nil {
		t.Fatalf("rebuild the references: %v", err)
	}
}

func beginProbe(t *testing.T, ctx context.Context, pool Pool, gate *readGate) pgx.Tx {
	t.Helper()
	probe, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the edit: %v", err)
	}
	return probe
}

func probeRefused(t *testing.T, ctx context.Context, probe pgx.Tx, gate *readGate, owner store.Owner) bool {
	t.Helper()
	taken, err := store.TryLockOwners(ctx, probe, owner)
	if err != nil {
		_ = probe.Rollback(ctx)
		t.Fatalf("ask whether the rebuild holds the owner lock an edit takes: %v", err)
	}
	return len(taken) == 0
}

func editText(t *testing.T, ctx context.Context, tx pgx.Tx, sql, kind, id, body string, writer model.Actor) {
	t.Helper()
	if _, err := tx.Exec(ctx, sql, id, body); err != nil {
		t.Fatalf("write the edited text: %v", err)
	}
	writeEdges(t, ctx, tx, kind, id, body, writer)
}

func writeEdges(t *testing.T, ctx context.Context, tx pgx.Tx, kind, id, body string, writer model.Actor) {
	t.Helper()
	located := NewReader(ctx, tx, writer, kind, id, testOrigins).Mentions(body)
	if _, err := replaceRefs(ctx, tx, kind, id, text.Refs(located), nil, true); err != nil {
		t.Fatalf("write the edges of the edited text: %v", err)
	}
}

func lockOwnerOrFail(t *testing.T, ctx context.Context, tx pgx.Tx, owner store.Owner) {
	t.Helper()
	if err := store.LockOwner(ctx, tx, owner); err != nil {
		t.Fatalf("lock the source's owner as a writer does: %v", err)
	}
}

func writeInTx(t *testing.T, ctx context.Context, pool Pool, write func(pgx.Tx)) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	defer tx.Rollback(ctx)
	write(tx)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the write: %v", err)
	}
}

func wantRefs(t *testing.T, q store.Queryer, kind, id string, want []Target) {
	t.Helper()
	slices.SortFunc(want, func(a, b Target) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ID, b.ID))
	})
	if got := storedRefs(t, q, kind, id); !reflect.DeepEqual(got, want) {
		t.Errorf("after a rebuild beside an edit the %s stored %v; want %v, the edited text's", kind, got, want)
	}
}

type readGatePool struct {
	Pool
	read func(sql string)
}

func (p readGatePool) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := p.Pool.Begin(ctx)
	if err != nil {
		return tx, err
	}
	return readGateTx{Tx: tx, read: p.read}, nil
}

type readGateTx struct {
	pgx.Tx
	read func(sql string)
}

func (t readGateTx) Unwrapped() pgx.Tx { return t.Tx }

func (t readGateTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return readGateRow{Row: t.Tx.QueryRow(ctx, sql, args...), sql: sql, read: t.read}
}

func (t readGateTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	sqls := make([]string, len(b.QueuedQueries))
	for index, queued := range b.QueuedQueries {
		sqls[index] = queued.SQL
	}
	return readGateBatch{BatchResults: t.Tx.SendBatch(ctx, b), sqls: sqls, read: t.read}
}

type readGateBatch struct {
	pgx.BatchResults
	sqls []string
	read func(sql string)
}

func (b readGateBatch) Close() error {
	err := b.BatchResults.Close()
	for _, sql := range b.sqls {
		b.read(sql)
	}
	return err
}

type readGateRow struct {
	pgx.Row
	sql  string
	read func(sql string)
}

func (r readGateRow) Scan(into ...any) error {
	err := r.Row.Scan(into...)
	r.read(r.sql)
	return err
}
