package refs

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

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

// seedPrivateProject makes the rows of a private project, without which a policy admits every row to a full member.
func (f *keptRequestFixture) seedPrivateProject() {
	f.t.Helper()
	if _, err := f.database.Pool.Exec(f.ctx, `insert into projects (key, name, default_assignee, visibility, owner) values ('KRHID', 'Private citations', 'alice@d.example', 'private', 'alice')`); err != nil {
		f.t.Fatal(err)
	}
}

func TestKeptCountRequestReaderRejectsAHiddenTargetBeforeItsStoredCount(t *testing.T) {
	f := newKeptRequestFixture(t)
	f.seedPrivateProject()
	f.settle()
	tx := f.begin()
	if _, err := tx.Exec(f.ctx, `set local session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(f.ctx, `insert into graph_nodes (kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event,
		subject_project,target_project_keys,target_owner_required,target_parties,copied_project_keys,copied_owner_required,copied_parties)
		values ('ask',$1,'ask','project','live','{}',now(),'{}',0,'KR','{UNSEEN}',false,'{}','{UNSEEN}',false,'{}')
		on conflict (kind,id) do update set target_project_keys = '{UNSEEN}', copied_project_keys = '{UNSEEN}'`, f.ask); err != nil {
		t.Fatal(err)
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
	f.viewer(tx, "bob", "KR,KRHID", "true")
	if hits := f.storedHits(tx, keptBob); hits != 1 {
		t.Fatalf("control: the hidden target has %d stored counts, want one", hits)
	}
	if got := f.read(tx, keptBob, []string{f.ask}); len(got) != 0 {
		t.Fatalf("a reader of every project sees the count %v of a hidden target", got)
	}
}

// The ask stays visible while the graph's copy of one of its parts is restricted, so only the stored
// count's own eligibility keeps the part's citation from a reader that copy refuses.
// No ask and no part is ever reserved for its author, so nothing marks a stored count for that.
func TestKeptCountRequestReaderExcludesRestrictedTargetParts(t *testing.T) {
	for _, kind := range []string{string(ItemAsk), ItemAsk.BlockKind()} {
		if err := graphstore.CheckVisibilityAdmitted(kind, uuid.NewString(), graphstore.VisibilityAuthor); !errors.Is(err, graphstore.ErrVisibilityNotAdmitted) {
			t.Errorf("a write that reserves a node of kind %s for its author answers %v, want %v", kind, err, graphstore.ErrVisibilityNotAdmitted)
		}
	}
	for _, row := range []struct {
		name, protect string
		alice, bob    int
	}{
		{"copied project", `target_project_keys = '{UNSEEN}', copied_project_keys = '{UNSEEN}'`, 1, 1},
		{"copied party", `target_owner_required = true, target_parties = '{person:alice}', copied_owner_required = true, copied_parties = '{person:alice}'`, 2, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newKeptRequestFixture(t)
			f.seedPrivateProject()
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
					f.viewer(tx, reader.who.ID, "KR,KRHID", "true")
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
			read("a part whose restricted copy went", 2, 2, `delete from graph_nodes`+node)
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

func TestKeptCountRequestReaderCountsACitationFromAnUnmarkedRelationLive(t *testing.T) {
	f := newKeptRequestFixture(t)
	read := func(what string, want int) {
		t.Helper()
		tx := f.begin()
		defer tx.Rollback(f.ctx)
		f.poison(tx, 99)
		f.viewer(tx, "bob", "KR", "true")
		if got := f.read(tx, keptBob, []string{f.ask}); got[f.ask] != want {
			t.Errorf("%s: the request counts %d, want %d", what, got[f.ask], want)
		}
	}
	read("control, cited from a comment alone", 99)
	if _, err := f.database.Pool.Exec(f.ctx, `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('issue', 'KR-1', 'ask', $1, 'mentions')`, f.ask); err != nil {
		t.Fatal(err)
	}
	f.settle()
	read("cited from an issue too", 2)
}

func TestKeptCountRequestReaderCountsACopiedPartySourceLive(t *testing.T) {
	for _, source := range []struct {
		name  string
		cites func(f *keptRequestFixture, message string) error
		// copies gives the source a copied party in tx.
		copies func(f *keptRequestFixture, tx pgx.Tx, message string) error
	}{
		{"a message", func(f *keptRequestFixture, message string) error {
			_, err := f.database.Pool.Exec(f.ctx, `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', $1, 'ask', $2, 'mentions')`, message, f.ask)
			return err
		}, func(f *keptRequestFixture, tx pgx.Tx, message string) error {
			f.viewer(tx, "alice", "KR", "true")
			_, err := tx.Exec(f.ctx, `update messages set copied_owner_required = true, copied_parties = '{person:alice}' where id = $1::uuid`, message)
			return err
		}},
		{"a message's block, copied by a replica", func(f *keptRequestFixture, message string) error {
			block := "message/" + message + "#one"
			if _, err := f.database.Pool.Exec(f.ctx, `insert into message_blocks (message_id,block_id,node_id,position,type,text_sha256,excerpt,made_at,changed_at)
				values ($1::uuid,'one',$2,1,'paragraph','s','e',now(),now())`, message, block); err != nil {
				return err
			}
			_, err := f.database.Pool.Exec(f.ctx, `insert into message_block_refs (message_id,block_id,from_node,to_kind,to_id,kind)
				values ($1::uuid,'one',$2,'ask',$3,'mentions')`, message, block, f.ask)
			return err
		}, func(f *keptRequestFixture, tx pgx.Tx, message string) error {
			if _, err := tx.Exec(f.ctx, `set local session_replication_role = replica`); err != nil {
				return err
			}
			_, err := tx.Exec(f.ctx, `update message_blocks set copied_owner_required = true, copied_parties = '{person:alice}',
				target_owner_required = true, target_parties = '{person:alice}' where message_id = $1::uuid`, message)
			return err
		}},
		{"a link, copied by a replica", func(f *keptRequestFixture, message string) error {
			_, err := f.database.Pool.Exec(f.ctx, `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', $1, 'ask', $2, 'mentions')`, message, f.ask)
			return err
		}, func(f *keptRequestFixture, tx pgx.Tx, message string) error {
			if _, err := tx.Exec(f.ctx, `set local session_replication_role = replica`); err != nil {
				return err
			}
			_, err := tx.Exec(f.ctx, `update refs set copied_owner_required = true, copied_parties = '{person:alice}',
				target_owner_required = true, target_parties = '{person:alice}' where from_kind = 'message' and from_id = $1`, message)
			return err
		}},
	} {
		t.Run(source.name, func(t *testing.T) {
			f := newKeptRequestFixture(t)
			message := uuid.NewString()
			if _, err := f.database.Pool.Exec(f.ctx, `insert into messages (id, issue_key, author, body)
				values ($1::uuid, 'KR-1', '{"kind":"user","id":"alice"}', 'Second citation')`, message); err != nil {
				t.Fatal(err)
			}
			if err := source.cites(f, message); err != nil {
				t.Fatal(err)
			}
			f.settle()
			kept := f.begin()
			f.poison(kept, 99)
			f.viewer(kept, "bob", "KR", "true")
			if got := f.read(kept, keptBob, []string{f.ask}); got[f.ask] != 99 {
				t.Fatalf("control: a source without a copied party counted %v, want the stored 99", got)
			}
			if err := kept.Rollback(f.ctx); err != nil {
				t.Fatal(err)
			}
			tx := f.begin()
			if err := source.copies(f, tx, message); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(f.ctx, `reset role`); err != nil {
				t.Fatal(err)
			}
			f.poison(tx, 99)
			f.viewer(tx, "bob", "KR", "true")
			if got := f.read(tx, keptBob, []string{f.ask}); got[f.ask] != 2 {
				t.Fatalf("a pending source with a copied party counted %v, want live two", got)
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
				t.Fatal("the worker did not exclude a source with a copied party from reuse")
			}
			after := f.begin()
			f.poison(after, 99)
			f.viewer(after, "bob", "KR", "true")
			if got := f.read(after, keptBob, []string{f.ask}); got[f.ask] != 2 {
				t.Fatalf("a recounted source with a copied party counted %v, want live two", got)
			}
		})
	}
}

