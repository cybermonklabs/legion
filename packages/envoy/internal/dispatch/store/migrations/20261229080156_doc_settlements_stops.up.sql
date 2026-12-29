-- How often a document's settlement was stopped at its limit since the document owes it, and when it
-- is tried again. The next try has more time for each stop, in whichever process runs it. Whatever
-- settles the document deletes the row, and the count with it.
alter table doc_settlements_pending
    add column stops integer not null default 0,
    add column retry_at timestamptz;

do $$
begin
    if exists (select 1 from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (stops, retry_at)
            on public.doc_settlements_pending to dispatch_reader;
    end if;
end
$$;
