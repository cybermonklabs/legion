package facts

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Acquirer lends a connection of its own, which takes the DO block that the store's pool refuses.
type Acquirer interface {
	AcquireFunc(context.Context, func(*pgxpool.Conn) error) error
}

// GiveEmbeddings lets a test write and read a text and its vector as one row, though the vector stands in
// meaning_vectors alone. An insert into embeddings_given writes the row of embeddings and, where the item has a
// project, its vector, in place of what stood there. The view embeddings_with_vectors holds both, and an update
// of it writes both.
func GiveEmbeddings(t testing.TB, database Acquirer) {
	t.Helper()
	if err := database.AcquireFunc(t.Context(), func(conn *pgxpool.Conn) error {
		_, err := conn.Exec(t.Context(), embeddingsGiven)
		return err
	}); err != nil {
		t.Fatalf("make embeddings_given and embeddings_with_vectors: %v", err)
	}
}

const embeddingsGiven = `
do $make$
declare
  v_columns text; v_set text; v_default record;
begin
  select string_agg(quote_ident(attname), ', ' order by attnum), string_agg(format('%1$I = excluded.%1$I', attname), ', ' order by attnum)
    into v_columns, v_set
    from pg_attribute where attrelid = 'public.embeddings'::regclass and attnum > 0 and not attisdropped;
  create table public.embeddings_given (like public.embeddings including defaults, embedding public.vector(1536), primary key (kind, id));
  execute format($body$
    create function public.embeddings_given_store() returns trigger language plpgsql as $store$
    begin
      insert into public.embeddings (%1$s) select %1$s from given on conflict (kind, id) do update set %2$s;
      insert into public.meaning_vectors as m (project_key, kind, id, owner_id, author_kind, model, embedding)
      select o.project_key, g.kind, g.id, o.owner_id, o.author_kind, g.model, g.embedding::public.halfvec(1536)
        from given g cross join lateral public.meaning_vectors_owner(g.kind, g.id) o
       where g.embedding is not null and g.model is not null
      on conflict (project_key, kind, id) do update
         set model = excluded.model, embedding = excluded.embedding, owner_id = excluded.owner_id, author_kind = excluded.author_kind;
      delete from public.embeddings_given;
      return null;
    end $store$ $body$, v_columns, v_set);
  create trigger embeddings_given_store after insert on public.embeddings_given
    referencing new table as given for each statement execute function public.embeddings_given_store();
  create view public.embeddings_with_vectors as
    select e.*, v.embedding from public.embeddings e
      left join lateral (select m.embedding::public.vector as embedding from public.meaning_vectors m
                          where m.kind = e.kind and m.id = e.id limit 1) v on true;
  execute format($body$
    create function public.embeddings_with_vectors_update() returns trigger language plpgsql as $update$
    begin
      if new.embedding is null then
        update public.embeddings set (%1$s) = row(%2$s) where kind = old.kind and id = old.id;
        delete from public.meaning_vectors where kind = old.kind and id = old.id;
      else
        insert into public.embeddings_given (%1$s, embedding) values (%2$s, new.embedding);
      end if;
      return new;
    end $update$ $body$, v_columns, (select string_agg('new.' || c, ', ') from unnest(string_to_array(v_columns, ', ')) c));
  create trigger embeddings_with_vectors_update instead of update on public.embeddings_with_vectors
    for each row execute function public.embeddings_with_vectors_update();
end $make$;`
