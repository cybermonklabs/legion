-- pgmigrate:non-transactional
-- replaces: 20261124011835_embeddings_window_unembedded_since.up.sql sha256:827aab251f61a5e711bf96b313df2ab25ce51ea2dfa393899bfa0f18f2c3cd7b
-- replaces: 20261124011835_embeddings_window_unembedded_since.up.sql sha256:aba7aadba1fbf88a49bd21625ca6af0ac693a85e2d93e1238d08ed6621fee735
-- replaces: 20261124011835_embeddings_window_unembedded_since.up.sql sha256:6474c2aa056583854805f096ddd3133fef49fdbd77bc48c12ffb01ffb0231979
-- replaces: 20261124011835_embeddings_window_unembedded_since.up.sql sha256:136313e07f25bd70229e158e7fd2e77eb3d0df0710d7ad9b2667deb9594393b3
-- 20261124011835_embeddings_window_unembedded_since.up.sql — the index of the window rows with no
-- vector of their current text, keyed so that the coverage counts read the oldest lacking one
-- from its first entry, built concurrently.
create index concurrently if not exists embeddings_window_unembedded_since
    on embeddings (kind, dead, pending_since)
    where kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]' and (embedding is null or embedded_hash is distinct from content_hash);
