-- Records which registered Dispatch processes can preserve a document's move archive.

create table public.server_process_move_archive (
    instance uuid primary key
);

grant select, insert, update, delete on public.server_process_move_archive to dispatch_app, dispatch_open;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (instance) on public.server_process_move_archive to dispatch_reader;
  end if;
end
$$;
