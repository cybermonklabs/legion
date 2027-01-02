-- 20270102062302_graph_tuples_old_agreements.up.sql: the links and the values that said who agreed with a decision go.
--
-- The links kept_by and the values kept_text_sum of a decision repeated its newest agreement for the release before
-- legion-envoy-v102.7.0. 20270102062300_agreements_old_places_cut took away the triggers that wrote them, and agreements has each
-- agreement.
--
-- The links are found through the nodes of the persons. The values are found through the nodes of the decisions, one that is
-- gone included, and through the blocks of the links, because a block can have another type now. It finds all rows before it
-- deletes the first, so it holds no row while it searches.
delete from public.graph_tuples where seq = any(array(
  with links as materialized (
    select link.seq, link.from_id
    from public.graph_nodes person
    cross join lateral (
      select seq, from_id from public.graph_tuples where to_kind = 'person' and to_id = person.id and kind = 'kept_by'
    ) link
    where person.kind = 'person'
  ), blocks as materialized (
    select id from public.graph_nodes where kind = 'block' and supertag = 'decision'
    union
    select from_id from links
  )
  select seq from links
  union all
  select value.seq
  from blocks
  cross join lateral (
    select seq from public.graph_tuples where from_kind = 'block' and from_id = blocks.id and kind = 'kept_text_sum' and to_kind = 'value'
  ) value
));
