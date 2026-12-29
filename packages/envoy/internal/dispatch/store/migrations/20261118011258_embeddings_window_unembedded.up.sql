-- pgmigrate:non-transactional
-- replaces: 20261118011258_embeddings_window_unembedded.up.sql sha256:d2152c7203b2aa254802a6e891a3024c64e00607e93cf46cef6f65e38f03af64
-- replaces: 20261118011258_embeddings_window_unembedded.up.sql sha256:41cab27ebd83d1ed573f7575fdd1100d79158f4f1d4f242802401dc32caf7d2f
-- replaces: 20261118011258_embeddings_window_unembedded.up.sql sha256:cf9c63db44fb9d5a14944c35301b4df898c425bfc9ce59d6dc162640a605a482
-- replaces: 20261118011258_embeddings_window_unembedded.up.sql sha256:74fb46d586ed211d4cc3f51231bcf84b66e84b1b1b52a0601944df6de5d379c1
-- 20261118011258_embeddings_window_unembedded.up.sql — the second of the two indexes the search
-- coverage statement reads the window kinds through, built concurrently.
create index concurrently if not exists embeddings_window_unembedded
    on embeddings (kind)
    where kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]' and (embedding is null or embedded_hash is distinct from content_hash);
