-- Does each comment, question, follow, short answer and queued run still equal its facts in the graph?
-- It only reads. It gives names of columns and counts, never a value. No cast here can fail and quote a value.
-- "differ" must be 0 in every line. The lines that start with "count" only inform.
set local jit = off;
set local work_mem = '256MB';
set local max_parallel_workers_per_gather = 8;

with r as (
  select c.id, c.author, c.created_at, c.node_kind, c.anchor ->> 'artifact_id' as quoted_id, c.artifact_id,
    (select a.ref_key from public.artifacts a where a.id::text = lower(c.anchor ->> 'artifact_id')) as quoted,
    (select a.ref_key from public.artifacts a where a.id = c.artifact_id) as owner
  from public.comments c tablesample system (:percent) repeatable (10253)
), g as (
  select r.*, n.id as node, n.made_by, n.made_at, f.quoted as g_quoted, f.owner as g_owner
  from r left join public.graph_nodes n on n.kind = 'comment' and n.id = r.id::text
  cross join lateral (
    select string_agg(x.to_id, '|' order by x.to_id) filter (where x.kind = 'anchored_to') as quoted,
      string_agg(x.to_id, '|' order by x.to_id) filter (where x.kind = 'owned_by') as owner
    from (
      select distinct on (t.kind, t.to_id) t.kind, t.to_id, t.asserted
      from public.graph_tuples t
      where t.from_kind = 'comment' and t.from_id = r.id::text and t.kind in ('anchored_to', 'owned_by')
        and t.to_kind = 'artifact' and t.to_kind <> 'value' and t.kind <> 'delivered_to'
      order by t.kind, t.to_id, t.seq desc
    ) x where x.asserted
  ) f
), n as (
  select count(*) as rows,
    count(*) filter (where node is null) as no_node,
    count(*) filter (where node_kind is null) as no_mark,
    count(*) filter (where node is not null and author is distinct from made_by) as author,
    count(*) filter (where node is not null and created_at is distinct from made_at) as created_at,
    count(*) filter (where artifact_id is not null) as owned,
    count(*) filter (where owner is distinct from g_owner) as artifact_id,
    count(*) filter (where quoted_id is not null) as quoting,
    count(*) filter (where quoted is distinct from g_quoted) as anchor,
    count(*) filter (where quoted_id is not null and quoted is null) as anchor_gone
  from g
)
select v.item, v.what, v.of, v.differ from n cross join lateral (values
  ('comments', 'has no node', rows, no_node), ('comments', 'node_kind is empty', rows, no_mark),
  ('comments', 'author', rows, author), ('comments', 'created_at', rows, created_at),
  ('comments', 'artifact_id', owned, artifact_id), ('comments', 'anchor: document', quoting, anchor),
  ('comments', 'anchor: document has no row', quoting, anchor_gone)) v(item, what, of, differ);

