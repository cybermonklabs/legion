-- replaces: 20261104010400_embedding_window_states.up.sql sha256:b901992dc89042fd504dc5b411f3657e2c57c31462099a8c937ea20927419c9a
-- replaces: 20261104010400_embedding_window_states.up.sql sha256:23347fd8428d60a3847e9c3f8beb09e7a037bc3d4fc60e745dad46cd4c58b718
-- replaces: 20261104010400_embedding_window_states.up.sql sha256:185cb7f7681ea1ae0c2474cb90843a2a32f2b35af8d17bc858ac1a49c344aefd
create table embedding_window_states (
  kind text not null check (kind in ('document_block', 'comment_block', 'message_block', 'ask_part')),
  owner_key text not null,
  block_state text not null,
  written_at timestamptz not null default now(),
  primary key (kind, owner_key)
);
