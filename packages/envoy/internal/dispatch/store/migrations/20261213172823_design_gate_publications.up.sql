-- The publication row distinguishes an empty published set from no publication.
-- Older daemons publish no open verdict, so the nullable verdict remains unknown.
create table design_gate_publications (
    issue text primary key references issues(key) on delete cascade,
    published_at timestamptz not null,
    open boolean,
    open_present boolean not null default false
);
