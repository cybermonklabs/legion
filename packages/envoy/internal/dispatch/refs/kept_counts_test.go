package refs

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

type keptWorld struct {
	t        *testing.T
	ctx      context.Context
	database *store.Store
	pools    [2]*store.Pool
	workers  [2]*KeptCounts
	readers  []model.Actor
	ids      keptIDs
}

type keptIDs struct {
	ask, other, bare, source, comment, message, private, artifact string
}

var (
	keptAlice = model.Actor{Kind: "user", ID: "alice"}
	keptBob   = model.Actor{Kind: "user", ID: "bob"}
)

func newKeptWorld(t *testing.T) *keptWorld {
	t.Helper()
	ctx := t.Context()
	database := storetest.Open(t)
	second, err := store.Open(ctx, database.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the second process's pool: %v", err)
	}
	t.Cleanup(second.Pool.Close)
	w := &keptWorld{
		t: t, ctx: ctx, database: database,
		pools:   [2]*store.Pool{database.Pool, second.Pool},
		readers: []model.Actor{{}, keptAlice, keptBob},
		ids: keptIDs{
			ask: uuid.NewString(), other: uuid.NewString(), bare: uuid.NewString(), source: uuid.NewString(),
			comment: uuid.NewString(), message: uuid.NewString(), private: uuid.NewString(), artifact: uuid.NewString(),
		},
	}
	w.workers = [2]*KeptCounts{{Pool: w.pools[0]}, {Pool: w.pools[1]}}
	id := w.ids
	w.replica(`
		insert into projects (key, name, default_assignee) values ('KEPT', 'KEPT project', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values ('KEPT-1', 'KEPT', 1, 'Kept', '{"kind":"user","id":"alice"}', 'U');
		insert into asks (id, issue_key, author, question) values
			($1::uuid, 'KEPT-1', '{"kind":"user","id":"alice"}', 'Which way?'), ($2::uuid, 'KEPT-1', '{"kind":"user","id":"alice"}', 'Which other way?'),
			($3::uuid, 'KEPT-1', '{"kind":"user","id":"alice"}', 'Which bare way?'), ($4::uuid, 'KEPT-1', '{"kind":"user","id":"alice"}', 'Which source?');
		insert into comments (id, issue_key, author, body) values ($5::uuid, 'KEPT-1', '{"kind":"user","id":"alice"}', 'A comment.');
		insert into artifacts (id, slug, name, kind, created_by, ref_key, project_key) values ($8::uuid, 'doc', 'Doc', 'doc', '{}', 'KEPT/doc', 'KEPT');
		insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
			values ($5::uuid, 'b1', 'comment/' || $5 || '#b1', 1, 'paragraph', 's', 'e', 1, now());
		insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind)
			values ($5::uuid, 'b1', 'comment/' || $5 || '#b1', 'ask', $1, 'mentions');
		insert into refs (from_kind, from_id, to_kind, to_id, kind) values
			('comment', $5, 'ask', $1, 'mentions'), ('comment', $5, 'ask', $2, 'mentions'), ('comment', $7, 'ask', $1, 'mentions');
		insert into ask_blocks (ask_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at) values
			($1::uuid, 'p1', 'ask/' || $1 || '#p1', 1, 'question', 's', 'e', 1, now()),
			($1::uuid, 'p2', 'ask/' || $1 || '#p2', 2, 'option', 's', 'e', 1, now()),
			($4::uuid, 'b1', 'ask/' || $4 || '#b1', 1, 'question', 's', 'e', 1, now());
		insert into ask_block_refs (ask_id, block_id, from_node, to_kind, to_id, kind)
			values ($4::uuid, 'b1', 'ask/' || $4 || '#b1', 'ask', $1, 'mentions');
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
			values ($8::uuid, 'b1', 'KEPT/doc#b1', 'ask', $1, 'mentions', 1);
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event) values
			('block', 'KEPT/doc#b2', 'paragraph', 'project', 'live', '{}', now(), '{}', 0),
			('comment', $7, 'comment', 'author', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0);
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('block', 'KEPT/doc#b2', 'mentions', 'ask', $1, now(), '{}', 0, true);
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
			values ($8::uuid, 'b2', 'KEPT/doc#b2', 'ask', $1, 'mentions', 1, 'block', 'KEPT/doc#b2');
	`, id.ask, id.other, id.bare, id.source, id.comment, id.message, id.private, id.artifact)
	w.write(`
		insert into messages (id, issue_key, author, body) values ($1::uuid, 'KEPT-1', '{"kind":"user","id":"alice"}', 'A message.');
		insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
			values ($1::uuid, 'b1', 'message/' || $1 || '#b1', 1, 'paragraph', 's', 'e', now(), now());
		insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id, kind)
			values ($1::uuid, 'b1', 'message/' || $1 || '#b1', 'ask_block', 'ask/' || $2 || '#p2', 'mentions')`, id.message, id.ask)
	w.write(`delete from comments where id = $1::uuid; select message_comments_make(array[$1::uuid])`, id.message)
	w.settle()
	w.requireAsLive("after the world's first counts")
	w.requireStored(id.ask, "after the world's first counts")
	if live := w.live(w.pools[0], model.Actor{}, []string{id.ask}); live[id.ask] < 5 {
		t.Fatalf("the world's ask counts %d links for a reader who proves no author, want its 5 arms' links: %v", live[id.ask], live)
	}
	w.asWorker(`update backlink_counts set count = count + 100 where target_id = $1`, id.ask)
	if kept, live := w.kept(w.pools[1], model.Actor{}, []string{id.ask}, keptChecks{}), w.live(w.pools[1], model.Actor{}, []string{id.ask}); kept[id.ask] != live[id.ask]+100 {
		t.Fatalf("with the ask's stored count set 100 too high, the kept read answers %d against the live %d: it does not read the stored count", kept[id.ask], live[id.ask])
	}
	w.asWorker(`update backlink_counts set count = count - 100 where target_id = $1`, id.ask)
	return w
}

