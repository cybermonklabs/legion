-- replaces: 20261206095644_priority_members_order_fill.up.sql sha256:b5cfed45ceccc88352df0805d9ed559825a514e23f7209f52ef9edb4bac93752
-- replaces: 20261206095644_priority_members_order_fill.up.sql sha256:48915d2e27de1670249c807318b6ee9b88760e440aa26310c538987819c1fb9d
create table priority_members_order_fill (
  singleton boolean primary key default true check (singleton),
  cursor text not null default '',
  migration_xid xid8 not null,
  done boolean not null default false,
  completed_at timestamptz
);

insert into priority_members_order_fill (migration_xid) values (pg_current_xact_id());
