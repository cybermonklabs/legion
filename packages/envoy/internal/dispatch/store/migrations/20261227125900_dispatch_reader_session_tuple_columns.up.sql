do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (session_id, place, after_kind, after_at, after_seq, done, made_at)
    on public.session_tuple_marks to dispatch_reader;
end
$$;