func keptSQL(text string, args ...string) string {
	for n := len(args); n >= 1; n-- {
		text = strings.ReplaceAll(text, "$"+strconv.Itoa(n), store.QuoteLiteral(args[n-1]))
	}
	return text
}

func (w *keptWorld) replica(text string, args ...string) {
	w.t.Helper()
	w.inTx(true, text, args...)
}

func (w *keptWorld) write(text string, args ...string) {
	w.t.Helper()
	w.inTx(false, text, args...)
}

func (w *keptWorld) inTx(replica bool, text string, args ...string) {
	w.t.Helper()
	tx, err := w.pools[0].Begin(w.ctx)
	if err != nil {
		w.t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(w.ctx) }()
	if replica {
		if _, err := tx.Exec(w.ctx, `set local session_replication_role = replica`); err != nil {
			w.t.Fatalf("take the replica role: %v", err)
		}
	}
	if _, err := tx.Exec(w.ctx, keptSQL(text, args...)); err != nil {
		w.t.Fatalf("%s: %v", strings.TrimSpace(text), err)
	}
	if err := tx.Commit(w.ctx); err != nil {
		w.t.Fatalf("commit: %v", err)
	}
}

func (w *keptWorld) settle() {
	w.t.Helper()
	for range 500 {
		worked := false
		for _, worker := range w.workers {
			worker.fill, worker.fillAfter = nil, w.workers[0].clock().Now().Add(-1)
			did, err := worker.Pass(w.ctx)
			if err != nil {
				w.t.Fatalf("a worker's unit: %v", err)
			}
			worked = worked || did
		}
		if !worked {
			w.requireCountsNameAsks()
			return
		}
	}
	w.t.Fatal("the workers still had work after 500 units")
}

func (w *keptWorld) requireCountsNameAsks() {
	w.t.Helper()
	rows, err := w.pools[0].Query(w.ctx, `
		select c.target_kind || ' ' || c.target_id from backlink_counts c
		where not exists (select 1 from asks a where a.id::text = c.target_id) and not (c.target_id = any($1))
		order by 1`, []string{w.ids.ask, w.ids.other, w.ids.bare, w.ids.source})
	if err != nil {
		w.t.Fatalf("read the counts of targets that are no ask: %v", err)
	}
	strays, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		w.t.Fatalf("read the counts of targets that are no ask: %v", err)
	}
	if len(strays) > 0 {
		w.t.Fatalf("the workers stored counts of targets that are no ask: %v", strays)
	}
}

