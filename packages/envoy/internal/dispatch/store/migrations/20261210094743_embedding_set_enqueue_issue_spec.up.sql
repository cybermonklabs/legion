-- 20261210094743_embedding_set_enqueue_issue_spec.up.sql
-- A new version of an issue's primary document sends the issue's text to every live set of the
-- new store again, as it did before 20261209083726.
--
-- 20261130135509_embedding_sets made embeddings_enqueue_issue_spec read the spec once and send the
-- issue's text both to embeddings and to each live set of the new store
-- (embedding_set_enqueue_issue). 20261209083726_primary_version_issue_lock_order then replaced
-- that body with one that locks the issue (FOR NO KEY UPDATE OF i) before it enqueues, so a
-- version insert and an issue writer take the issue row and the embedding state rows in one
-- order. It sorts after 20261130135509 and was written without its call, so in every database
-- that ran both, a new primary-document version left each set of the new store with the issue's
-- text from before that version.
--
-- This body is 20261209083726's, its lock and its probe of a later version unchanged, with the
-- spec read once into v_spec and sent to the sets after the embeddings store's enqueue, as
-- 20261130135509 placed it. The lock is taken before either enqueue touches a state row, so the
-- sets' rows join the order 20261209083726 set and add no edge to it.
--
-- This replaces one function body and executes none of it during migration, so it locks no data
-- table and rewrites no stored row.
-- Its signature, triggers and stored shapes stay unchanged: both server builds keep reading and
-- writing during a roll, and an image rollback needs no schema rollback.
create or replace function embeddings_enqueue_issue_spec() returns trigger language plpgsql as $$
declare
  v_key text;
  v_title text;
  v_spec text;
begin
  select i.key, i.title into v_key, v_title
  from artifacts a join issues i on i.key = a.issue_key
  where a.id = new.artifact_id and a.is_primary
  for no key update of i;
  if found and not exists (
    select 1 from artifact_versions v
    where v.artifact_id = new.artifact_id and v.number > new.number
  ) then
    v_spec := issue_embedding_spec(v_key);
    perform embeddings_enqueue('issue', v_key, issue_embedding_text(v_title, v_spec));
    perform public.embedding_set_enqueue_issue(v_key, v_title, v_spec);
  end if;
  return new;
end;
$$;
