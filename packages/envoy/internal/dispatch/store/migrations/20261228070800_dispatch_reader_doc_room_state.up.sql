-- doc_room_state is older than the read-role cutover, which does not name it.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader')
      and to_regclass('public.doc_room_state') is not null then
    grant select (artifact_id, generation, head, removed, removed_at) on public.doc_room_state to dispatch_reader;
  end if;
end
$$;
