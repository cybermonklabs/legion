-- The btree indexes of production's embeddings, read on 2026-12-16, in production's OID order.
alter table embeddings add constraint embeddings_pkey primary key (kind, id);
create index embeddings_pending on embeddings (next_attempt_at, kind, id)
  where embedded_hash is distinct from content_hash and not dead;
create index embeddings_window_owner on embeddings (kind, split_part(id, '#', 1))
  where kind in ('document_block', 'comment_block', 'message_block', 'ask_part');
create index embeddings_kind_project on embeddings (kind, project_key)
  where kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part');
create index embeddings_window_unembedded_since on embeddings (kind, dead, pending_since)
  where kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]'
    and (embedding is null or embedded_hash is distinct from content_hash);
create index embeddings_window_embedded_since on embeddings (kind, dead, model, pending_since)
  where kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]'
    and embedding is not null and embedded_hash = content_hash;
create index embeddings_vector_model on embeddings (model)
  where kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part') and embedding is not null;
create index embeddings_dead_model on embeddings (dead_model)
  where kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part') and dead;
