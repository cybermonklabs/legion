-- replaces: 20261101162254_decision_records.up.sql sha256:6c33bdd10e9fdd277a1f1f2a6dbe2422739dc16ad6b6a78a33f5dae67b428f51
-- replaces: 20261101162254_decision_records.up.sql sha256:0bfd94caf6bbc620c56b485aeced229054909ca2d51c49431c8fb123cc27fe13
create table decision_keeps (
  artifact_id uuid not null references artifacts(id) on delete cascade,
  block_id text not null,          -- the decision's heading block
  text_sha256 text not null,       -- the decision's whole text when it was kept
  changed_version integer not null,
  kept_by text not null,
  kept_at timestamptz not null default now(),
  primary key (artifact_id, block_id)
);
create table user_document_reads (
  login text not null,
  artifact_id uuid not null references artifacts(id) on delete cascade,
  version integer not null,
  read_at timestamptz not null default now(),
  primary key (login, artifact_id)
);
