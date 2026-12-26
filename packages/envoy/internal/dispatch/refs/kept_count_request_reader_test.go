package refs

import (
	"context"
	"errors"
	"flag"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var updateKeptCountReader = flag.Bool("update-kept-count-reader", false, "Write fixed kept-count request-reader migration SQL")

func TestKeptCountRequestReaderMigrationMatchesRenderer(t *testing.T) {
	const path = "../store/migrations/20261225210000_kept_count_request_reader.up.sql"
	rendered := KeptCountRequestReaderSQL()
	if *updateKeptCountReader {
		if err := os.WriteFile(path, []byte(rendered), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	held, err := store.MigrationText(20261225210000)
	if err != nil {
		t.Fatal(err)
	}
	if held != rendered {
		t.Fatal("fixed kept-count reader differs from its builders; render it with -update-kept-count-reader")
	}
}

type keptRequestFixture struct {
	t            *testing.T
	ctx          context.Context
	database     *store.Store
	worker       KeptCounts
	ask, comment string
}

func newKeptRequestFixture(t *testing.T) *keptRequestFixture {
	t.Helper()
	f := &keptRequestFixture{t: t, ctx: t.Context(), database: storetest.Open(t), ask: uuid.NewString(), comment: uuid.NewString()}
	f.worker.Pool = f.database.Pool
	for _, step := range []struct {
		sql  string
		args []any
	}{
		{`insert into projects (key, name, default_assignee) values ('KR', 'Kept reader', 'alice@d.example')`, nil},
		{`insert into issues (key, project_key, number, title, created_by, rank) values ('KR-1', 'KR', 1, 'Target', '{"kind":"user","id":"alice"}', 'a')`, nil},
		{`insert into asks (id, issue_key, author, question) values ($1::uuid, 'KR-1', '{"kind":"user","id":"alice"}', 'Which?')`, []any{f.ask}},
		{`insert into comments (id, issue_key, author, body) values ($1::uuid, 'KR-1', '{"kind":"user","id":"alice"}', 'Citation')`, []any{f.comment}},
		{`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'ask', $2, 'mentions')`, []any{f.comment, f.ask}},
	} {
		if _, err := f.database.Pool.Exec(f.ctx, step.sql, step.args...); err != nil {
			t.Fatal(err)
		}
	}
	f.settle()
	return f
}

func (f *keptRequestFixture) settle() {
	f.t.Helper()
	f.worker.fill, f.worker.fillAfter = nil, f.worker.clock().Now().Add(-1)
	for range 500 {
		worked, err := f.worker.Pass(f.ctx)
		if err != nil {
			f.t.Fatal(err)
		}
		if !worked {
			return
		}
	}
	f.t.Fatal("kept reader fixture did not settle")
}

func (f *keptRequestFixture) begin() pgx.Tx {
	f.t.Helper()
	tx, err := f.database.Pool.Begin(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func (f *keptRequestFixture) viewer(tx pgx.Tx, person, projects, open string) {
	f.t.Helper()
	if _, err := tx.Exec(f.ctx, `set local role dispatch_app`); err != nil {
		f.t.Fatal(err)
	}
	if _, err := tx.Exec(f.ctx, `select set_config('dispatch.viewer_sees', $1, true), set_config('dispatch.viewer_open', $2, true),
		set_config('dispatch.viewer_person', $3, true), set_config('dispatch.viewer_session', '', true), set_config('dispatch.viewer_project', '', true)`, projects, open, person); err != nil {
		f.t.Fatal(err)
	}
}

func (f *keptRequestFixture) poison(tx pgx.Tx, count int) {
	f.t.Helper()
	if _, err := tx.Exec(f.ctx, `set local dispatch.backlink_counts_worker = on`); err != nil {
		f.t.Fatal(err)
	}
	if _, err := tx.Exec(f.ctx, `update backlink_counts set count = $2 where target_kind = 'ask' and target_id = $1`, f.ask, count); err != nil {
		f.t.Fatal(err)
	}
}

func (f *keptRequestFixture) read(tx pgx.Tx, who model.Actor, ids []string) map[string]int {
	f.t.Helper()
	counts := map[string]int{}
	batch := &pgx.Batch{}
	if err := QueueAskBacklinkCounts(f.ctx, batch, who, ids, counts); err != nil {
		f.t.Fatal(err)
	}
	if err := tx.SendBatch(f.ctx, batch).Close(); err != nil {
		f.t.Fatal(err)
	}
	return counts
}

func TestKeptCountRequestReaderKeepsZeroAndMixedMisses(t *testing.T) {
	f := newKeptRequestFixture(t)
	other := uuid.NewString()
	if _, err := f.database.Pool.Exec(f.ctx, `insert into asks (id, issue_key, author, question) values ($1::uuid, 'KR-1', '{"kind":"user","id":"alice"}', 'Missing count?')`, other); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.Pool.Exec(f.ctx, `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'ask', $2, 'mentions')`, f.comment, other); err != nil {
		t.Fatal(err)
	}
	tx := f.begin()
	f.poison(tx, 0)
	f.viewer(tx, "bob", "KR", "true")
	got := f.read(tx, keptBob, []string{f.ask, other})
	if got[f.ask] != 0 || got[other] != 1 {
		t.Fatalf("zero hit plus missing row = %v, want zero and one", got)
	}
	var hits, zero int
	if err := tx.QueryRow(f.ctx, `select count(*), count(*) filter (where kept_count = 0) from public.dispatch_kept_ask_counts_v1($1, $2, $3)`, []string{f.ask, other}, keptAskCountDefinition(), VisibilityArg(keptBob)).Scan(&hits, &zero); err != nil {
		t.Fatal(err)
	}
	if hits != 1 || zero != 1 {
		t.Fatalf("stored reader hits=%d zero=%d, want one zero hit", hits, zero)
	}
}

func TestKeptCountRequestReaderAppliesCredentialDeltas(t *testing.T) {
	f := newKeptRequestFixture(t)
	const node = "kept-reader-interaction"
	if _, err := f.database.Pool.Exec(f.ctx, `insert into graph_nodes
		(kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event)
		values ('interaction',$1,'interaction','author','live','{}',now(),
			'{"kind":"session","id":"kept-reader-session","owner":"carol"}',0)`, node); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.Pool.Exec(f.ctx, `insert into refs (from_kind,from_id,to_kind,to_id,kind)
		values ('interaction',$1,'ask',$2,'mentions')`, node, f.ask); err != nil {
		t.Fatal(err)
	}
	f.settle()
	tx := f.begin()
	f.poison(tx, 50)
	owner := "carol"
	credential := model.Actor{Kind: "session", ID: "kept-reader-session", Owner: &owner}
	f.viewer(tx, owner, "KR", "true")
	if got := f.read(tx, credential, []string{f.ask}); got[f.ask] != 51 {
		t.Fatalf("credential-specific stored count = %v, want base 50 plus delta one", got)
	}
	f.viewer(tx, "bob", "KR", "true")
	if got := f.read(tx, keptBob, []string{f.ask}); got[f.ask] != 50 {
		t.Fatalf("different credential read stored delta: %v, want base 50", got)
	}
}

func TestKeptCountRequestReaderRejectsHiddenTargetsBeforeHits(t *testing.T) {
	for _, shape := range []string{"reader", "copied reader", "stored copy", "missing"} {
		t.Run(shape, func(t *testing.T) {
			f := newKeptRequestFixture(t)
			tx := f.begin()
			switch shape {
			case "reader":
				if _, err := tx.Exec(f.ctx, `update asks set reader_person = 'alice' where id = $1::uuid`, f.ask); err != nil {
					t.Fatal(err)
				}
			case "copied reader":
				if _, err := tx.Exec(f.ctx, `update asks set copied_reader_people = '{alice}' where id = $1::uuid`, f.ask); err != nil {
					t.Fatal(err)
				}
			case "stored copy":
				if _, err := tx.Exec(f.ctx, `set local session_replication_role = replica`); err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(f.ctx, `insert into graph_nodes (kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event,
					subject_project,target_project_keys,target_owner_required,target_parties,copied_project_keys,copied_owner_required,copied_parties,reader_person)
					values ('ask',$1,'ask','project','live','{}',now(),'{}',0,'KR','{}',false,'{}','{}',false,'{}','alice')
					on conflict (kind,id) do update set reader_person = 'alice'`, f.ask); err != nil {
					t.Fatal(err)
				}
			case "missing":
				if _, err := tx.Exec(f.ctx, `delete from asks where id = $1::uuid`, f.ask); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := tx.Exec(f.ctx, `set local dispatch.backlink_counts_worker = on`); err != nil {
				t.Fatal(err)
			}
			for _, query := range []string{`delete from backlink_marks`, `delete from backlink_pending`} {
				if _, err := tx.Exec(f.ctx, query); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := tx.Exec(f.ctx, `update backlink_counts set storage = `+keptCountStorage+`, source_restricted = false, count = 91 where target_id = $1`, f.ask); err != nil {
				t.Fatal(err)
			}
			f.viewer(tx, "bob", "KR", "true")
			var candidates int
			if err := tx.QueryRow(f.ctx, `select count(*) from public.dispatch_kept_ask_counts_v1($1,$2,$3)`, []string{f.ask}, keptAskCountDefinition(), VisibilityArg(keptBob)).Scan(&candidates); err != nil {
				t.Fatal(err)
			}
			if candidates != 1 {
				t.Fatalf("hidden target control has %d stored candidates, want one", candidates)
			}
			if got := f.read(tx, keptBob, []string{f.ask}); len(got) != 0 {
				t.Fatalf("all-project reader sees hidden %s target count %v", shape, got)
			}
		})
	}
}

// The ask stays visible while the graph's copy of one of its parts is restricted, so only the stored
// count's own eligibility keeps the part's citation from a reader that copy refuses.
func TestKeptCountRequestReaderExcludesRestrictedTargetParts(t *testing.T) {
	for _, row := range []struct {
		name, protect string
		alice, bob    int
	}{
		{"reader", `reader_person = 'alice'`, 2, 1},
		{"copied project", `target_project_keys = '{UNSEEN}', copied_project_keys = '{UNSEEN}'`, 1, 1},
		{"copied party", `target_owner_required = true, target_parties = '{person:alice}', copied_owner_required = true, copied_parties = '{person:alice}'`, 2, 2},
		{"author", `visibility = 'author'`, 2, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newKeptRequestFixture(t)
			part := "ask/" + f.ask + "#p1"
			for _, step := range []struct {
				sql  string
				args []any
			}{
				{`insert into ask_blocks (ask_id,block_id,node_id,position,type,text_sha256,excerpt,changed_revision,changed_at)
					values ($1::uuid,'p1',$2,1,'question','s','e',1,now())`, []any{f.ask, part}},
				{`insert into refs (from_kind,from_id,to_kind,to_id,kind) values ('comment',$1,'ask_block',$2,'mentions')`, []any{f.comment, part}},
				{`insert into graph_nodes (kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event)
					values ('ask_block',$1,'block','project','live','{}',now(),'{"kind":"user","id":"alice"}',0)`, []any{part}},
			} {
				if _, err := f.database.Pool.Exec(f.ctx, step.sql, step.args...); err != nil {
					t.Fatal(err)
				}
			}
			f.settle()
			read := func(when string, alice, bob int, writes ...string) {
				t.Helper()
				tx := f.begin()
				for _, write := range writes {
					if _, err := tx.Exec(f.ctx, write); err != nil {
						t.Fatalf("%s: %v", when, err)
					}
				}
				f.poison(tx, 99)
				for _, reader := range []struct {
					who  model.Actor
					want int
				}{{keptAlice, alice}, {keptBob, bob}} {
					f.viewer(tx, reader.who.ID, "KR", "true")
					if got := f.read(tx, reader.who, []string{f.ask}); got[f.ask] != reader.want {
						t.Errorf("%s: %s counted %v, want %d", when, reader.who.ID, got, reader.want)
					}
				}
				if err := tx.Commit(f.ctx); err != nil {
					t.Fatal(err)
				}
				f.settle()
			}
			node := ` where kind = 'ask_block' and id = ` + store.QuoteLiteral(part)
			read("an unrestricted part, stored", 99, 99)
			read("a restricted part, before its recount", row.alice, row.bob,
				`set local session_replication_role = replica`, `update graph_nodes set `+row.protect+node)
			read("a restricted part, after its recount", row.alice, row.bob)
			read("a part whose restricted copy went, before its recount", 2, 2, `delete from graph_nodes`+node)
			read("a part whose restricted copy went, stored again", 99, 99)
		})
	}
}

func TestKeptCountRequestReaderDistinguishesMissingViewerFromOwner(t *testing.T) {
	f := newKeptRequestFixture(t)
	tx := f.begin()
	f.poison(tx, 87)
	if got := f.read(tx, keptBob, []string{f.ask}); got[f.ask] != 87 {
		t.Fatalf("trusted owner without viewer settings = %v, want stored 87", got)
	}
	if _, err := tx.Exec(f.ctx, `set local role dispatch_app`); err != nil {
		t.Fatal(err)
	}
	for _, setting := range []string{"dispatch.viewer_sees", "dispatch.viewer_open", "dispatch.viewer_person", "dispatch.viewer_session", "dispatch.viewer_project"} {
		if _, err := tx.Exec(f.ctx, `select set_config($1, '', true)`, setting); err != nil {
			t.Fatal(err)
		}
	}
	var hits int
	if err := tx.QueryRow(f.ctx, `select count(*) from public.dispatch_kept_ask_counts_v1($1, $2, $3)`, []string{f.ask}, keptAskCountDefinition(), VisibilityArg(keptBob)).Scan(&hits); err != nil {
		t.Fatal(err)
	}
	if hits != 0 {
		t.Fatalf("request without viewer received %d stored rows", hits)
	}
	if got := f.read(tx, keptBob, []string{f.ask}); len(got) != 0 {
		t.Fatalf("request without viewer counted %v", got)
	}
}

func TestKeptCountRequestWriteCommitsItsMark(t *testing.T) {
	f := newKeptRequestFixture(t)
	source := uuid.NewString()
	if _, err := f.database.Pool.Exec(f.ctx, `insert into comments (id,issue_key,author,body)
		values ($1::uuid,'KR-1','{"kind":"user","id":"alice"}','New citation')`, source); err != nil {
		t.Fatal(err)
	}
	f.settle()
	tx := f.begin()
	f.viewer(tx, "alice", "KR", "true")
	if _, err := tx.Exec(f.ctx, `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'ask', $2, 'cites')`, source, f.ask); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	var marked bool
	if err := f.database.Pool.QueryRow(f.ctx, `select exists (select from backlink_marks where target_kind = 'ask' and target_id = $1)`, f.ask).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	if !marked {
		t.Fatal("request committed its citation without a mark")
	}
	read := f.begin()
	f.poison(read, 99)
	f.viewer(read, "bob", "KR", "true")
	if got := f.read(read, keptBob, []string{f.ask}); got[f.ask] != 2 {
		t.Fatalf("marked request write counted %v, want live two", got)
	}
}

func TestKeptCountRequestReaderInvalidatesCopiedReaderSources(t *testing.T) {
	for _, shape := range []string{"reader", "copied reader", "copied party", "missing source"} {
		t.Run(shape, func(t *testing.T) {
			f := newKeptRequestFixture(t)
			tx := f.begin()
			f.viewer(tx, "alice", "KR", "true")
			statement := `update comments set reader_person = 'alice' where id = $1::uuid`
			if shape == "copied reader" {
				statement = `update comments set copied_reader_people = '{alice}' where id = $1::uuid`
			}
			if shape == "copied party" {
				statement = `update comments set copied_owner_required = true, copied_parties = '{person:alice}' where id = $1::uuid`
			}
			if shape == "missing source" {
				statement = `delete from comments where id = $1::uuid`
			}
			if _, err := tx.Exec(f.ctx, statement, f.comment); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(f.ctx, `reset role`); err != nil {
				t.Fatal(err)
			}
			f.poison(tx, 99)
			f.viewer(tx, "bob", "KR", "true")
			want := 0
			if shape == "copied party" {
				want = 1
			}
			if got := f.read(tx, keptBob, []string{f.ask}); got[f.ask] != want {
				t.Fatalf("pending %s source counted %v, want live %d", shape, got, want)
			}
			if err := tx.Commit(f.ctx); err != nil {
				t.Fatal(err)
			}
			f.settle()
			var restricted bool
			if err := f.database.Pool.QueryRow(f.ctx, `select source_restricted from backlink_counts where target_id = $1`, f.ask).Scan(&restricted); err != nil {
				t.Fatal(err)
			}
			if !restricted {
				t.Fatalf("worker did not exclude %s source from reuse", shape)
			}
			after := f.begin()
			f.poison(after, 99)
			f.viewer(after, "bob", "KR", "true")
			if got := f.read(after, keptBob, []string{f.ask}); got[f.ask] != want {
				t.Fatalf("recounted %s source counted %v, want live %d", shape, got, want)
			}
		})
	}
}

func TestKeptCountRequestReaderRunsPendingReachAsOwner(t *testing.T) {
	f := newKeptRequestFixture(t)
	block := "comment/" + f.comment + "#one"
	if _, err := f.database.Pool.Exec(f.ctx, `insert into comment_blocks (comment_id,block_id,node_id,position,type,text_sha256,excerpt,changed_revision,changed_at)
		values ($1::uuid,'one',$2,1,'paragraph','s','e',1,now())`, f.comment, block); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.Pool.Exec(f.ctx, `insert into comment_block_refs (comment_id,block_id,from_node,to_kind,to_id,kind)
		values ($1::uuid,'one',$2,'ask',$3,'mentions')`, f.comment, block, f.ask); err != nil {
		t.Fatal(err)
	}
	f.settle()
	tx := f.begin()
	if _, err := tx.Exec(f.ctx, `set local session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(f.ctx, `update comment_blocks set reader_person = 'alice' where node_id = $1`, block); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(f.ctx, `update comments set reader_person = 'alice' where id = $1::uuid`, f.comment); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(f.ctx, `update comment_block_refs set reader_person = 'alice' where comment_id = $1::uuid`, f.comment); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(f.ctx, `update refs set reader_person = 'alice' where from_kind = 'comment' and from_id = $1`, f.comment); err != nil {
		t.Fatal(err)
	}
	f.poison(tx, 99)
	if _, err := tx.Exec(f.ctx, `delete from backlink_marks`); err != nil {
		t.Fatal(err)
	}
	f.viewer(tx, "bob", "KR", "true")
	var hidden int
	if err := tx.QueryRow(f.ctx, `select count(*) from comment_blocks where node_id = $1`, block).Scan(&hidden); err != nil {
		t.Fatal(err)
	}
	if hidden != 0 {
		t.Fatal("pending reach control's source block is not hidden")
	}
	var hits int
	if err := tx.QueryRow(f.ctx, `select count(*) from public.dispatch_kept_ask_counts_v1($1,$2,$3)`, []string{f.ask}, keptAskCountDefinition(), VisibilityArg(keptBob)).Scan(&hits); err != nil {
		t.Fatal(err)
	}
	if hits != 0 {
		t.Fatal("owner-run pending reach missed the caller-hidden source")
	}
	if got := f.read(tx, keptBob, []string{f.ask}); len(got) != 0 {
		t.Fatalf("hidden pending source counted %v, want no backlinks", got)
	}
}

func TestKeptCountRawTablesAndMarkingFunctionsStayPrivate(t *testing.T) {
	f := newKeptRequestFixture(t)
	for _, table := range keptCountTables {
		t.Run(table, func(t *testing.T) {
			f := newKeptRequestFixture(t)
			tx := f.begin()
			f.viewer(tx, "alice", "KR", "true")
			var rows int
			if err := tx.QueryRow(f.ctx, `select count(*) from public.`+table).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if rows != 0 {
				t.Fatalf("request read %d raw %s rows", rows, table)
			}
			if _, err := tx.Exec(f.ctx, `set local dispatch.backlink_counts_worker = on`); err != nil {
				t.Fatal(err)
			}
			for _, operation := range []string{"update", "delete"} {
				query := `delete from public.` + table
				if operation == "update" {
					column := "target_kind"
					if table == "backlink_pending" {
						column = "kind"
					}
					if table == "backlink_count_epochs" {
						column = "epoch"
					}
					query = `update public.` + table + ` set ` + column + ` = ` + column
				}
				tag, err := tx.Exec(f.ctx, query)
				if err != nil || tag.RowsAffected() != 0 {
					t.Fatalf("raw %s %s: %v, %v", operation, table, tag, err)
				}
			}
			insert := map[string]string{
				"backlink_counts":       `insert into public.backlink_counts (target_kind,target_id,definition,storage,count,keys,deltas,counted_at) values ('ask','forbidden','','',0,'{}','{}',now())`,
				"backlink_marks":        `insert into public.backlink_marks (target_kind,target_id) values ('ask','forbidden')`,
				"backlink_pending":      `insert into public.backlink_pending (kind,key) values ('everything','')`,
				"backlink_count_epochs": `insert into public.backlink_count_epochs (epoch) values (1)`,
			}[table]
			_, err := tx.Exec(f.ctx, insert)
			var denied *pgconn.PgError
			if !errors.As(err, &denied) || denied.Code != "42501" {
				t.Fatalf("raw insert %s = %v, want row-security denial", table, err)
			}
			if err := tx.Rollback(f.ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
	rows, err := f.database.Pool.Query(f.ctx, `select p.oid::regprocedure::text, p.proname from pg_proc p where p.pronamespace = 'public'::regnamespace
		and (p.proname like 'backlink_mark_%' or p.proname in ('dispatch_backlink_source_reader_changed', 'dispatch_kept_count_source_changed', 'dispatch_kept_ask_counts_v1')) order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	signatures, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var result [2]string
		err := row.Scan(&result[0], &result[1])
		return result, err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(signatures) < 18 {
		t.Fatalf("privilege census found only %d helpers", len(signatures))
	}
	for _, signature := range signatures {
		var app, limited, public, definer, pinned bool
		if err := f.database.Pool.QueryRow(f.ctx, `select has_function_privilege('dispatch_app', p.oid, 'execute'),
			has_function_privilege('dispatch_row_limited', p.oid, 'execute'), exists (select from aclexplode(p.proacl) a where a.grantee = 0),
			p.prosecdef, coalesce('search_path=pg_catalog, public, pg_temp' = any(p.proconfig), false) from pg_proc p where p.oid = $1::regprocedure`, signature[0]).Scan(&app, &limited, &public, &definer, &pinned); err != nil {
			t.Fatal(err)
		}
		wantApp := signature[1] == "dispatch_kept_ask_counts_v1"
		if app != wantApp || limited || public || !definer || !pinned {
			t.Errorf("%s: app=%t limited=%t public=%t definer=%t pinned=%t", signature[0], app, limited, public, definer, pinned)
		}
	}
	tx := f.begin()
	login := pgx.Identifier{"kept_reader_" + uuid.NewString()}.Sanitize()
	for _, statement := range []string{
		`create role ` + login + ` nologin nosuperuser nobypassrls`,
		`grant dispatch_row_limited to ` + login,
		`grant usage on schema public to ` + login,
		`grant ` + login + ` to current_user with set true, inherit false`,
		`set local role ` + login,
	} {
		if _, err := tx.Exec(f.ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	_, err = tx.Exec(f.ctx, `select * from public.dispatch_kept_ask_counts_v1($1,$2,$3)`, []string{f.ask}, keptAskCountDefinition(), VisibilityArg(keptBob))
	var denied *pgconn.PgError
	if !errors.As(err, &denied) || denied.Code != "42501" {
		t.Fatalf("read-only role executed kept reader: %v", err)
	}
}
