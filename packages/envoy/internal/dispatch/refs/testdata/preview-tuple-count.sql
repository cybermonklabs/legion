-- How many tuples graph_edges' tuple arm sorts for the issue whose key psql binds as :'key'
-- (`psql -v key=<KEY> -f` this file): the tuples into the issue that the arm's sub-select keeps
-- before its `distinct on` sorts them, its filter as the newest restatement of the view states it
-- (store/migrations/20261218043224_graph_edges_block_ref_probe_by_source.up.sql). It reads graph_tuples
-- through graph_tuples_as_of_in by the issue, as the view's read of one issue does, and writes
-- nothing. refs.TestThePreviewTupleCountIsTheTuplesTheEdgeReadSorts holds it to the rows that
-- read's plan sorts.
select count(*) from graph_tuples tuple
where tuple.to_kind = 'issue' and tuple.to_id = :'key'
  and tuple.to_kind <> 'value'
  and ((not (tuple.from_kind = 'block' and tuple.from_id like 'lens/%')
        and (tuple.kind in ('changed_by_run', 'has_kind', 'triggered_by', 'constrained_by', 'prevented_by')
             or (tuple.kind in ('part_of', 'authored_by')
                 and tuple.from_kind in ('interaction', 'lens', 'risk', 'constraint'))))
       or (tuple.from_kind = 'block' and tuple.kind = 'in_document')
       or (tuple.from_kind = 'block' and tuple.kind <> 'part_of')
       or (tuple.from_kind = 'comment' and tuple.kind in ('anchored_to', 'owned_by'))
       or (tuple.from_kind = 'ask' and tuple.kind in ('anchored_to', 'owned_by'))
       or (tuple.from_kind = 'ask' and tuple.kind = 'followed_by')
       or (tuple.from_kind = 'ask' and tuple.kind = 'shaped'));
