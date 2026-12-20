-- 20261117100019_issue_filings_changes.up.sql
-- replaces: 20261117100019_issue_filings_changes.up.sql sha256:c2aea6a0fc5dfc7cf892402c4e765a98276aed480057b4c2d160b462d29f3e09
--
-- issue_filings logs its changes (dispatch://INFRA-2916, R12), so a change names the day a filing
-- counts on whenever the filing moves: when the Legion facts consumer writes it,
-- rewrites its class, its filer's phase or the filed issue's tree root, or deletes it. Its own
-- migration, as 20261117100002 is for issue_facts: the transaction holds issue_filings's lock
-- alone, for milliseconds.
--
-- The function records each change in the change log's outbox through
-- delivery_change_log_pending (20261117100001), which takes no lock, so no write of a filing takes
-- the change log's lock (6900, 0100); the pending row's notification on 'delivery_changes' goes
-- out at the writer's commit, and a drain moves the row into delivery_changes (R19,
-- delivery.DrainPending).
--
-- repo holds the project key and ref the filed issue's key, as an issue_facts row's change does
-- (20261117100002): the project is the one whose Legion session filed the issue, which is the
-- project whose splitting measure counts the filing (metrics.SplittingDay). t_old and t_new are
-- the row's filed_at before and after, the time that names the filing's day:
--   an insert carries the new row's filed_at in t_new,
--   a delete carries the old row's in t_old,
--   an update carries both. An update that moves the filing to another project logs two rows,
--   the old project's with the old time alone and the new project's with the new time alone,
--   because one row names one project and both projects' days moved.
-- No reader acted on these rows at this release: it stored no day rows, and no view read a filing.
--
-- As the other triggers do, it writes no change row when nothing moved: the consumer's upsert
-- rewrites a filing only where a value differs, and an update that rewrites a row to the values it
-- holds logs nothing here.
--
-- One function and one trigger, reading and rewriting no row.
--
-- `issue_filings_changed` normally logs one pending `issue_filings` change per changed row, or two
-- on a project move, as described above. This table has no `updated_at` column.
--
-- The migrations that create `issue_facts` and `issue_filings` are additive, as are their triggers.
-- `20261117100001_delivery_changes_pending` drops and adds the `delivery_changes` check `not
-- valid`: no row is scanned, and `ACCESS EXCLUSIVE` covers only the catalog change. The previous
-- release neither reads nor writes the new tables and writes only the kinds the old check admitted.
-- replaces: 20261117100019_issue_filings_changes.up.sql sha256:2afce7d6605751cbca487dd2c0a88a57b52a1a47bc509cbfc49fcd0c5a1966fc
-- replaces: 20261117100019_issue_filings_changes.up.sql sha256:1e089e0fee213e248d6a1719baf4022df80391d36ba074fff583252c2494435a
-- replaces: 20261117100019_issue_filings_changes.up.sql sha256:f38820a6ad9ddddf2413908396251ced1547c4dd17d2e8981d7be6b05ff24f89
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
