-- pgmigrate:non-transactional
-- 20270102235000_graph_tuples_person_ties_in.up.sql
--
-- The ties that say what a person wrote and which sessions are theirs. A list for a reader from whom something is hidden
-- reads them by the hundred thousand (personNodeTies in api/graph), and so does the release pass of person_nodes. The read
-- keeps the newest tie of each near end, so the key ends in the near end and then `seq desc`, and `asserted` is included to
-- answer whether that tie stands without a visit to the table.
--
-- It replaces graph_tuples_person_nodes_in, which also held the link delivered_to. That index stays until this one is valid,
-- and then the store retires it (retired_indexes.go).
create index concurrently if not exists graph_tuples_person_ties_in on graph_tuples (to_kind, to_id, kind, from_kind, from_id, seq desc)
    include (asserted)
    where to_kind = 'person' and kind in ('alias_of', 'authored_by');
