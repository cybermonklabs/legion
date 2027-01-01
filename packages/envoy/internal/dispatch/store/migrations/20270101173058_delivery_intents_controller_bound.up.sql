-- Whether a deliberate delivery intent to a session keeps the wait of a message to the controller (INFRA-9487 R2):
-- true when its session held a controller role at the write, or when the writer could not read the role claims then.
-- Every other session intent keeps the limits of the release before this one. A role intent ignores the column: its
-- target says whether it names a project's controller role.
-- The default is a constant, so the add rewrites no row, and an earlier release, whose inserts name their columns,
-- writes false beside it.
set local lock_timeout = '500ms';
alter table public.delivery_intents add column controller_bound boolean not null default false;
grant select (controller_bound) on public.delivery_intents to dispatch_reader;
