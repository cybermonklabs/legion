-- replaces: 20261101181501_doc_ask_block_authors.up.sql sha256:dd58e1dc4e7995d05022034bfc6b80de7d2b6045a1276524c0a421c954e59ea6
-- replaces: 20261101181501_doc_ask_block_authors.up.sql sha256:c2bf9bc4676f1ed2ffef00824eda4a6b1fa3eae84404258cf7cbaabedd08318b
create table doc_ask_block_authors (
  artifact_id uuid not null references artifacts(id) on delete cascade,
  block_id text not null,
  actor jsonb not null,
  recorded_at timestamptz not null default now()
);
create unique index doc_ask_block_authors_block
  on doc_ask_block_authors (artifact_id, block_id_key(block_id));
