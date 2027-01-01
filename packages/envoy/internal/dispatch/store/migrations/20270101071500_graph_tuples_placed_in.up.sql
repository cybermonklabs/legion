-- pgmigrate:non-transactional
-- Serves refs.EdgesWithin, which GET /api/v2/references?to=<issue>&within=true sends: it finds the risks that a check
-- of the issue covers, and the lenses and constraints that stand in the issue, by the address of the issue, of its
-- documents and blocks, and of its asks, comments and messages.
-- Without it, that read passes over every such link of every issue.
create index concurrently if not exists graph_tuples_placed_in on graph_tuples (to_kind, to_id collate "C", kind, from_kind, from_id, seq desc)
    where kind = 'prevented_by' or kind = 'part_of' and from_kind in ('lens', 'constraint');
