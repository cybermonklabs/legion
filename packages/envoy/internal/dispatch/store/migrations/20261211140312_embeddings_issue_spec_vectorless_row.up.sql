-- A spec version can update an issue's embedding text without inserting a vector into HNSW
-- when the row holds no vector. Keep that pending row at the full title and newest spec, including
-- an issue created with its spec in one transaction: its insert enqueued the title before the
-- spec existed. Leaving that snapshot at the title would send an avoidable stale input to the
-- model beside the full text built by the owed claim.
--
-- Lock the issue first, as 20261209083726 and 20261209213003 do. Then try the embeddings row
-- FOR UPDATE SKIP LOCKED, with embedding IS NULL in the locking read. A pending claim or vector
-- write holding the row is skipped, never waited for. The locking read rechecks a tuple a write
-- committed after its snapshot, so a vector that arrived meanwhile sends this version down the
-- owed path too. Once locked, the row cannot acquire a vector before embeddings_enqueue updates
-- it. That helper keeps the text, hash, retry reset, project and notification rules in one place;
-- a NULL vector enters neither HNSW index. Its coverage refresh takes the issue's state row, as
-- the version's later coverage trigger already does, in issue -> embeddings -> state order.
--
-- A missing, held or vector-bearing row keeps 20261209213003's owed upsert unchanged. An owed
-- row from an earlier version is left alone even after an in-place update: the queue clears it
-- once its issue's row holds the current text. An in-flight pending or owed commit is guarded by
-- the content_hash it read, so it cannot overwrite the newer text. A rollback undoes the text
-- update with the spec version. Only the highest version of a multi-row insert acts, as before.
--
-- This replaces one function body and executes none of it at migration time: no existing data
-- table is locked or rewritten. It is a forward repair for databases that already ran
-- 20261209213003; that migration's text and recorded identity are unchanged. Both builds keep
-- reading and writing during a roll. Older queues can embed the ordinary pending row; owed rows
-- still wait for a queue that reads them, as before. An image rollback needs no schema rollback.
create or replace function embeddings_enqueue_issue_spec() returns trigger language plpgsql as $$
declare
  v_key text;
  v_title text;
begin
  select i.key, i.title into v_key, v_title
  from artifacts a join issues i on i.key = a.issue_key
  where a.id = new.artifact_id and a.is_primary
  for no key update of i;
  if found and not exists (
    select 1 from artifact_versions v
    where v.artifact_id = new.artifact_id and v.number > new.number
  ) then
    perform 1 from embeddings e
    where e.kind = 'issue' and e.id = v_key and e.embedding is null
    for update skip locked;
    if found then
      perform embeddings_enqueue('issue', v_key, issue_embedding_text(v_title, issue_embedding_spec(v_key)));
    else
      insert into embeddings_issue_owed (issue_key, owed_at, next_attempt_at)
      values (v_key, now(), now())
      on conflict (issue_key) do update
        set owed_at = greatest(excluded.owed_at, embeddings_issue_owed.owed_at + interval '1 microsecond'),
            next_attempt_at = excluded.next_attempt_at;
      perform pg_notify('dispatch_embeddings', '');
    end if;
  end if;
  return new;
end;
$$;
