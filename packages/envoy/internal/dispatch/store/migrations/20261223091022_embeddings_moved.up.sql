-- 20261223091022_embeddings_moved.up.sql
--
-- embeddings.moved marks a window of a moved post: a comment_block row whose comment holds
-- comments.moved (20261223091021). embeddings_moved_mark, a BEFORE INSERT trigger whose condition
-- is the comment_block kind, sets it from the owner comment's mark by one probe of comments'
-- primary key, so no writer carries it and one rule marks every window. Every insert into
-- embeddings goes through embeddings_enqueue or embeddings_enqueue_window, but the coverage pass's
-- issue insert and the twins' inserts, and each is an insert this trigger sees. Every update names
-- its columns and none names this one, so a window keeps its mark: a window rewrite deletes the
-- windows the new set lacks and upserts the rest, so a window that survives keeps its row and a
-- new one is inserted and marked. The trigger runs under the mirroring guard as outside it.
--
-- The mark and its trigger are committed before the first mirror migration that can insert a
-- comment window from a message, so no stored row needs a backfill: before the mirror, no comment
-- is a moved post.
--
-- The column has a constant default, which writes one pg_attribute row with the default as every
-- stored row's value and rewrites no row (20261109120000's header). The release before this one
-- names its columns in every insert, so its rows take the default unless the trigger marks them,
-- and it serves on this schema. Adding the column takes ACCESS EXCLUSIVE on embeddings, and
-- `create trigger` SHARE ROW EXCLUSIVE, until commit, and every read and write of embeddings waits
-- behind them for the moment of the catalog writes. Half a second, shorter than deadlock_timeout,
-- makes this migration give up first with 55P03, having applied nothing, and the runner tries it
-- again within its retry budget (internal/pgmigrate/doc.go). Rolling back past it is an image
-- rollback alone.
set local lock_timeout = '500ms';

alter table embeddings add column moved boolean not null default false;

create function embeddings_moved_mark() returns trigger language plpgsql as $$
declare
  v_owner text := pg_catalog.split_part(new.id, '#', 1);
begin
  if v_owner ~* '^comment/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then
    new.moved := coalesce(
      (select c.moved from public.comments c where c.id = pg_catalog.split_part(v_owner, '/', 2)::uuid), false);
  end if;
  return new;
end $$;

create trigger embeddings_moved_mark before insert on embeddings
  for each row when (new.kind = 'comment_block')
  execute function embeddings_moved_mark();
