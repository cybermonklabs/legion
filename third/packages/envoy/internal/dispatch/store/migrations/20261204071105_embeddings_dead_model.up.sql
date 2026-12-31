-- pgmigrate:non-transactional
-- replaces: 20261204071105_embeddings_dead_model.up.sql sha256:d82af20bca0d9e112c7dc218cdc9ceca8385cc0db80f788603f5d49b9e9dc014
-- replaces: 20261204071105_embeddings_dead_model.up.sql sha256:39eff00facffab2fbb4a6d38fcf1b65ed550b5b896b90ce69df8e87d394f73f9
-- 20261204071105_embeddings_dead_model.up.sql — the index of the covered kinds' dead rows, keyed
-- by the identity each was confirmed dead under, so the coverage pass finds a row dead under
-- another identity from the first entry on either side of its own, built concurrently.
create index concurrently if not exists embeddings_dead_model
    on embeddings (dead_model)
    where kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part') and dead;
