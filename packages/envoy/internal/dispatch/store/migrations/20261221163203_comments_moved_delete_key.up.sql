-- 20261221163203_comments_moved_delete_key.up.sql
--
-- comments_moved_delete_key, a BEFORE row trigger on the delete of a moved post's comment
-- (comments.moved, 20261221163021): an update of deleted_at, as both builds' delete writes first
-- (api/post_history.go), and a hard delete. Outside the mirroring guard it takes the post's
-- message-side meaning_vectors key shared, as the window triggers of 20261221163134 do, before the
-- row is written: so the delete's first write waits for a batch of this release's vector copy that
-- holds the key, and the window statement the delete runs later starts on a snapshot after that
-- batch's commit and sees the twins it wrote (a window statement's delete of dropped windows reads
-- the snapshot of its own start, refs/blocks.go). It is SQL, so it covers a delete through either
-- build. Under the guard it takes no key: a mirrored delete's writer holds it already, and the copy
-- would otherwise take one key per moved post. On a hard delete it also removes the comment's
-- copies from moved_comment_vectors (20261221163023), which holds no foreign key to comments,
-- whatever the guard.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- comments, which holds its writes, not its reads, until commit, and reads no row. Half a second,
-- shorter than deadlock_timeout, makes this migration give up first with 55P03, having applied
-- nothing, and the runner tries it again within its retry budget (internal/pgmigrate/doc.go). The
-- release before this one deletes a comment as before; rolling back past this migration is its
-- .down.sql.
set local lock_timeout = '500ms';

create function comments_moved_delete_key() returns trigger
language plpgsql set plan_cache_mode = force_custom_plan as $$
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) is distinct from 'on' then
    perform pg_catalog.pg_advisory_xact_lock_shared(pg_catalog.hashtextextended('meaning_vectors:message_block/message/' || old.id::text, 0));
  end if;
  if tg_op = 'DELETE' then
    delete from public.moved_comment_vectors v
    using public.embeddings e
    where e.kind = 'comment_block' and pg_catalog.split_part(e.id, '#', 1) = 'comment/' || old.id::text
      and v.project_key = e.project_key and v.id = e.id;
    return old;
  end if;
  return new;
end;
$$;

create trigger comments_moved_delete_key before update of deleted_at or delete on comments
  for each row when (old.moved)
  execute function comments_moved_delete_key();
