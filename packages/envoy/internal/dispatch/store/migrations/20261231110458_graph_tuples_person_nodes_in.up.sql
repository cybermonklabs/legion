-- pgmigrate:non-transactional
-- 20261231110458_graph_tuples_person_nodes_in.up.sql
--
-- The ties a person's list of nodes reads by the hundred thousand (api/core's personNodeTies): each
-- delivery to a session, each node that a person wrote, and each tie of a session to its person. The
-- read keeps the newest tie of each near end, so the key ends in the near end and then `seq desc`,
-- and `asserted` is included to answer whether that tie stands without a visit to the table. The same
-- order lets the read step from one session of the person to the next, past the equal ties that each
-- write of a session adds.
--
-- graph_tuples_as_of_in finds the same ties in the order of their time and holds neither the near
-- end nor `asserted`, so a read through it visits the table once for each tie. The predicate holds the
-- read's own tests of kinds: a tie of any other kind has no row here.
--
-- A deployment can build this index concurrently before the deploy that applies this migration. Where
-- none did, the background job builds it once a process serves. Until then the list is slower, and a
-- person with thousands of sessions gets no answer, since each step reads all of that person's ties.
-- A changed definition gets an index of a new name, since `if not exists` keeps this one as it is.
create index concurrently if not exists graph_tuples_person_nodes_in on graph_tuples (to_kind, to_id, kind, from_kind, from_id, seq desc)
    include (asserted)
    where (to_kind = 'session' and kind = 'delivered_to')
       or (to_kind = 'person' and kind in ('alias_of', 'authored_by'));
