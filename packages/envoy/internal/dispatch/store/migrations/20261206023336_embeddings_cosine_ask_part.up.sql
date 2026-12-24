-- pgmigrate:non-transactional
-- 20261206023336_embeddings_cosine_ask_part.up.sql — the HNSW index of the asks' window vectors
-- alone, which search's ask arm (meaning_ask_candidates) and the related-item check's
-- cross-project leg (relatedOtherProjectsSQL) order by, built concurrently.
--
-- Why it exists is 20261206023337_embeddings_cosine_message_block's reason, for the ask arm. On
-- production on 2026-12-06 embeddings_cosine held 3,471,625 vectors, 26,041 of them ask windows
-- (0.75%), and the plan of search's statement of every project read all 26,885 that the planner
-- counted through embeddings_kind_project, hashed the whole of asks to join them, and sorted them
-- by distance to keep 1,000 (dispatch://INFRA-6601/artifact/infra6601-meaning-plans-out-txt):
-- 247,474 shared buffers of the statement's 1,245,451 in production's split of 2026-11-26
-- (dispatch://INFRA-4864/artifact/production-split-report-txt), the same for each word it measured. With this
-- index the arm's walk reads ask windows alone and stops at its limit. Its predicate is the arm's
-- own conditions, `kind = 'ask_part' and embedding is not null`, written as literals, so the
-- planner proves it under the generic plan too; its operator class and build parameters are
-- embeddings_cosine's. The walk is approximate where the sort was exact, as the document and
-- comment arms already are. An ask window's vector goes into this index beside embeddings_cosine.
--
-- Boot cost and failed-build recovery are 20261206023337's:
-- two passes over the table's heap under SHARE UPDATE EXCLUSIVE, the
-- graph of the kind's vectors built in pgmigrate.IndexBuildMaintenanceWorkMem, and an INVALID
-- index that the next boot drops and builds again. While it is invalid the arm plans as it did
-- before this index.
-- replaces: 20261206023336_embeddings_cosine_ask_part.up.sql sha256:cb09871515243dce8cd23840869321cb217e818c39ec996760670e72c6293c6b
create index concurrently if not exists embeddings_cosine_ask_part
    on embeddings using hnsw (embedding vector_cosine_ops)
    where kind = 'ask_part' and embedding is not null;
