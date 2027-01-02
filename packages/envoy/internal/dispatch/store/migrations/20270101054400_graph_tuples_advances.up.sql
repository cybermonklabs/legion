-- pgmigrate:non-transactional
-- 20270101054400_graph_tuples_advances.up.sql
--
-- Each link `advances` from an issue to a priority, in the order of the issues. The board and the
-- issue list read them for all issues at once. No other index finds a kind of link without the item
-- that it starts at, so such a read would walk every link of every issue.
--
-- A deployment can build it concurrently before the deploy that applies this migration. Where none
-- did, the background job builds it once a process serves, and no read needs it until the priorities
-- are read from here. A changed definition gets an index of a new name, since `if not exists` keeps
-- this one as it is.
create index concurrently if not exists graph_tuples_advances on graph_tuples (from_kind, kind, to_kind, from_id, to_id, seq desc)
    where kind = 'advances' and to_kind = 'priority';
