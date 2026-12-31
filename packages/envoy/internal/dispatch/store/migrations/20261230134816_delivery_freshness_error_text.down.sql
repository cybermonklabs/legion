-- Puts back 0156's text, which sends up to 1,000 characters of the error to every login that
-- listens. An image rollback does not need it: a server of either release reads both forms.
-- Like the up file, it leaves whether the function runs as its owner, and its settings, as they are, and it raises
-- where the text is not the one it takes back, which the md5 is of.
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
      'last_error', left(new.last_error, 1000))::text);
  end if;
  return null;
end $body$;
  definition text;
begin
  select replace(pg_get_functiondef(p.oid), p.prosrc, body) into definition
    from pg_catalog.pg_proc p where p.oid = replaced and md5(p.prosrc) = '194ab78ff0fc54e3dca8a70f98678b97';
  if definition is null then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = format('the body of %s is not the one that this file takes back', replaced),
      hint = 'Another change replaced it: write that change and this one into one body.';
  end if;
  execute definition;
end
$replace$;

delete from public.schema_migrations where version = 20261230134816;