func TestKeptCountRequestReaderSurvivesLiveActivation(t *testing.T) {
	files := store.Migrations()
	entries, err := fs.ReadDir(files, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	prefix := fstest.MapFS{}
	for _, entry := range entries {
		version, _, _ := strings.Cut(entry.Name(), "_")
		if entry.IsDir() || version >= "20261225224901" {
			continue
		}
		name := "migrations/" + entry.Name()
		data, err := fs.ReadFile(files, name)
		if err != nil {
			t.Fatal(err)
		}
		prefix[name] = &fstest.MapFile{Data: data}
	}
	database := storetest.OpenFrom(t, "this tree's runner before 20261225224901 (kept request counts)", func(databaseURL string) error {
		prior, err := store.Open(context.Background(), databaseURL)
		if err != nil {
			return err
		}
		storetest.WithBuildDeadline(prior)
		defer prior.Pool.Close()
		return prior.MigrateSet(context.Background(), prefix)
	})
	const ask = "10060000-0000-4000-8000-000000000001"
	const message = "10060000-0000-4000-8000-000000000002"
	const blockMessage = "10060000-0000-4000-8000-000000000003"
	const block = "message/" + blockMessage + "#one"
	f := &keptRequestFixture{t: t, ctx: t.Context(), database: database, ask: ask}
	f.worker.Pool = database.Pool
	for _, step := range []struct {
		sql  string
		args []any
	}{
		{`insert into projects (key,name,default_assignee) values ('KR','Kept reader','alice@d.example')`, nil},
		{`insert into issues (key,project_key,number,title,created_by,rank)
							values ('KR-1','KR',1,'Target','{"kind":"user","id":"alice"}','a')`, nil},
		{`insert into asks (id,issue_key,author,question)
							values ($1::uuid,'KR-1','{"kind":"user","id":"alice"}','Which?')`, []any{ask}},
		{`insert into messages (id,issue_key,author,body) values
							($1::uuid,'KR-1','{"kind":"user","id":"alice"}','Direct citation'),
							($2::uuid,'KR-1','{"kind":"user","id":"alice"}','Block citation')`, []any{message, blockMessage}},
		{`insert into message_blocks (message_id,block_id,node_id,position,type,text_sha256,excerpt,made_at,changed_at)
							values ($1::uuid,'one',$2,1,'paragraph','s','Citation','2026-12-25 22:00:00Z','2026-12-25 22:00:00Z')`, []any{blockMessage, block}},
		{`insert into refs (from_kind,from_id,to_kind,to_id,kind)
							values ('message',$1,'ask',$2,'mentions')`, []any{message, ask}},
		{`insert into message_block_refs (message_id,block_id,from_node,to_kind,to_id,kind)
							values ($1::uuid,'one',$2,'ask',$3,'mentions')`, []any{blockMessage, block, ask}},
		{`insert into graph_nodes (kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event) values
							('ask',$1,'ask','project','live','{}','2026-12-25 22:00:00Z','{"kind":"user","id":"alice"}',0),
							('message',$2,'message','project','live','{}','2026-12-25 22:00:00Z','{"kind":"user","id":"alice"}',0),
							('message',$3,'message','project','live','{}','2026-12-25 22:00:00Z','{"kind":"user","id":"alice"}',0),
							('message_block',$4,'block','project','live','{}','2026-12-25 22:00:00Z','{"kind":"user","id":"alice"}',0)`, []any{ask, message, blockMessage, block}},
	} {
		if _, err := database.Pool.Exec(f.ctx, step.sql, step.args...); err != nil {
			t.Fatal(err)
		}
	}
	read := func(when string, alice, bob, hits int, writes ...string) {
		t.Helper()
		tx := f.begin()
		f.poison(tx, 99)
		for _, write := range writes {
			if _, err := tx.Exec(f.ctx, write); err != nil {
				t.Fatalf("%s: %v", when, err)
			}
		}
		for _, reader := range []struct {
			who  model.Actor
			want int
		}{{keptAlice, alice}, {keptBob, bob}} {
			f.viewer(tx, reader.who.ID, "KR", "true")
			var stored int
			if err := tx.QueryRow(f.ctx, `select count(*) from public.dispatch_kept_ask_counts_v1($1,$2,$3)`,
				[]string{ask}, keptAskCountDefinition(), VisibilityArg(reader.who)).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if stored != hits {
				t.Fatalf("%s: %s received %d stored counts, want %d", when, reader.who.ID, stored, hits)
			}
			if got := f.read(tx, reader.who, []string{ask}); len(got) != 1 || got[ask] != reader.want {
				t.Fatalf("%s: %s counted %v, want %d", when, reader.who.ID, got, reader.want)
			}
		}
		if err := tx.Rollback(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	warm := func() string {
		t.Helper()
		tx := f.begin()
		if _, err := tx.Exec(f.ctx, `set local dispatch.backlink_counts_worker = on`); err != nil {
			t.Fatal(err)
		}
		var storage string
		if err := tx.QueryRow(f.ctx, `insert into backlink_counts
							(target_kind,target_id,definition,storage,count,keys,deltas,counted_at,source_restricted)
							values ('ask',$1,$2,`+keptCountStorage+`,2,'{}','{}',now(),false)
							on conflict (target_kind,target_id) do update set storage = excluded.storage, count = excluded.count,
								source_restricted = excluded.source_restricted
							returning storage`, ask, keptAskCountDefinition()).Scan(&storage); err != nil {
			t.Fatal(err)
		}
		if storage == "" {
			t.Fatal("warm count has no installed storage identity")
		}
		for _, statement := range []string{`delete from backlink_marks`, `delete from backlink_pending`} {
			if _, err := tx.Exec(f.ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.Commit(f.ctx); err != nil {
			t.Fatal(err)
		}
		return storage
	}
	before := warm()
	prefixRead := f.begin()
	f.poison(prefixRead, 99)
	f.viewer(prefixRead, "bob", "KR", "true")
	var live, stored int
	if err := prefixRead.QueryRow(f.ctx, `select count(*) from graph_edges
						where to_kind = 'ask' and to_id = $1 and kind = 'mentions'`, ask).Scan(&live); err != nil {
		t.Fatal(err)
	}
	if err := prefixRead.QueryRow(f.ctx, `select kept_count from public.dispatch_kept_ask_counts_v1($1,$2,$3)`,
		[]string{ask}, keptAskCountDefinition(), VisibilityArg(keptBob)).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if live != 2 || stored != 99 {
		t.Fatalf("warm prefix: graph count=%d stored count=%d, want 2 and 99", live, stored)
	}
	if err := prefixRead.Rollback(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err := database.MigrateThrough(f.ctx, 20261225225141); err != nil {
		t.Fatal(err)
	}
	var invalidated, unchanged bool
	if err := database.Pool.QueryRow(f.ctx, `select
						exists (select from backlink_pending where kind = 'everything' and key = ''),
						c.storage = $2 and c.count = 2
						from backlink_counts c where c.target_kind = 'ask' and c.target_id = $1`, ask, before).
		Scan(&invalidated, &unchanged); err != nil {
		t.Fatal(err)
	}
	if !invalidated || !unchanged {
		t.Fatalf("live activation: invalidated=%t prefix row retained=%t", invalidated, unchanged)
	}
	read("the activation marker before a worker", 2, 2, 0, `update backlink_counts set storage = `+keptCountStorage)
	read("another storage without the activation marker", 2, 2, 0, `delete from backlink_marks`, `delete from backlink_pending`,
		`update backlink_counts set storage = 'another'`)
	var sourceRestricted bool
	if err := database.Pool.QueryRow(f.ctx, keptSourceRestrictedSQL, ask).Scan(&sourceRestricted); err != nil {
		t.Fatal(err)
	}
	if sourceRestricted {
		t.Fatal("unrestricted live message fixture cannot reuse a count")
	}
	warm()
	read("the warm live count", 99, 99, 1)
	if err := database.Migrate(f.ctx); err != nil {
		t.Fatal(err)
	}
	read("the final migrations before a worker", 2, 2, 0)
	if _, err := f.worker.trustedStorage(f.ctx, database.Pool); err != nil {
		t.Fatalf("production worker cannot trust the final installed storage: %v", err)
	}
	f.settle()
	var count int
	var restricted, current, clean bool
	if err := database.Pool.QueryRow(f.ctx, `select count,source_restricted,storage = `+keptCountStorage+`,
		not exists (select from backlink_pending) and not exists
			(select from backlink_marks where target_kind = 'ask' and target_id = $1)
		from backlink_counts where target_kind = 'ask' and target_id = $1`, ask).Scan(&count, &restricted, &current, &clean); err != nil {
		t.Fatal(err)
	}
	if count != 2 || restricted || !current || !clean {
		t.Fatalf("production recount: count=%d source restricted=%t storage current=%t marks drained=%t, want 2, false, true, true", count, restricted, current, clean)
	}
	read("the stored count after the production recount", 99, 99, 1)
}

func (f *keptRequestFixture) citeFromAPrivateComment() (comment, block string) {
	f.t.Helper()
	comment = uuid.NewString()
	block = "comment/" + comment + "#one"
	f.seedPrivateProject()
	for _, step := range []struct {
		sql  string
		args []any
	}{
		{`insert into issues (key, project_key, number, title, created_by, rank) values ('KRHID-1', 'KRHID', 1, 'Private', '{"kind":"user","id":"alice"}', 'a')`, nil},
		{`insert into comments (id, issue_key, author, body) values ($1::uuid, 'KRHID-1', '{"kind":"user","id":"alice"}', 'Private citation')`, []any{comment}},
		{`insert into comment_blocks (comment_id,block_id,node_id,position,type,text_sha256,excerpt,changed_revision,changed_at)
			values ($1::uuid,'one',$2,1,'paragraph','s','e',1,now())`, []any{comment, block}},
		{`insert into comment_block_refs (comment_id,block_id,from_node,to_kind,to_id,kind)
			values ($1::uuid,'one',$2,'ask',$3,'mentions')`, []any{comment, block, f.ask}},
	} {
		if _, err := f.database.Pool.Exec(f.ctx, step.sql, step.args...); err != nil {
			f.t.Fatal(err)
		}
	}
	f.settle()
	return comment, block
}

func (f *keptRequestFixture) storedHits(tx pgx.Tx, who model.Actor) int {
	f.t.Helper()
	var hits int
	if err := tx.QueryRow(f.ctx, `select count(*) from public.dispatch_kept_ask_counts_v1($1,$2,$3)`,
		[]string{f.ask}, keptAskCountDefinition(), VisibilityArg(who)).Scan(&hits); err != nil {
		f.t.Fatal(err)
	}
	return hits
}

func TestKeptCountRequestReaderRunsPendingReachAsOwner(t *testing.T) {
	f := newKeptRequestFixture(t)
	comment, block := f.citeFromAPrivateComment()
	tx := f.begin()
	f.poison(tx, 99)
	f.viewer(tx, keptAlice.ID, "KR,KRHID", "true")
	if hits := f.storedHits(tx, keptAlice); hits != 1 {
		t.Fatalf("control: before the block is removed, a reader of every project gets %d stored counts, want one", hits)
	}
	if _, err := tx.Exec(f.ctx, `reset role`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(f.ctx, `update comment_blocks set position = null, removed_at = now() where comment_id = $1::uuid`, comment); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(f.ctx, `delete from backlink_marks`); err != nil {
		t.Fatal(err)
	}
	var pending bool
	if err := tx.QueryRow(f.ctx, `select exists (select from backlink_pending where kind = 'comment_block_row' and key = $1)`, comment+"/one").Scan(&pending); err != nil || !pending {
		t.Fatalf("the removed citing block is pending=%t: %v", pending, err)
	}
	for _, reader := range []struct {
		who          model.Actor
		projects     string
		blocks, want int
	}{{keptAlice, "KR,KRHID", 1, 1}, {keptBob, "KR", 0, 1}} {
		f.viewer(tx, reader.who.ID, reader.projects, "true")
		var blocks int
		if err := tx.QueryRow(f.ctx, `select count(*) from comment_blocks where node_id = $1`, block).Scan(&blocks); err != nil {
			t.Fatal(err)
		}
		if hits := f.storedHits(tx, reader.who); blocks != reader.blocks || hits != 0 {
			t.Fatalf("%s reads %d citing blocks and %d stored counts, want %d and none while the block is pending", reader.who.ID, blocks, hits, reader.blocks)
		}
		if got := f.read(tx, reader.who, []string{f.ask}); got[f.ask] != reader.want {
			t.Fatalf("%s counts %v with a pending source, want live %d", reader.who.ID, got, reader.want)
		}
	}
}

func TestKeptCountRequestReaderStaysRightWhenACitingNodeArrivesLate(t *testing.T) {
	f := newKeptRequestFixture(t)
	comment, block := f.citeFromAPrivateComment()
	const node = `insert into graph_nodes (kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event)
		values ('comment_block',$1,'block','project','live','{}',now(),'{"kind":"user","id":"alice"}',0)`
	later := "comment/" + comment + "#two"
	for _, c := range []struct {
		name            string
		alice, bob      int
		aliceStoredHits int
		writes          func(tx pgx.Tx) error
	}{
		{"nothing arrives", 2, 1, 1, func(pgx.Tx) error { return nil }},
		{"the node of a counted link", 2, 1, 1, func(tx pgx.Tx) error {
			_, err := tx.Exec(f.ctx, node, block)
			return err
		}},
		{"a node with its link", 3, 1, 0, func(tx pgx.Tx) error {
			if _, err := tx.Exec(f.ctx, `insert into comment_blocks (comment_id,block_id,node_id,position,type,text_sha256,excerpt,changed_revision,changed_at)
				values ($1::uuid,'two',$2,2,'paragraph','s','e',1,now())`, comment, later); err != nil {
				return err
			}
			if _, err := tx.Exec(f.ctx, node, later); err != nil {
				return err
			}
			_, err := tx.Exec(f.ctx, `insert into comment_block_refs (comment_id,block_id,from_node,to_kind,to_id,kind) values ($1::uuid,'two',$2,'ask',$3,'mentions')`, comment, later, f.ask)
			return err
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tx := f.begin()
			defer func() { _ = tx.Rollback(f.ctx) }()
			if err := c.writes(tx); err != nil {
				t.Fatal(err)
			}
			for _, reader := range []struct {
				who        model.Actor
				projects   string
				want, hits int
			}{{keptAlice, "KR,KRHID", c.alice, c.aliceStoredHits}, {keptBob, "KR", c.bob, 0}} {
				f.viewer(tx, reader.who.ID, reader.projects, "true")
				live, err := BacklinkCounts(f.ctx, tx, reader.who, "ask", []string{f.ask}, AskBacklinkExclusions)
				if err != nil {
					t.Fatal(err)
				}
				kept, hits := f.read(tx, reader.who, []string{f.ask}), f.storedHits(tx, reader.who)
				if live[f.ask] != reader.want || kept[f.ask] != live[f.ask] || hits != reader.hits {
					t.Errorf("%s counts %d live and %d through the kept read, with %d stored counts, want %d, %d and %d",
						reader.who.ID, live[f.ask], kept[f.ask], hits, reader.want, reader.want, reader.hits)
				}
			}
		})
	}
}

func TestKeptCountRequestReaderCountsNoLateRunOfAnotherPerson(t *testing.T) {
	f := newKeptRequestFixture(t)
	const run = "kept-late-run"
	if _, err := f.database.Pool.Exec(f.ctx, `insert into refs (from_kind,from_id,to_kind,to_id,kind) values ('interaction',$1,'ask',$2,'mentions')`, run, f.ask); err != nil {
		t.Fatal(err)
	}
	f.settle()
	tx := f.begin()
	if _, err := tx.Exec(f.ctx, `insert into graph_nodes (kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event)
		values ('interaction',$1,'interaction','author','live','{}',now(),'{"kind":"session","id":"late-run-session","owner":"carol"}',0)`, run); err != nil {
		t.Fatal(err)
	}
	var pending bool
	if err := tx.QueryRow(f.ctx, `select exists (select from backlink_pending where kind = 'graph_node' and key = $1)`, "interaction:"+run).Scan(&pending); err != nil || !pending {
		t.Fatalf("the late node of a run is pending=%t: %v", pending, err)
	}
	f.poison(tx, 99)
	owner := "carol"
	for _, reader := range []struct {
		name string
		who  model.Actor
		want int
	}{
		{"another person who sees every project", keptBob, 1},
		{"the session that asked the run", model.Actor{Kind: "session", ID: "late-run-session", Owner: &owner}, 2},
	} {
		person := reader.who.ID
		if reader.who.Owner != nil {
			person = *reader.who.Owner
		}
		f.viewer(tx, person, "KR", "true")
		live, err := BacklinkCounts(f.ctx, tx, reader.who, "ask", []string{f.ask}, AskBacklinkExclusions)
		if err != nil {
			t.Fatal(err)
		}
		if kept, hits := f.read(tx, reader.who, []string{f.ask}), f.storedHits(tx, reader.who); live[f.ask] != reader.want || kept[f.ask] != reader.want || hits != 0 {
			t.Errorf("%s counts %d live and %d through the kept read, with %d stored counts, want %d, %d and none", reader.name, live[f.ask], kept[f.ask], hits, reader.want, reader.want)
		}
	}
}

func TestKeptCountRawTablesAndMarkingFunctionsStayPrivate(t *testing.T) {
	f := newKeptRequestFixture(t)
	for _, table := range keptCountTables {
		t.Run(table, func(t *testing.T) {
			f := newKeptRequestFixture(t)
			column := map[string]string{"backlink_pending": "kind", "backlink_count_epochs": "epoch"}[table]
			if column == "" {
				column = "target_kind"
			}
			for operation, statement := range map[string]string{
				"select": `select from public.` + table,
				"update": `update public.` + table + ` set ` + column + ` = ` + column,
				"delete": `delete from public.` + table,
				"insert": map[string]string{
					"backlink_counts":       `insert into public.backlink_counts (target_kind,target_id,definition,storage,count,keys,deltas,counted_at) values ('ask','forbidden','','',0,'{}','{}',now())`,
					"backlink_marks":        `insert into public.backlink_marks (target_kind,target_id) values ('ask','forbidden')`,
					"backlink_pending":      `insert into public.backlink_pending (kind,key) values ('everything','')`,
					"backlink_count_epochs": `insert into public.backlink_count_epochs (epoch) values (1)`,
				}[table],
			} {
				tx := f.begin()
				f.viewer(tx, "alice", "KR", "true")
				if _, err := tx.Exec(f.ctx, `set local dispatch.backlink_counts_worker = on`); err != nil {
					t.Fatal(err)
				}
				_, err := tx.Exec(f.ctx, statement)
				var denied *pgconn.PgError
				if !errors.As(err, &denied) || denied.Code != "42501" {
					t.Errorf("a request's raw %s of %s ended with %v, want it refused", operation, table, err)
				}
				if err := tx.Rollback(f.ctx); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
	rows, err := f.database.Pool.Query(f.ctx, `select p.oid::regprocedure::text, p.proname from pg_proc p where p.pronamespace = 'public'::regnamespace
		and (p.proname like 'backlink_mark_%' or p.proname in ('dispatch_kept_count_source_changed', 'dispatch_kept_ask_counts_v1')) order by 1`)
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
	if len(signatures) < 17 {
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
