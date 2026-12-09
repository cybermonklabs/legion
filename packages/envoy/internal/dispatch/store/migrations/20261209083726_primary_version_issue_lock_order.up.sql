-- 20261209083726_primary_version_issue_lock_order.up.sql
-- A primary-document version must lock its issue before it enqueues the issue's embedding.
-- The enqueue can hold both the embeddings row and search_coverage_issues row before the later
-- artifact_versions_issues_search trigger updates the issue's search vector.
-- An issue writer already holds the issue row when its triggers reach those same state rows.
-- Without one order, a version insert can wait on that issue writer while the writer waits on
-- the version insert's embedding or coverage state.
--
-- Take FOR NO KEY UPDATE OF i in the enqueue path, before either state row is touched.
-- It is the row lock the later search-vector update needs, compatible with foreign-key readers,
-- and it reads the title after an issue writer it waited for has committed.
-- Taking an issue lock only inside the coverage refresh would leave the embeddings-to-issue edge.
-- The latest-visible-version guard and the text helpers are unchanged.
-- A non-primary or project document still selects no issue and enqueues none.
--
-- This replaces one function body and executes none of it during migration, so it locks no data
-- table and rewrites no stored row.
-- Its signature, triggers and stored shapes stay unchanged: both server builds keep reading and
-- writing during a roll, and an image rollback needs no schema rollback.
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
    perform embeddings_enqueue('issue', v_key, issue_embedding_text(v_title, issue_embedding_spec(v_key)));
  end if;
  return new;
end;
$$;