with r as (
  select a.*,
    (select d.ref_key from public.artifacts d where d.id::text = coalesce(lower(a.anchor ->> 'artifact_id'), a.block_artifact_id::text)) as quoted,
    (select d.ref_key from public.artifacts d where d.id = a.artifact_id) as owner,
    (select d.ref_key from public.artifacts d where d.id = a.block_artifact_id) as block
  from public.asks a
), g as (
  select r.*, n.id as node, n.made_by, n.made_at, f.quoted as g_quoted, f.owner as g_owner, f.block as g_block,
    s.state as g_state, s.at as g_at, s.words as g_words, s.selected as g_selected, s.resolution as g_resolution, s.state_at as g_state_at, p.people as g_people
  from r left join public.graph_nodes n on n.kind = 'ask' and n.id = r.id::text
  cross join lateral (
    select string_agg(x.to_id, '|' order by x.to_id) filter (where x.kind = 'anchored_to') as quoted,
      string_agg(x.to_id, '|' order by x.to_id) filter (where x.kind = 'owned_by') as owner,
      string_agg(x.to_id, '|' order by x.to_id) filter (where x.kind = 'part_of') as block
    from (
      select distinct on (t.kind, t.to_id) t.kind, t.to_id, t.asserted
      from public.graph_tuples t
      where t.from_kind = 'ask' and t.from_id = r.id::text and t.kind in ('anchored_to', 'owned_by', 'part_of')
        and t.to_kind = 'artifact' and t.to_kind <> 'value' and t.kind <> 'delivered_to'
      order by t.kind, t.to_id, t.seq desc
    ) x where x.asserted
  ) f
  cross join lateral (
    select max(x.to_id) filter (where x.kind = 'answer_state') as state, max(x.to_id) filter (where x.kind = 'answered_at') as at,
      max(x.to_id) filter (where x.kind = 'answer') as words, max(x.to_id) filter (where x.kind = 'selected') as selected,
      max(x.to_id) filter (where x.kind = 'resolution') as resolution, max(x.at) filter (where x.kind = 'answer_state') as state_at
    from (
      select distinct on (t.kind) t.kind, t.to_id, t.at, t.asserted
      from public.graph_tuples t
      where t.from_kind = 'ask' and t.from_id = r.id::text and t.to_kind = 'value'
        and t.kind in ('answer_state', 'answered_at', 'answer', 'selected', 'resolution')
      order by t.kind, t.seq desc
    ) x where x.asserted
  ) s
  cross join lateral (
    select array_agg(x.to_id order by x.to_id) as people
    from (
      select distinct on (t.to_id) t.to_id, t.asserted
      from public.graph_tuples t
      where t.from_kind = 'ask' and t.from_id = r.id::text and t.kind = 'answered_by'
        and t.to_kind = 'person' and t.to_kind <> 'value' and t.kind <> 'delivered_to'
      order by t.to_id, t.seq desc
    ) x where x.asserted
  ) p
), j as (
  select g.*, answer is not null as answered, resolution is not null and resolution <> 'null' as resolved,
    case when pg_input_is_valid(g_selected, 'jsonb') then g_selected::jsonb end as g_selected_value,
    case when pg_input_is_valid(g_resolution, 'jsonb') then g_resolution::jsonb end as g_resolution_value,
    greatest((answer ->> 'at')::timestamptz, (resolution ->> 'at')::timestamptz) as closed_at
  from g
), n as (
  select count(*) as rows,
    count(*) filter (where node is null) as no_node,
    count(*) filter (where node_kind is null) as no_mark,
    count(*) filter (where node is not null and author is distinct from made_by) as author,
    count(*) filter (where node is not null and created_at is distinct from made_at) as created_at,
    count(*) filter (where artifact_id is not null) as owned,
    count(*) filter (where owner is distinct from g_owner) as artifact_id,
    count(*) filter (where block_artifact_id is not null) as in_block,
    count(*) filter (where block is distinct from g_block) as block_artifact_id,
    count(*) filter (where anchor ->> 'artifact_id' is not null or block_artifact_id is not null) as quoting,
    count(*) filter (where quoted is distinct from g_quoted) as anchor,
    count(*) filter (where state is distinct from coalesce(g_state, 'open')) as state,
    count(*) filter (where state <> 'open') as closed,
    count(*) filter (where state <> 'open' and (g_state_at is null or closed_at is null or g_state_at < closed_at - interval '1 millisecond')) as state_early,
    count(*) filter (where state <> 'open' and g_state_at > closed_at + interval '1 millisecond') as state_late,
    count(*) filter (where answered) as answers,
    count(*) filter (where answered and answer ->> 'at' is distinct from g_at) as answer_at,
    count(*) filter (where answered and array[public.user_threads_login(answer ->> 'user')] is distinct from g_people) as answer_user,
    count(*) filter (where answered and answer ->> 'text' is distinct from g_words) as answer_text,
    count(*) filter (where answered and coalesce(nullif(answer -> 'selected', 'null'), '[]')
      is distinct from case when g_selected is null then '[]'::jsonb else g_selected_value end) as answer_selected,
    count(*) filter (where answered and answer -> 'act' <> 'null') as with_act,
    count(*) filter (where not answered and (g_at is not null or g_words is not null or g_people is not null)) as answer_left,
    count(*) filter (where resolved) as resolutions,
    count(*) filter (where resolved and resolution is distinct from g_resolution_value) as resolution,
    count(*) filter (where not coalesce(resolved, false) and g_resolution is not null) as resolution_left
  from j
)
select v.item, v.what, v.of, v.differ from n cross join lateral (values
  ('questions', 'has no node', rows, no_node), ('questions', 'node_kind is empty', rows, no_mark),
  ('questions', 'author', rows, author), ('questions', 'created_at', rows, created_at),
  ('questions', 'artifact_id', owned, artifact_id), ('questions', 'block_artifact_id', in_block, block_artifact_id),
  ('questions', 'anchor: document', quoting, anchor), ('questions', 'state', rows, state),
  ('questions', 'closed: no time of the state, or an earlier one', closed, state_early), ('questions', 'closed: a later time of the state', closed, state_late),
  ('questions', 'answer: at, as text', answers, answer_at), ('questions', 'answer: user', answers, answer_user),
  ('questions', 'answer: text', answers, answer_text), ('questions', 'answer: selected', answers, answer_selected),
  ('questions', 'no answer in the row, one in the graph', rows - answers, answer_left),
  ('questions', 'resolution', resolutions, resolution),
  ('questions', 'no resolution in the row, one in the graph', rows - resolutions, resolution_left),
  ('count', 'answers with an act, which the graph can lack for an older answer', with_act, 0)) v(item, what, of, differ);