func (w *keptWorld) kept(pool *store.Pool, who model.Actor, ids []string, skip keptChecks) map[string]int {
	w.t.Helper()
	statement, args, err := keptAskCountStatementWith(w.ctx, who, ids, skip)
	if err != nil {
		w.t.Fatalf("build the kept read: %v", err)
	}
	rows, err := pool.Query(w.ctx, statement, args...)
	if err != nil {
		w.t.Fatalf("the kept read: %v", err)
	}
	defer rows.Close()
	counts := map[string]int{}
	if err := scanBacklinkCounts(rows, "ask", counts); err != nil {
		w.t.Fatalf("the kept read: %v", err)
	}
	return counts
}

func (w *keptWorld) live(pool *store.Pool, who model.Actor, ids []string) map[string]int {
	w.t.Helper()
	counts, err := BacklinkCounts(w.ctx, pool, who, "ask", ids, AskBacklinkExclusions)
	if err != nil {
		w.t.Fatalf("the live count: %v", err)
	}
	return counts
}

func (w *keptWorld) reads() [][]string {
	all := []string{w.ids.ask, w.ids.other, w.ids.bare, w.ids.source}
	reads := [][]string{all}
	for _, ask := range all {
		reads = append(reads, []string{ask})
	}
	return reads
}

func (w *keptWorld) requireAsLive(when string) {
	w.t.Helper()
	for process, pool := range w.pools {
		for _, who := range w.readers {
			for _, ids := range w.reads() {
				if kept, live := w.kept(pool, who, ids, keptChecks{}), w.live(pool, who, ids); !maps.Equal(kept, live) {
					w.t.Fatalf("%s, process %d's read of %v as %+v answers %v, want the live statement's %v", when, process+1, ids, who, kept, live)
				}
			}
		}
	}
}

func (w *keptWorld) requireControlDiffers(skip keptChecks, when string) {
	w.t.Helper()
	for _, pool := range w.pools {
		for _, who := range w.readers {
			for _, ids := range w.reads() {
				if !maps.Equal(w.kept(pool, who, ids, skip), w.live(pool, who, ids)) {
					return
				}
			}
		}
	}
	w.t.Fatalf("%s, every read with %+v left out answers as the live statement: the case shows nothing that check catches", when, skip)
}

func (w *keptWorld) requireStored(ask, when string) {
	w.t.Helper()
	var stored bool
	if err := w.pools[0].QueryRow(w.ctx, `
		select exists (select 1 from backlink_counts c where c.target_kind = 'ask' and c.target_id = $1 and c.definition = $2
			and c.storage = `+keptCountStorage+`)
			and not exists (select 1 from backlink_marks m where m.target_kind = 'ask' and m.target_id = $1)
			and not exists (select 1 from backlink_pending)`, ask, keptAskCountDefinition()).Scan(&stored); err != nil {
		w.t.Fatalf("read whether ask %s's count is stored: %v", ask, err)
	}
	if !stored {
		w.t.Fatalf("%s, no read answers ask %s's stored count: %s", when, ask, w.state())
	}
}

func (w *keptWorld) state() string {
	var storage, rows, marks, pending string
	_ = w.pools[0].QueryRow(w.ctx, `select `+keptCountStorage+`,
		(select coalesce(string_agg(target_id || ' ' || count || ' ' || left(storage, 8) || ' ' || left(definition, 8), '; '), '') from backlink_counts),
		(select coalesce(string_agg(target_id, ' '), '') from backlink_marks),
		(select coalesce(string_agg(kind || ':' || key, ' '), '') from backlink_pending)`).Scan(&storage, &rows, &marks, &pending)
	return "storage " + storage + ", rows " + rows + ", marks " + marks + ", pending " + pending
}

func (w *keptWorld) change(skip keptChecks, apply func()) {
	w.t.Helper()
	apply()
	w.requireAsLive("before the workers count the change")
	w.requireControlDiffers(skip, "before the workers count the change")
	w.settle()
	w.requireAsLive("after the workers count the change")
	w.requireStored(w.ids.ask, "after the workers count the change")
}

