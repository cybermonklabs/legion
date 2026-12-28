alter table public.spec_query_heads add column fact_count bigint not null default 0;

create table public.spec_query_writer_fence (
    singleton boolean primary key check (singleton)
);

create function public.require_spec_query_writer() returns trigger language plpgsql as $$
begin
    if not pg_catalog.pg_try_advisory_xact_lock(4922524893101311303) then
        raise exception using errcode = 'GX012', message = 'the server registry is changing';
    end if;
    if exists (select from public.spec_query_writer_fence)
        and not exists (select from public.server_process_spec_query_heads where instance = new.instance) then
        raise exception using errcode = '23514', message = 'a marked specification requires spec-query-heads';
    end if;
    return null;
end $$;

create constraint trigger server_processes_require_spec_query_writer
    after insert or update of heartbeat_at, commit on public.server_processes
    deferrable initially deferred for each row execute function public.require_spec_query_writer();
