-- pgmigrate:non-transactional
-- replaces: 20261110155257_embeddings_kind_project.up.sql sha256:526e0a99cc439ef18ec291a9668a4053a3ff5e6fa4cb2d80ef87888ed29044e9
-- replaces: 20261110155257_embeddings_kind_project.up.sql sha256:3413c970e123ec633158a084c2307aa785e73b29f96a3f03c97e1bcd32e580ee
-- replaces: 20261110155257_embeddings_kind_project.up.sql sha256:8777790a8f20902afb0522f69f00d76c7c1be36d0615f624a1531e5bc4ebdcfd
-- 20261110155257_embeddings_kind_project.up.sql — the index a project-scoped meaning arm reads,
-- built concurrently.
create index concurrently if not exists embeddings_kind_project
    on embeddings (kind, project_key)
    where kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part');
