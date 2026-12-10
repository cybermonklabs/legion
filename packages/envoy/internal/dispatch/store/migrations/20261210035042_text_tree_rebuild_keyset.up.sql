-- 20261210035042_text_tree_rebuild_keyset.up.sql — the key the display tree fill's pass has
-- reached, beside the time bound it already keeps (text_tree_rebuild, 20261105121325).
--
-- No table that holds a stored text has an index on its time (comments, messages, broadcasts,
-- asks, artifact_versions, artifact_reviews, check_results, components), so a batch picked by
-- time reads each of those tables whole, a cost that grows with the tables and not with the
-- batch. Each of them has its primary key, so the pass walks the kinds one after another, each by
-- keyset over that key (texttreefill's treeSources), a batch reading about as many index and heap
-- pages as it takes rows wherever it stands. A keyset needs the last key a batch stored, which a
-- timestamp cannot hold, so the row keeps it here:
--
--   kind         the kind of row the pass is walking (texttreefill's kind constants), or null for
--                a pass that has stored no batch by key yet, which starts at the first kind.
--   after_owner  the first part of the last key it stored of that kind: a component's project,
--                the one kind whose key is a pair; '' for every other kind and at the start of
--                the component kind, and null where no batch has moved the row yet.
--   after_id     the last key it stored of that kind, or its second part for a component; null
--                where no batch has moved the row yet, and '' where a batch ended as the kind
--                before ran out and moved the row to the start of this one. The fill reads null
--                and '' alike, as no key of the kind stored.
--
-- `through` keeps its meaning: every stored text written at or after it has its tree, so a pass
-- reads only the rows under it, whether it is the moment the pass began or a moment a pass of the
-- release before moved it down to.
--
-- The release before names its own columns of text_tree_rebuild in every statement it sends, so
-- it serves beside these, and a pass of it that moves `through` down only ever stores the rows it
-- passes, which a pass of this release then reads under the lower bound and skips. A rollback to
-- it leaves the columns, which it never reads.
--
-- Locks and pre-deploy census: the `alter table` adds nullable columns with no default, which
-- writes the catalog alone and reads and rewrites no row. It holds text_tree_rebuild, a table of
-- one row per display parser version, ACCESS EXCLUSIVE for that catalog write alone, and locks no
-- other table.
alter table text_tree_rebuild
  add column kind text,
  add column after_owner text,
  add column after_id text;
