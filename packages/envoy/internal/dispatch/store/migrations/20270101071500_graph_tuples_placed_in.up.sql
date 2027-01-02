-- pgmigrate:non-transactional
-- replaces: 20270101071500_graph_tuples_placed_in.up.sql sha256:06bb894f41f99da9380e51b248a54ff4788e6058c775cad4e164e80d28f6ee33
-- Serves refs.EdgesWithin, which GET /api/v2/references?to=<issue>&within=true sends: it finds the risks that a check
-- of the issue covers, and the lenses and constraints that stand in the issue, by the address of the issue, of its
-- documents and blocks, and of its asks, comments and messages.
-- Without it, that read passes over every such link of every issue.
-- A value (to_kind 'value') can be longer than an index entry, so the index leaves values out: an index that held one
-- would refuse the write of a long value.
-- The first text built the index with values in it. A database that ran it keeps that index, which serves the read too.
-- To change it there, run by hand, outside a transaction, `drop index concurrently graph_tuples_placed_in` and then the
-- statement below.
create index concurrently if not exists graph_tuples_placed_in on graph_tuples (to_kind, to_id collate "C", kind, from_kind, from_id, seq desc)
    where to_kind <> 'value' and (kind = 'prevented_by' or kind = 'part_of' and from_kind in ('lens', 'constraint'));