func (w *keptWorld) unchanged(when string, apply func()) {
	w.t.Helper()
	apply()
	var marks, pending int
	if err := w.pools[0].QueryRow(w.ctx, `select (select count(*) from backlink_marks), (select count(*) from backlink_pending)`).Scan(&marks, &pending); err != nil {
		w.t.Fatalf("read the marks after %s: %v", when, err)
	}
	if marks+pending > 0 {
		w.t.Fatalf("after %s, %d marks and %d pending rows stand: %s", when, marks, pending, w.state())
	}
	w.requireStored(w.ids.ask, "after "+when)
}

func (w *keptWorld) requireReached(ask, when string) {
	w.t.Helper()
	var reached bool
	if err := w.pools[0].QueryRow(w.ctx, `with `+keptPendingRead+`
		select exists (select 1 from backlink_marks m where m.target_kind = 'ask' and m.target_id = $1)
			or exists (select 1 from pending_reached r where r.ask = $1)`, ask).Scan(&reached); err != nil {
		w.t.Fatalf("read whether ask %s is marked %s: %v", ask, when, err)
	}
	if !reached {
		w.t.Fatalf("%s, no mark of ask %s stands and no pending row reaches it: %s", when, ask, w.state())
	}
}

func (w *keptWorld) liveOfEach(ask string) []int {
	w.t.Helper()
	counts := make([]int, len(w.readers))
	for i, who := range w.readers {
		counts[i] = w.live(w.pools[0], who, []string{ask})[ask]
	}
	return counts
}

func (w *keptWorld) narrowTrigger(table, name string, narrow func(definition string) string) {
	w.t.Helper()
	var definition string
	if err := w.pools[0].QueryRow(w.ctx, `select pg_get_triggerdef(t.oid) from pg_trigger t where t.tgrelid = $1::regclass and t.tgname = $2`,
		table, name).Scan(&definition); err != nil {
		w.t.Fatalf("read the trigger %s: %v", name, err)
	}
	narrowed := narrow(definition)
	if narrowed == definition {
		w.t.Fatalf("the trigger %s was not narrowed: %s", name, definition)
	}
	w.exec(`drop trigger ` + name + ` on ` + table)
	w.exec(narrowed)
	w.exec(`alter table ` + table + ` enable always trigger ` + name)
	var manifest string
	if err := w.pools[0].QueryRow(w.ctx, keptCountManifestSQL).Scan(&manifest); err != nil {
		w.t.Fatalf("read the manifest of the narrowed triggers: %v", err)
	}
	w.workers[0].manifest, w.workers[1].manifest = manifest, manifest
}

func (w *keptWorld) asWorker(text string, args ...string) {
	w.t.Helper()
	w.write(`set local dispatch.backlink_counts_worker = 'on';`+text, args...)
}

func (w *keptWorld) refused(statements ...string) {
	w.t.Helper()
	for _, replica := range []bool{false, true} {
		for _, statement := range statements {
			tx, err := w.pools[0].Begin(w.ctx)
			if err != nil {
				w.t.Fatalf("begin: %v", err)
			}
			if replica {
				if _, err := tx.Exec(w.ctx, `set local session_replication_role = replica`); err != nil {
					w.t.Fatalf("take the replica role: %v", err)
				}
			}
			_, err = tx.Exec(w.ctx, statement)
			_ = tx.Rollback(w.ctx)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || !strings.Contains(pgErr.Message, "kept backlink counts") {
				w.t.Fatalf("%s (replica %v) was not refused by a guard: %v", statement, replica, err)
			}
		}
	}
}

func (w *keptWorld) dump(args ...string) string {
	w.t.Helper()
	if _, err := exec.LookPath("pg_dump"); err != nil {
		testdb.SkipOutsideCI(w.t, "pg_dump is not on PATH, and this case dumps the database with it: install PostgreSQL 18's client (postgresql-client-18)")
	}
	path := filepath.Join(w.t.TempDir(), "dump")
	if _, err := dbcompare.Client(w.t.Context(), dbcompare.Command{
		Program:     "pg_dump",
		Shown:       strings.Join(append([]string{"--format=custom"}, args...), " "),
		DatabaseURL: w.pools[0].Config().ConnString(),
		Args:        append([]string{"--format=custom", "--file=" + path}, args...),
	}); err != nil {
		w.t.Fatal(err)
	}
	return path
}

