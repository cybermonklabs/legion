-- 20261229080239_keys_queue_nothing.up.sql - a change of a row's keys alone queues no work.
--
-- The fill of the keys updates every stored row. A row of search_items is read from the named columns of document_search
-- and takes its keys from the document. A delivery change is read from the facts and the filing of an issue. project_key
-- is one of those, so a move to another project still logs a change.
--
-- The new trigger holds up the saves of document_search and none of its reads.
set local lock_timeout = '3s';
create or replace function public.issue_facts_changed() returns trigger language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  ignored constant text[] := array['updated_at', 'target_project_keys', 'target_owner_required', 'target_parties',
    'copied_project_keys', 'copied_owner_required', 'copied_parties'];
begin
  if tg_op = 'INSERT' then
    perform delivery_change_log_pending('issue_facts', null, new.project_key, new.issue_key, null, new.closed_at);
  elsif tg_op = 'DELETE' then
    perform delivery_change_log_pending('issue_facts', null, old.project_key, old.issue_key, old.closed_at, null);
  elsif (to_jsonb(old) - ignored) is distinct from (to_jsonb(new) - ignored) then
    perform delivery_change_log_pending('issue_facts', null, new.project_key, new.issue_key, old.closed_at, new.closed_at);
    if old.repo is distinct from new.repo then
      perform delivery_change_log_pending('issue_filings', null, filing.project_key, filing.issue_key, filing.filed_at, filing.filed_at)
      from issue_filings filing where filing.issue_key = new.issue_key;
    end if;
  end if;
  return null;
end $$;
create or replace function public.issue_filings_changed() returns trigger language plpgsql as $$
declare
  ignored constant text[] := array['target_project_keys', 'target_owner_required', 'target_parties',
    'copied_project_keys', 'copied_owner_required', 'copied_parties'];
begin
  if tg_op = 'INSERT' then
    perform delivery_change_log_pending('issue_filings', null, new.project_key, new.issue_key, null, new.filed_at);
  elsif tg_op = 'DELETE' then
    perform delivery_change_log_pending('issue_filings', null, old.project_key, old.issue_key, old.filed_at, null);
  elsif (to_jsonb(old) - ignored) is distinct from (to_jsonb(new) - ignored) then
    if old.project_key = new.project_key then
      perform delivery_change_log_pending('issue_filings', null, new.project_key, new.issue_key, old.filed_at, new.filed_at);
    else
      perform delivery_change_log_pending('issue_filings', null, old.project_key, old.issue_key, old.filed_at, null);
      perform delivery_change_log_pending('issue_filings', null, new.project_key, new.issue_key, null, new.filed_at);
    end if;
  end if;
  return null;
end $$;
create or replace trigger document_search_items_queue
  after insert or delete or update of artifact_id, number, created_at, search on public.document_search
  for each row execute function public.document_search_items_queue();
