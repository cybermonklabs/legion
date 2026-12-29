-- replaces: 20261206010102_priority_members_fields_fill.up.sql sha256:8373ebfefdb007e9ac5b2fee092b4bf24cfd2c2a62111056f020e78c8a444248
-- replaces: 20261206010102_priority_members_fields_fill.up.sql sha256:6a3ea6ea503eaa68088dc42fb2964cc9382012defdbddaec15ac7fd39729e569
-- replaces: 20261206010102_priority_members_fields_fill.up.sql sha256:665310c257da37f7db7105a4560664218cf13eb0fd238fc9ec5e9b43d560977a
create table priority_members_fields_fill (
  singleton boolean primary key default true check (singleton),
  cursor text not null default '',
  migration_xid xid8 not null,
  done boolean not null default false,
  completed_at timestamptz
);

insert into priority_members_fields_fill (migration_xid) values (pg_current_xact_id());
