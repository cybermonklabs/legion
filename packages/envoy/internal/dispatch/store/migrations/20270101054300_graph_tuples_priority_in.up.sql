-- pgmigrate:non-transactional
-- 20270101054300_graph_tuples_priority_in.up.sql
--
-- The links that reach a priority: which issues advance it. graph_tuples_current_in, which answers
-- the same question for other kinds, holds no link to a priority, and graph_tuples_as_of_in has them
-- in the order of their time, so a read through it visits every old link of the priority too.
--
-- The index is small beside its table, whose links to a priority are a few thousand of a hundred
-- million rows. A deployment can build it concurrently before the deploy that applies this migration.
-- Where none did, the background job builds it once a process serves, and no read needs it until the
-- priorities are read from here. A changed definition gets an index of a new name, since `if not
-- exists` keeps this one as it is.
create index concurrently if not exists graph_tuples_priority_in on graph_tuples (to_kind, to_id, kind, from_kind, from_id, seq desc)
    where to_kind = 'priority';
