-- Capture complete merge window decisions at the final input upsert, including from older writers.
set local lock_timeout = '500ms';

alter table merge_window_label_writes
    add column decided_at timestamptz,
    add column sent_at timestamptz,
    add column pass_id bigint;

alter table merge_window_events
    add column label_name text,
    add column actor_login text,
    add column actor_app_id bigint;

create table merge_window_decision_passes (
    pass_id bigint generated always as identity primary key,
    repo text not null,
    previous_pass_id bigint,
    input text not null,
    decided_at timestamptz not null,
    recorded_at timestamptz not null default clock_timestamp(),
    writer_xid xid8 not null default pg_current_xact_id(),
    decision_count bigint not null
);

create index merge_window_decision_passes_repo on merge_window_decision_passes (repo, pass_id);
create index merge_window_decision_passes_age on merge_window_decision_passes (recorded_at);

create table merge_window_pass_decisions (
    pass_id bigint not null references merge_window_decision_passes (pass_id) on delete cascade,
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    head text not null,
    verdict text not null check (verdict in ('held', 'free', 'unread')),
    holders jsonb not null default '[]',
    mergeable text not null default '',
    peer_read_until timestamptz,
    primary key (pass_id, number)
);

create function merge_window_capture_decision_pass() returns trigger language plpgsql as $$
declare
    prior merge_window_decision_passes%rowtype;
    previous bigint;
begin
    if tg_op = 'UPDATE' then
        select p.* into prior from merge_window_decision_passes p
        where p.repo = old.repo order by p.pass_id desc limit 1;
        if prior.writer_xid::xid = old.xmin and prior.input = old.input and prior.decided_at = old.decided_at
            and pg_current_xact_id()::text::numeric - prior.writer_xid::text::numeric between 0 and 2147483647 then
            previous := prior.pass_id;
        end if;
    end if;

    with decisions as materialized (
        select number, head, verdict, holders, mergeable, peer_read_until
        from merge_window_decisions where repo = new.repo
    ), pass as (
        insert into merge_window_decision_passes (repo, previous_pass_id, input, decided_at, decision_count)
        select new.repo, previous, new.input, new.decided_at, (select count(*) from decisions)
        returning pass_id
    )
    insert into merge_window_pass_decisions (pass_id, number, head, verdict, holders, mergeable, peer_read_until)
    select pass.pass_id, d.number, d.head, d.verdict, d.holders, d.mergeable, d.peer_read_until from pass cross join decisions d;

    return null;
end;
$$;

create trigger merge_window_capture_decision_pass after insert or update on merge_window_decision_inputs
    for each row execute function merge_window_capture_decision_pass();
alter table merge_window_decision_inputs enable always trigger merge_window_capture_decision_pass;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (decided_at, sent_at, pass_id) on public.merge_window_label_writes to dispatch_reader;
    grant select (label_name, actor_login, actor_app_id) on public.merge_window_events to dispatch_reader;
    grant select (pass_id, repo, previous_pass_id, decided_at, recorded_at, writer_xid, decision_count)
      on public.merge_window_decision_passes to dispatch_reader;
    grant select (pass_id, number, head, verdict, holders, mergeable, peer_read_until)
      on public.merge_window_pass_decisions to dispatch_reader;
  end if;
end
$$;
