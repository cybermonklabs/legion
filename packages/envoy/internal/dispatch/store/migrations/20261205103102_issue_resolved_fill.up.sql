-- replaces: 20261205103102_issue_resolved_fill.up.sql sha256:1868e1937004a4dbed5401f02956b7ba5b0096fd0fddf111c8d9369f48742302
-- replaces: 20261205103102_issue_resolved_fill.up.sql sha256:90ca1f6e48cdbda6997ddf75f1f4e4087cebc7df4ce73706dd422a8de7fb1253
-- replaces: 20261205103102_issue_resolved_fill.up.sql sha256:3109e285a6ba68c4d3b815ea3e8ab1865fa1ce571c3d1233738ddacbd9b3912d
create table issue_resolved_fill (
  singleton boolean primary key default true check (singleton),
  cursor text not null default '',
  migration_xid xid8 not null,
  done boolean not null default false,
  completed_at timestamptz
);

insert into issue_resolved_fill (migration_xid) values (pg_current_xact_id());
