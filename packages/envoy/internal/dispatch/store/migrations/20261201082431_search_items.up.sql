-- replaces: 20261201082431_search_items.up.sql sha256:1ad0132f19e8c478866e35670f02d49bff1ab5d281a7a49aa23db2f22b52a14a
-- replaces: 20261201082431_search_items.up.sql sha256:c4f1762058dd10cff605e9cdd833352562471fc94d60eac701a91a2676ef6e6f
create table search_items (
  kind text not null check (kind in ('issue', 'document', 'comment', 'ask', 'message')),
  id text not null,
  -- Null for a comment or an ask on a session's document, which belongs to no project, as
  -- today's arm reads it.
  project_key text,
  issue_key text,
  author jsonb,
  written_at timestamptz not null,
  node_kind text not null,
  node_id text not null,
  name text not null default '',
  text text not null,
  search tsvector not null,
  primary key (kind, id)
);

create table search_items_fill (
  singleton boolean primary key default true check (singleton),
  kind text not null default '',
  id text not null default '',
  done boolean not null default false,
  completed_at timestamptz
);

insert into search_items_fill (done, completed_at)
select not held.searchable, case when not held.searchable then now() end
  from (
    select exists (select 1 from issues)
        or exists (
             select 1
               from artifacts a
               join projects p on p.key = a.project_key
               join document_search d on d.artifact_id = a.id
              where a.kind = 'doc')
        or exists (select 1 from comments)
        or exists (select 1 from asks)
        or exists (select 1 from messages m join issues i on i.key = m.issue_key)
        as searchable
  ) held;
