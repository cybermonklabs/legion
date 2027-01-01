-- 20261230134816_delivery_freshness_error_text.up.sql
-- Say on delivery_freshness that the last reconcile failed, and no longer with which words.
--
-- PostgreSQL lets every login that can connect to a database LISTEN on each of its channels, whatever
-- the login may read. The error quotes what GitHub answered and can name a repository, so its text
-- stays in delivery_settings. A server's live delivery hub reads it there when a notification says
-- that there is an error (DeliveryHub.readFreshness).
--
-- A server of the release before takes last_error from the notification itself. So the member stays:
-- null while no error stands, and one fixed sentence while one does. When that server connects, or
-- first computes a view, it reads the row and shows the error's first 1,000 characters; after a
-- notification it shows the sentence in their place.
--
-- The rest of the body is 0156's. The block changes the text alone, in the definition that the function has: a create or
-- replace of its own would take back what it does not repeat, such as security definer and the search_path that another
-- migration may have given the function. It raises where the text is not 0156's, which the md5 is of, and so writes over
-- no change that it does not know. It takes no lock on a table and leaves the function's rights as they are, no
-- stored row is written, and an image rollback needs no statement.
do $replace$
declare
  replaced constant regprocedure := 'public.delivery_settings_changed()';
  body constant text := $body$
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
end $body$;
  definition text;
begin
  select replace(pg_get_functiondef(p.oid), p.prosrc, body) into definition
    from pg_catalog.pg_proc p where p.oid = replaced and md5(p.prosrc) = '0e9d608c9f9d9883c9e5f682450243dc';
  if definition is null then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = format('the body of %s is not the one that this migration replaces', replaced),
      hint = 'Another change replaced it: write that change and this one into one body.';
  end if;
  execute definition;
end
$replace$;
