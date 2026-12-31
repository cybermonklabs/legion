-- pgmigrate:non-transactional
-- replaces: 20261124011836_embeddings_window_embedded_since.up.sql sha256:c81755f8cc839088f4b9444762cfee5018100df832e57f2b16c2598f0ec56905
-- replaces: 20261124011836_embeddings_window_embedded_since.up.sql sha256:b543ff3e8a1fecb31eb6d139068eba69d3c8ba7657c4187044fd3f69f05e1ef4
-- replaces: 20261124011836_embeddings_window_embedded_since.up.sql sha256:eef12a4fe5c74a958bf57a37310a84624aeb2c589a6221c1e9e48db4cd577a1f
-- replaces: 20261124011836_embeddings_window_embedded_since.up.sql sha256:a7af595ce0e952db2103b4b298f23b20b98c8fa64a324c21ca10f1ed3df34354
-- replaces: 20261124011836_embeddings_window_embedded_since.up.sql sha256:58eb241c3e0c565bf4f2e72e169068867300b9926fbe080f8a8c1019879f12a6
-- 20261124011836_embeddings_window_embedded_since.up.sql — the index of the window rows embedded
-- at their current text, keyed so that the coverage counts read the oldest one that records no
-- model or that another model embedded from its first entry, built concurrently.
create index concurrently if not exists embeddings_window_embedded_since
    on embeddings (kind, dead, model, pending_since)
    where kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]' and embedding is not null and embedded_hash = content_hash;
