-- 20270101000000_items_facts_corrected.up.sql - no fact names a comment, a question or a message in another
-- spelling than its row, and each comment has its node.
--
-- pgmigrate:statement-timeout 3h
--
-- The guards of 20270101000100 refuse a row that differs from the graph. So this file corrects the spelling
-- of a fact that a server of the release before can leave wrong, and it stops at what it cannot correct:
-- - a message that its background copy has not made a comment yet. moved_posts_copy records that copy,
--   and a database without the table has no such copy.
-- - a comment without a node, which its background work writes.
-- - a node of a comment, a question or a message in another spelling. The row names its node by a foreign
--   key, so a new spelling of the node alone would be refused.
-- - a follow of a question whose id is no uuid, because no row can have that id.
-- It also stops at an address that is too long for a fact, and gives its length alone, because the
-- address of a document is a path.
--
-- The mentions of a text keep the spelling of that text, so each statement here names the kinds of fact
-- that it reads.
--
-- It looks at every comment and every question, which can outlast the limit of a statement. It locks only the
-- facts that it corrects, and corrects them last, so that no save waits for a lock while it reads.
do $$
declare
  copied boolean := true;
  without_node bigint;
  misspelled bigint;
  of_no_question bigint;
  first_ids text;
  misspelled_from bigint[];
  misspelled_to bigint[];
  too_long text;
begin
  if to_regclass('public.moved_posts_copy') is not null then
    execute 'select exists (select from public.moved_posts_copy where done)' into copied;
  end if;
  if not copied then
    raise exception 'items_follow_graph: the copy of the messages has not ended. Run the release before this one until it has'
      using errcode = 'object_not_in_prerequisite_state';
  end if;

  select count(*), array_to_string((array_agg(node.kind || ' ' || node.id order by node.kind, node.id))[:20], ', ') into misspelled, first_ids
  from public.graph_nodes node
  where node.kind in ('ask', 'comment', 'message')
    and node.id <> case when pg_input_is_valid(node.id, 'uuid') then node.id::uuid::text else node.id end;
  if misspelled > 0 then
    raise exception 'items_follow_graph: nodes in another spelling than their rows: %, the first by kind and id: %', misspelled, first_ids
      using errcode = 'check_violation';
  end if;

  select count(distinct fact.from_id), array_to_string((array_agg(distinct fact.from_id order by fact.from_id))[:20], ', ') into of_no_question, first_ids
  from public.graph_tuples fact
  where fact.from_kind = 'ask' and fact.kind = 'followed_by' and not pg_input_is_valid(fact.from_id, 'uuid');
  if of_no_question > 0 then
    raise exception 'items_follow_graph: followed questions whose id is no uuid: %, the first by id: %', of_no_question, first_ids
      using errcode = 'check_violation';
  end if;

  select array_agg(fact.seq) into misspelled_from
  from public.graph_tuples fact
  where fact.from_kind in ('ask', 'comment', 'message') and fact.kind in ('followed_by', 'part_of') and fact.to_kind <> 'value'
    and fact.from_id <> case when pg_input_is_valid(fact.from_id, 'uuid') then fact.from_id::uuid::text else fact.from_id end;
  select array_agg(fact.seq) into misspelled_to
  from public.graph_tuples fact
  where fact.to_kind in ('ask', 'comment', 'message') and fact.kind = 'part_of'
    and fact.to_id <> case when pg_input_is_valid(fact.to_id, 'uuid') then fact.to_id::uuid::text else fact.to_id end;

  select count(*), array_to_string((array_agg(c.id order by c.id))[:20], ', ') into without_node, first_ids from public.comments c
  where not exists (select from public.graph_nodes node where node.kind = 'comment' and node.id = c.id::text);
  if without_node > 0 then
    raise exception 'items_follow_graph: comments without a node: %, the first by id: %. Run the release before this one until it has written them', without_node, first_ids
      using errcode = 'object_not_in_prerequisite_state';
  end if;

  select string_agg(line, '; ' order by line) into too_long from (
    select 'document ' || id || ' has an address of ' || octet_length(ref_key) || ' bytes' as line
    from public.artifacts where octet_length(ref_key) > 512
    union all
    select 'comment ' || id || ' has an author whose session id has ' || octet_length(author ->> 'id') || ' bytes'
    from public.comments where author ->> 'kind' = 'session' and octet_length(author ->> 'id') > 1024
    union all
    select 'question ' || id || ' has an author whose session id has ' || octet_length(author ->> 'id') || ' bytes'
    from public.asks where author ->> 'kind' = 'session' and octet_length(author ->> 'id') > 1024
    union all
    select 'question ' || ask_id || ' has a follower whose session id has ' || octet_length(session_id) || ' bytes'
    from public.ask_followers where octet_length(session_id) > 1024
  ) long;
  if too_long is not null then
    raise exception 'items_follow_graph: %', too_long using errcode = 'check_violation';
  end if;

  update public.graph_tuples set from_id = from_id::uuid::text where seq = any (misspelled_from);
  update public.graph_tuples set to_id = to_id::uuid::text where seq = any (misspelled_to);
end
$$;
