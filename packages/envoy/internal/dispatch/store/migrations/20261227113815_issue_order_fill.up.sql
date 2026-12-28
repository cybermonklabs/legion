-- A separate transaction after trigger installation lets the boot fill wait out
-- writers that could have missed that trigger.
create table issue_order_fill (
  singleton boolean primary key default true check (singleton),
  cursor text not null default '',
  migration_xid xid8 not null,
  done boolean not null default false,
  completed_at timestamptz
);
revoke all on public.issue_order_fill from dispatch_app;
insert into issue_order_fill (migration_xid) values (pg_current_xact_id());
