package store

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// labelDelete is the part of each statement-level trigger's delete that also takes a copy from the
// partition the source row's project_key names.
const labelDelete = " or d.project_key = v_project"

// dropLabelDelete removes labelDelete from both statement-level triggers, the control's form: they
// then delete only from each owner's current partition.
func dropLabelDelete(t *testing.T, db *Store) {
	t.Helper()
	ctx := testwait.Context(t)
	for _, function := range []string{"meaning_vectors_embedding_delete_stmt()", "meaning_vectors_embedding_clear_stmt()"} {
		var definition string
		if err := db.Pool.QueryRow(ctx, `select pg_get_functiondef($1::regprocedure)`, "public."+function).Scan(&definition); err != nil {
			t.Fatal(err)
		}
		if strings.Count(definition, labelDelete) != 1 {
			t.Fatalf("%s does not hold the label delete once:\n%s", function, definition)
		}
		if _, err := db.Pool.Exec(ctx, strings.Replace(definition, labelDelete, "", 1)); err != nil {
			t.Fatal(err)
		}
	}
}

// A source whose owner is hidden or has moved by the time its windows go keeps its copies in the
// partition its project_key names. The statement-level triggers delete from that partition too, so
// the copies go when the statement that removes the windows commits: a post soft-deleted and then
// stripped of its windows in one transaction (api/post_history.go's order), and a document moved
// to another project in the transaction that deletes its windows. A soft delete queues no repair
// (its own trigger deletes its copies, migration 20261221080937); a move queues one. The control
// removes the delete by project_key, and for a post also its hiding trigger: the copies then stay
// at the commit, a moved document's until the owner repair its move queued, and a post's for good,
// since nothing queued a repair for it.
func TestMeaningVectorRemovalOfAHiddenOrMovedOwnersWindowsTakesTheirCopies(t *testing.T) {
	t.Parallel()
	const comment = "22222222-2222-4222-8222-222222222222"
	const document = "11111111-1111-4111-8111-111111111111"
	const vector = `('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector`
	for _, removal := range []struct {
		name, kind, owner string
		windows           int
		statements        []string
		hide              string
		repairs           int
	}{
		{"post deleted, then its window deleted", "comment_block", "comment/" + comment, 1, []string{
			`update comments set deleted_at = now() where id = '` + comment + `'`,
			`delete from embeddings where kind = 'comment_block' and id like 'comment/` + comment + `#%'`,
		}, "meaning_vectors_comment_hidden", 0},
		{"post deleted, then its window's vector cleared", "comment_block", "comment/" + comment, 1, []string{
			`update comments set deleted_at = now() where id = '` + comment + `'`,
			`update embeddings set embedding = null, model = null where kind = 'comment_block' and id like 'comment/` + comment + `#%'`,
		}, "meaning_vectors_comment_hidden", 0},
		{"document moved, then its windows deleted", "document_block", document, 3, []string{
			`update artifacts set project_key = 'MVTO' where id = '` + document + `'`,
			`delete from embeddings where kind = 'document_block' and id like '` + document + `#%'`,
		}, "", 1},
	} {
		for _, control := range []bool{false, true} {
			name := removal.name
			if control {
				name += ", control without the delete by project_key"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				db := openLabelTestStore(t)
				ctx := testwait.Context(t)
				exec := func(sql string, args ...any) {
					t.Helper()
					if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
						t.Fatalf("%s: %v", sql, err)
					}
				}
				count := func(sql string) int {
					t.Helper()
					var n int
					if err := db.Pool.QueryRow(ctx, sql).Scan(&n); err != nil {
						t.Fatal(err)
					}
					return n
				}
				copies := func() int {
					return count(`select count(*) from meaning_vectors where kind = '` + removal.kind + `' and id like '` + removal.owner + `#%'`)
				}
				exec(`insert into projects (key, name, default_assignee) values ('MVTO', 'Destination', 'alice@d.example')`)
				if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
					t.Fatal(err)
				}
				exec(`insert into artifacts (id, project_key, slug, name, kind, created_by)
					values ($1::uuid, 'LABL', 'doc', 'Document', 'doc', '{"kind":"user","id":"alice"}')`, document)
				exec(`insert into comments (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Comment')`, comment)
				// The windows carry the project_key the enqueue functions write.
				exec(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at, project_key)
					select $1, $2 || '#b' || g, 'text', 'hash', 'hash', `+vector+`, 'test', now(), embeddings_owner_project_key($1, $2 || '#b' || g)
					  from generate_series(1, $3::int) g
					on conflict (kind, id) do update set embedding = excluded.embedding, model = excluded.model,
					  embedded_hash = excluded.embedded_hash, embedded_at = excluded.embedded_at, project_key = excluded.project_key`,
					removal.kind, removal.owner, removal.windows)
				if n := count(`select count(*) from meaning_vectors_p_labl where kind = '` + removal.kind + `' and id like '` + removal.owner + `#%'`); n != removal.windows {
					t.Fatalf("setup: %d copies in LABL's partition, want %d", n, removal.windows)
				}
				exec(`delete from meaning_vectors_owner_repairs`)
				if control {
					dropLabelDelete(t, db)
					if removal.hide != "" {
						exec(`alter table comments disable trigger ` + removal.hide)
					}
				}
				tx, err := db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(context.Background())
				for _, statement := range removal.statements {
					if _, err := tx.Exec(ctx, statement); err != nil {
						t.Fatalf("%s: %v", statement, err)
					}
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				atCommit, repairs := copies(), count(`select count(*) from meaning_vectors_owner_repairs`)
				want := map[bool]int{false: 0, true: removal.windows}[control]
				if atCommit != want || repairs != removal.repairs {
					t.Fatalf("at commit %d copies and %d queued repairs, want %d and %d", atCommit, repairs, want, removal.repairs)
				}
				if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil {
					t.Fatal(err)
				}
				after := 0
				if control && removal.repairs == 0 {
					after = removal.windows
				}
				if n := copies(); n != after {
					t.Fatalf("after the owner repair %d copies, want %d", n, after)
				}
				t.Logf("at commit %d copies and %d queued repair; none after the repair", atCommit, repairs)
			})
		}
	}
}
