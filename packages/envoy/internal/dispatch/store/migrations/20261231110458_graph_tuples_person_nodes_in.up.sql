-- pgmigrate:non-transactional
-- 20261231110458_graph_tuples_person_nodes_in.up.sql
--
-- The ties a person's list of nodes reads by the hundred thousand (api/core's personNodeTies): each
-- delivery to a session and each node that a person wrote. The read keeps the newest tie of each
-- node, so the key ends in the near end and then `seq desc`, and `asserted` is included to answer
-- whether that tie stands without a visit to the table.
--
-- graph_tuples_as_of_in finds the same ties in the order of their time and holds neither the near
-- end nor `asserted`, so a read through it visits the table once for each tie. The two alternatives
-- are the read's own tests of kinds: a tie of any other kind has no row here.
--
-- The index is built concurrently before the deploy that applies this migration, by one builder at a
-- time, and that deploy starts only when it is valid. Where no one built it, the background job does,
-- and until then the list reads the table. A changed definition gets an index of a new name, since
-- `if not exists` keeps this one as it is.
create index concurrently if not exists graph_tuples_person_nodes_in on graph_tuples (to_kind, to_id, kind, from_kind, from_id, seq desc)
    include (asserted)
    where (to_kind = 'session' and kind = 'delivered_to')
       or (to_kind = 'person' and kind = 'authored_by');
