-- 20261230134816_delivery_freshness_error_text.up.sql
-- Say on delivery_freshness that the last reconcile failed, and no longer with which words.
--
-- PostgreSQL lets every login that can connect to a database LISTEN on each of its channels, whatever
-- the login may read. The error quotes what GitHub answered and can name a repository, so its text
-- stays in delivery_settings. A server's live delivery hub reads it there when a notification says
-- that there is an error (DeliveryHub.applyFreshness).
--
-- A server of the release before shows the notification's last_error itself. So the member stays:
-- null while no error stands, and one fixed sentence while one does, which that server sends in the
-- error's place until it stops.
--
-- The rest of the body is 0156's. create or replace takes no lock on a table and leaves the
-- function's rights as they are, no stored row is written, and an image rollback needs no statement.
create or replace function delivery_settings_changed() returns trigger language plpgsql as $$
declare
  freshness constant text[] := array['last_event_at', 'last_reconcile_at', 'last_error', 'updated_at'];
begin
  if tg_op <> 'UPDATE' or (to_jsonb(old) - freshness) is distinct from (to_jsonb(new) - freshness) then
    perform delivery_change_log('settings', null, null, null, null, null);
    perform pg_notify('dispatch_delivery_settings', '');
  end if;
  if tg_op <> 'DELETE' then
    perform pg_notify('delivery_freshness', json_build_object(
      'last_event_at', new.last_event_at, 'last_reconcile_at', new.last_reconcile_at,
      'last_error', case when new.last_error is not null then 'The last delivery reconcile failed.' end)::text);
  end if;
  return null;
end $$;
