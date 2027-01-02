-- The read role reads two of the columns that 20261224082125_session_move_legacy_receipt adds to
-- session_moves: legacy_source_sandbox_uid, a Sandbox UID as sandbox_uid is, and
-- prior_registration_principal, the Envoy principal of the stopped registration.
-- prior_registration_key_thumbprint stays unreadable: it is the hash of that registration's key.
-- dispatch_reader_test.go names it in dispatchReaderNeverRead.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (legacy_source_sandbox_uid, prior_registration_principal) on public.session_moves to dispatch_reader;
end
$$;
