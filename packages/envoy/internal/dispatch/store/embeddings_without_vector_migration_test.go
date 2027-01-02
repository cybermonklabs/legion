package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

const (
	beforeTheVectorGoes = 20270102055114
	theVectorGone       = 20270102062000
)

const (
	copiesDone     = `update meaning_vectors_fill set done = true;`
	copyLost       = `delete from meaning_vectors where id = 'VECT-1';`
	manyEmbeddings = `alter table embeddings disable trigger user;
		insert into embeddings (kind, id, text_snapshot, content_hash) select 'document_block', 'many#' || n, 'text', 'hash' from generate_series(1, 100000) n;
		alter table embeddings enable trigger user;`
	noOlderCoverage       = `drop function search_coverage_count_embeddings() cascade; drop function search_coverage_issue_refresh(text) cascade;`
	overTheTextOfItsIssue = `on conflict (kind, id) do update set (text_snapshot, content_hash, embedded_hash, model, embedded_at, embedding)
		= (excluded.text_snapshot, excluded.content_hash, excluded.embedded_hash, excluded.model, excluded.embedded_at, excluded.embedding)`
)

func TestTheVectorsColumnGoesOnlyWhereNothingIsLostAndNoLockIsLong(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, prepare, refused string
	}{
		{name: "every vector is copied", prepare: copiesDone},
		{name: "a vector may have no copy", prepare: `update meaning_vectors_fill set done = false`, refused: "the copies of the search vectors are not complete"},
		{name: "no copy is complete and no vector stands", prepare: `update meaning_vectors_fill set done = false; delete from embeddings where embedding is not null`},
		{name: "a vector lost its copy", prepare: copiesDone + copyLost, refused: "1 search vectors stand in embeddings.embedding alone"},
		{name: "a vector got its lost copy back", prepare: copiesDone + copyLost + `select meaning_vectors_owner_copy(kind, split_part(id, '#', 1), id) from embeddings;`},
		{name: "a vector of a text that no search may find has no copy", prepare: copiesDone + `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedded_at, embedding)
			select 'comment_block', 'comment/5f0d5f0c-0000-4000-8000-000000000001#1', 'Gone', 'hash', 'hash', 'model', now(), embedding from embeddings where id = 'VECT-1';`},
		{name: "a row has a model and no hash", prepare: copiesDone + `insert into embeddings (kind, id, text_snapshot, content_hash, model) values ('issue', 'VECT-9', 'Half', 'hash', 'model')`,
			refused: "1 rows of embeddings have some of embedded_hash, model and embedded_at"},
		{name: "many texts beside the older coverage", prepare: copiesDone + manyEmbeddings, refused: "the older count of the search coverage still stands"},
		{name: "many texts after the older coverage", prepare: copiesDone + noOlderCoverage + manyEmbeddings},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := openMigratedTestStore(t, beforeTheVectorGoes)
			execFixture(t, ctx, db, "a project", `insert into projects (key, name, default_assignee) values ('VECT', 'Vectors', 'alice')`)
			execFixture(t, ctx, db, "an issue", `insert into issues (key, project_key, number, title, created_by, rank)
				values ('VECT-1', 'VECT', 1, 'Kept', '{"kind":"user","id":"alice"}', '00000001')`)
			execFixture(t, ctx, db, "its vector", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedded_at, embedding)
				values ('issue', 'VECT-1', 'Kept', 'hash', 'hash', 'model', now(), array_fill(0.5::real, array[1536])::vector)
				`+overTheTextOfItsIssue)
			execScript(t, ctx, db, tc.name, tc.prepare)

			err := db.migrate(ctx, migrationsThrough(t, theVectorGone))
			if tc.refused != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refused) {
					t.Fatalf("the migration answers %v, want a refusal that says %q", err, tc.refused)
				}
			} else if err != nil {
				t.Fatal(err)
			}

			var columnStands bool
			if err := db.Pool.QueryRow(ctx, `select exists (select from pg_attribute
				where attrelid = 'public.embeddings'::regclass and attname = 'embedding' and not attisdropped)`).Scan(&columnStands); err != nil {
				t.Fatal(err)
			}
			if columnStands != (tc.refused != "") {
				t.Fatalf("the column stands after the migration: %t", columnStands)
			}
			if columnStands {
				return
			}
			var texts, copies int
			if err := db.Pool.QueryRow(ctx, `select count(*) filter (where e.embedded_hash is not null and exists (select from meaning_vectors_owner(e.kind, e.id))),
				count(*) filter (where v.embedding = array_fill(0.5::real, array[1536])::halfvec(1536))
				from embeddings e left join meaning_vectors v on v.kind = e.kind and v.id = e.id`).Scan(&texts, &copies); err != nil {
				t.Fatal(err)
			}
			if texts != copies {
				t.Fatalf("%d texts that a search may find say that they have a vector, and %d have one", texts, copies)
			}
		})
	}
}

func TestABlankTextThatAnOlderServerGaveAHashLosesItWithTheVectorOfItsLastText(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openMigratedTestStore(t, beforeTheVectorGoes)
	execFixture(t, ctx, db, "a project", `insert into projects (key, name, default_assignee) values ('VECT', 'Vectors', 'alice')`)
	execFixture(t, ctx, db, "two issues", `insert into issues (key, project_key, number, title, created_by, rank)
		select 'VECT-' || n, 'VECT', n, 'Issue', '{"kind":"user","id":"alice"}', '0000000' || n from generate_series(1, 2) n`)
	execFixture(t, ctx, db, "a text and a blank one", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedded_at, embedding)
		values ('issue', 'VECT-1', 'Issue', 'hash', 'hash', 'model', now(), array_fill(0.5::real, array[1536])::vector),
		       ('issue', 'VECT-2', E' \n', 'blank', 'blank', 'model', now(), null)
		`+overTheTextOfItsIssue)
	execFixture(t, ctx, db, "the vector of the blank one's last text", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		values ('VECT', 'issue', 'VECT-2', 'VECT-2', 'user', 'model', array_fill(0.5::real, array[1536])::halfvec(1536))
		on conflict do nothing`)
	execFixture(t, ctx, db, "the end of the copies", copiesDone)

	if err := db.migrate(ctx, migrationsThrough(t, theVectorGone)); err != nil {
		t.Fatal(err)
	}

	var hashed, vectors []string
	if err := db.Pool.QueryRow(ctx, `select (select array_agg(id order by id) from embeddings where num_nonnulls(embedded_hash, model, embedded_at) > 0),
		(select array_agg(id order by id) from meaning_vectors)`).Scan(&hashed, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(hashed) != 1 || hashed[0] != "VECT-1" || len(vectors) != 1 || vectors[0] != "VECT-1" {
		t.Fatalf("texts with a hash, a model or a time: %q; vectors: %q; want VECT-1 alone in both", hashed, vectors)
	}

	_, err := db.Pool.Exec(ctx, `update embeddings set embedded_hash = 'blank' where id = 'VECT-2'`)
	var refusal *pgconn.PgError
	if !errors.As(err, &refusal) || refusal.ConstraintName != "embeddings_vector_whole" {
		t.Fatalf("a hash without a model and a time: %v, want a refusal by embeddings_vector_whole", err)
	}
}
