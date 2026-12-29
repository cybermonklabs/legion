-- replaces: 20261117100019_issue_filings_changes.up.sql sha256:c2aea6a0fc5dfc7cf892402c4e765a98276aed480057b4c2d160b462d29f3e09
-- replaces: 20261117100019_issue_filings_changes.up.sql sha256:2afce7d6605751cbca487dd2c0a88a57b52a1a47bc509cbfc49fcd0c5a1966fc
-- replaces: 20261117100019_issue_filings_changes.up.sql sha256:1e089e0fee213e248d6a1719baf4022df80391d36ba074fff583252c2494435a
-- replaces: 20261117100019_issue_filings_changes.up.sql sha256:f38820a6ad9ddddf2413908396251ced1547c4dd17d2e8981d7be6b05ff24f89
-- replaces: 20261117100019_issue_filings_changes.up.sql sha256:f918e494d6930253ce15e0fca26c26f71d83aa92dadd82b59bbffa0cffe57d9f
create function issue_filings_changed() returns trigger language plpgsql as $$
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

create trigger issue_filings_changed after insert or update or delete on issue_filings
  for each row execute function issue_filings_changed();
