-- 20261228190500_ci_lane_evidence.up.sql (red evidence only: the schema of the release, none of its functions)
--
-- The columns and the writer table of the CI lane evidence model, without its reads, so a test that
-- names them runs to its behavioural assertion on the release before.

create table ci_lane_writers (
    lane text primary key,
    generation bigint not null,
    writer text not null,
    holder uuid,
    hold_name text,
    taken_at timestamptz not null
);

alter table ci_event_positions add column last_applied_published_epoch bigint;
alter table ci_event_positions add column last_applied_published_bound timestamptz;

alter table ci_event_gaps add column reason text;
alter table ci_event_gaps add column durable_proved boolean not null default false;

-- The read role dispatch_reader reads the new columns and table, as it reads the rest of the CI
-- lane; none holds a credential, a key or a token. The functions run with the caller's privileges
-- and take scalar arguments, so a reader needs only these column grants to call them.
do $$
begin
    if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        return;
    end if;
    grant select (lane, generation, writer, holder, hold_name, taken_at) on public.ci_lane_writers to dispatch_reader;
    grant select (last_applied_published_epoch, last_applied_published_bound) on public.ci_event_positions to dispatch_reader;
    grant select (durable_proved, reason) on public.ci_event_gaps to dispatch_reader;
end
$$;
