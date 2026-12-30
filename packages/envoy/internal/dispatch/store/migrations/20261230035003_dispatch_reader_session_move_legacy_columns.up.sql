-- The read role reads two of the columns that 20261224082125_session_move_legacy_receipt adds to
-- session_moves: legacy_source_sandbox_uid, a Sandbox UID as sandbox_uid is, and
-- prior_registration_principal, the Envoy principal of the stopped registration.
-- prior_registration_key_thumbprint stays unreadable: it is the hash of that registration's key.
-- dispatch_reader_test.go names it in dispatchReaderNeverRead.
-- Each column is granted only where it stands, as 20261224052013_dispatch_reader_columns grants.
do $$
declare
  present text[];
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.session_moves') and attnum > 0 and not attisdropped);
  if 'legacy_source_sandbox_uid' = any (present) then
    grant select (legacy_source_sandbox_uid) on public.session_moves to dispatch_reader;
  end if;
  if 'prior_registration_principal' = any (present) then
    grant select (prior_registration_principal) on public.session_moves to dispatch_reader;
  end if;
end
$$;
