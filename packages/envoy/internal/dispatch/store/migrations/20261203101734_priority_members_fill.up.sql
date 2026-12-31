-- replaces: 20261203101734_priority_members_fill.up.sql sha256:17d7b538712cc2abaa18dea39eefdd307cd689417a8a481f6f71c141a21ba975
-- replaces: 20261203101734_priority_members_fill.up.sql sha256:39c75b84a3e78e9426f6e881abae5e663d8778777cbe3317d9d41d307191ff3d
-- replaces: 20261203101734_priority_members_fill.up.sql sha256:61322da6e48155ebc6de1423e16f394b2d1e44e435e681ca9b668f01c37535b1
-- replaces: 20261203101734_priority_members_fill.up.sql sha256:886ac2a3cdbc9532a2c8974322816a68a5ca6a406577f704c6f3d686e9a0eecd
create table priority_members_fill (
  singleton boolean primary key default true check (singleton),
  cursor text not null default '',
  migration_xid xid8 not null,
  done boolean not null default false,
  completed_at timestamptz
);

insert into priority_members_fill (migration_xid) values (pg_current_xact_id());
