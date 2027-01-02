-- 20270102060000_lost_places.up.sql
--
-- The one-time job of the lost places gives comments and questions their place in a document back
-- (docs.SettleLostPlaces). lost_places_control says what the job is asked for, and lost_places lists the rows with what
-- each was before and is after, so that the step "take back" can undo the job.
--
-- The release before this one neither reads nor writes the two tables, so it serves beside this one while the release
-- rolls (internal/dispatch/store/README.md, "Rolling releases").
create table public.lost_places_control (
    singleton boolean primary key default true check (singleton),
    step text not null default 'count' check (step in ('count', 'counted', 'return', 'returned', 'take back', 'taken back')),
    kinds smallint[] not null default '{1,2,3,4}' check (kinds <@ '{1,2,3,4}'),
    started_at timestamptz,
    ended_at timestamptz,
    result jsonb
);
insert into public.lost_places_control default values;

create table public.lost_places (
    id uuid primary key,
    artifact_id uuid not null,
    mark_type text not null check (mark_type in ('proofComment', 'dispatchAsk')),
    kind smallint not null check (kind between 1 and 4),
    before jsonb,
    after jsonb,
    marked_before jsonb,
    returned_at timestamptz check (returned_at is null or before is not null),
    taken_back_at timestamptz check (taken_back_at is null or returned_at is not null)
);

alter table only public.lost_places_control enable row level security;
create policy dispatch_row_security on public.lost_places_control to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.lost_places_control using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke all on public.lost_places_control from public, dispatch_app;
alter table only public.lost_places enable row level security;
create policy dispatch_row_security on public.lost_places to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.lost_places using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke all on public.lost_places from public, dispatch_app;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (singleton, step, kinds, started_at, ended_at, result) on public.lost_places_control to dispatch_reader;
    grant select (id, artifact_id, mark_type, kind, before, after, marked_before, returned_at, taken_back_at) on public.lost_places to dispatch_reader;
  end if;
end
$$;
