-- replaces: 20261120021308_search_text_versions.up.sql sha256:ad5ac646b29f2e935d80f59ae7e5806b253a2ab54f537925a905e1f5651a4546
-- replaces: 20261120021308_search_text_versions.up.sql sha256:792f62451057afc44e538f49065fcb2a60bd4390d419177f2bddb457ba62bd99
-- replaces: 20261120021308_search_text_versions.up.sql sha256:d78e7f84ec2e9cda73aefe46788a86cc80c69e49fae7c10b973fea9f8e0958f7
-- replaces: 20261120021308_search_text_versions.up.sql sha256:a011bd4597914c804262ee529571936c5cfecbb01c81a8aace754ee129e33765
-- replaces: 20261120021308_search_text_versions.up.sql sha256:0e2e3828067100eb56671e72596f67d1d2c97f740cf7f6cf487c82e079c33459
create table search_text_versions (
    kind text not null check (kind in ('issue', 'comment', 'message', 'ask')),
    id text not null,
    issue_key text,
    project_key text not null,
    event_id bigint not null,
    event_seq integer not null,
    started_at timestamptz not null,
    body text not null,
    body_from text not null check (body_from in ('event', 'row', 'blocks', 'history', 'cut')),
    spec_artifact_id uuid,
    spec_version integer,
    search tsvector not null,
    primary key (kind, id, event_seq)
);

create index search_text_versions_item_start on search_text_versions (kind, id, started_at) include (event_seq);

create index search_text_versions_search on search_text_versions using gin (search) with (fastupdate = off);

create table search_text_versions_fill (
    id smallint primary key check (id = 1),
    event_id bigint not null,
    event_at timestamptz,
    reach timestamptz,
    holder uuid,
    rules smallint not null,
    updated_at timestamptz not null default now()
);
