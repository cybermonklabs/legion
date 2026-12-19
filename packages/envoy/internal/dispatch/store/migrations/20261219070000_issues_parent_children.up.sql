-- pgmigrate:non-transactional
-- 20261219070000_issues_parent_children.up.sql
--
-- Scratch prototype, not for merge: the children of an issue by their parent, holding the key and
-- the priority the /api/v2 issue list's tainted walks read of each child, so each step of those
-- walks reads this index alone where the visibility map holds the child's page all-visible.
create index concurrently if not exists issues_parent_children
    on issues (parent_key) include (key, priority) where parent_key is not null;
