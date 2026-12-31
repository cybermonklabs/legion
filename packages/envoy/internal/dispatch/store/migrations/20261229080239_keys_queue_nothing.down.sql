set local lock_timeout = '3s';
create or replace function public.issue_facts_changed() returns trigger language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  ignored constant text[] := array['updated_at'];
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
begin
  if tg_op = 'INSERT' then
    perform delivery_change_log_pending('issue_filings', null, new.project_key, new.issue_key, null, new.filed_at);
  elsif tg_op = 'DELETE' then
    perform delivery_change_log_pending('issue_filings', null, old.project_key, old.issue_key, old.filed_at, null);
  elsif to_jsonb(old) is distinct from to_jsonb(new) then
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
  after insert or delete or update on public.document_search
  for each row execute function public.document_search_items_queue();