func (w *keptWorld) restore(path string, args ...string) {
	w.t.Helper()
	if _, err := exec.LookPath("pg_restore"); err != nil {
		testdb.SkipOutsideCI(w.t, "pg_restore is not on PATH, and this case restores the database with it: install PostgreSQL 18's client (postgresql-client-18)")
	}
	if _, err := dbcompare.Client(w.t.Context(), dbcompare.Command{
		Program:     "pg_restore",
		Shown:       strings.Join(append([]string{"--exit-on-error"}, args...), " "),
		DatabaseURL: w.pools[0].Config().ConnString(),
		Args:        append(append([]string{"--exit-on-error"}, args...), path),
	}); err != nil {
		w.t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		w.t.Fatal(err)
	}
}

func (w *keptWorld) functionDefinition(signature string) string {
	w.t.Helper()
	var definition string
	if err := w.pools[0].QueryRow(w.ctx, `select pg_get_functiondef($1::regprocedure)`, signature).Scan(&definition); err != nil {
		w.t.Fatalf("read %s: %v", signature, err)
	}
	return definition
}

func (w *keptWorld) exec(statement string) {
	w.t.Helper()
	if _, err := w.pools[0].Exec(w.ctx, statement); err != nil {
		w.t.Fatalf("%s: %v", statement, err)
	}
}

func keptRetryable(err error) bool {
	return store.ReadSQLState(err).Is(pgerrcode.SerializationFailure, pgerrcode.DeadlockDetected)
}

// The stored count of an ask stands 100 too high, which tells who it answers: a reader of every project, before a project is
// private and after, and nobody else. A limited member and a full member outside the private project get the live count. The
// stored count is the server's, so it also holds a source that no project places.
func TestAKeptCountAnswersAReaderOfEveryProjectAlone(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	w.asWorker(`update backlink_counts set count = count + 100 where target_id = $1`, w.ids.ask)
	everyProject := func() []string {
		t.Helper()
		rows, err := w.pools[0].Query(w.ctx, `select key from projects order by key`)
		if err != nil {
			t.Fatal(err)
		}
		keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return keys
	}
	requireStored := func(reader string, viewer model.Viewer, stored bool) {
		t.Helper()
		who := keptAlice
		who.Viewer = &viewer
		for _, ids := range [][]string{{w.ids.ask}, {w.ids.ask, w.ids.other}} {
			kept, live := w.kept(w.pools[0], who, ids, keptChecks{})[w.ids.ask], w.live(w.pools[0], who, ids)[w.ids.ask]
			want := live
			if stored {
				everybody := keptAlice
				everybody.Viewer = model.ServerViewer
				want = w.live(w.pools[0], everybody, ids)[w.ids.ask] + 100
			}
			if live == 0 || kept != want {
				t.Errorf("%s reads %d for the ask among %d, where the live count is %d; want %d", reader, kept, len(ids), live, want)
			}
		}
	}
	public := everyProject()
	requireStored("the server", *model.ServerViewer, true)
	requireStored("a full member while no project is private", model.Viewer{Person: "alice", Open: true, Sees: public}, true)
	requireStored("a full member who learns that one is private, and sees each", model.Viewer{Person: "alice", Open: true, AnyPrivate: true, Sees: public}, true)
	requireStored("a limited member of each project", model.Viewer{Person: "carol", Restricted: true, AnyPrivate: true, Sees: public}, false)

	tx, err := w.pools[0].Begin(w.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(w.ctx)
	createPrivateReferenceProject(t, tx, "PRIV")
	if err := tx.Commit(w.ctx); err != nil {
		t.Fatal(err)
	}
	requireStored("a full member outside the private project", model.Viewer{Person: "bob", Open: true, AnyPrivate: true, Sees: public}, false)
	requireStored("a member of the private project", model.Viewer{Person: "alice", Open: true, AnyPrivate: true, Sees: everyProject()}, true)
	requireStored("the server beside a private project", *model.ServerViewer, true)
}