with g as (
  select a.id, f.to_id, f.at
  from public.asks a
  cross join lateral (
    select distinct on (t.to_id) t.to_id, t.at, t.asserted
    from public.graph_tuples t
    where t.from_kind = 'ask' and t.from_id = a.id::text and t.kind = 'followed_by'
      and t.to_kind = 'session' and t.to_kind <> 'value' and t.kind <> 'delivered_to'
    order by t.to_id, t.seq desc
  ) f where f.asserted
), n as (
  select count(*) filter (where r.ask_id is not null) as rows, count(*) filter (where g.id is null) as no_fact,
    count(*) filter (where r.ask_id is null) as no_row,
    count(*) filter (where g.id is not null and r.ask_id is not null and g.at is distinct from r.since) as since,
    count(*) filter (where r.ask_id is not null and r.node_kind is null) as no_mark
  from g full join public.ask_followers r on r.ask_id = g.id and r.session_id = g.to_id
)
select v.item, v.what, v.of, v.differ from n cross join lateral (values
  ('follows', 'has no fact', rows, no_fact), ('follows', 'fact without its row', rows, no_row),
  ('follows', 'since', rows, since), ('follows', 'node_kind is empty', rows, no_mark)) v(item, what, of, differ);

with a as (
  select count(*) as rows, count(*) filter (where n.id is null) as no_node,
    count(*) filter (where n.id is not null and n.made_by is distinct from r.author) as author,
    count(*) filter (where n.id is not null and n.made_at is distinct from r.created_at) as created_at,
    count(*) filter (where n.id is not null and coalesce(n.project_key, '') is distinct from r.project) as project
  from public.going_requests r left join public.graph_nodes n on n.kind = 'interaction' and n.id = r.id::text
), q as (
  select count(*) as rows, count(*) filter (where n.id is null) as no_node,
    count(*) filter (where n.id is not null and n.made_by ->> 'id' is distinct from r.author_login) as author,
    count(*) filter (where n.id is not null and n.made_at is distinct from r.created_at) as created_at,
    count(*) filter (where n.id is not null and n.attributes ->> 'conversation' is distinct from coalesce(r.conversation_id, r.id)::text) as conversation
  from public.going_runs r left join public.graph_nodes n on n.kind = 'interaction' and n.id = r.id::text
)
select v.item, v.what, v.of, v.differ from a cross join q cross join lateral (values
  ('short answers', 'has no node', a.rows, a.no_node), ('short answers', 'author', a.rows, a.author),
  ('short answers', 'created_at', a.rows, a.created_at), ('short answers', 'project', a.rows, a.project),
  ('queued runs', 'has no node', q.rows, q.no_node), ('queued runs', 'author_login', q.rows, q.author),
  ('queued runs', 'created_at', q.rows, q.created_at), ('queued runs', 'conversation_id', q.rows, q.conversation)) v(item, what, of, differ);

select 'documents' as item, 'address over 512 bytes' as what, count(*) as of, count(*) filter (where octet_length(ref_key) > 512) as differ from public.artifacts
union all
select 'follows', 'session id over 1,024 bytes', count(*), count(*) filter (where octet_length(session_id) > 1024) from public.ask_followers
union all
select 'questions', 'author id over 1,024 bytes', count(*), count(*) filter (where octet_length(author ->> 'id') > 1024) from public.asks;
