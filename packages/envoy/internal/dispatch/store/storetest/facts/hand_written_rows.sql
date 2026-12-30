-- Gives each comment, question and follower that a statement inserts by hand its node and its facts,
-- as the server writes them: graphstore.CommentFacts, graphstore.AskFacts, asks.AnswerFacts and
-- asks.FollowedBy. It is for a database of tests or of a seed, never for a served one, and never for
-- a test of what the server or a migration writes.
--
-- A statement that names node_kind says itself which node its row has, and each insert of the server
-- does. Its rows stay as they are, so a server that forgets a node is not hidden.
--
-- The facts name no event (source_event 0), and the links in a row's words are not among them.

create schema by_hand;
grant usage on schema by_hand to public;

create function by_hand.time_of(value text) returns text language sql stable as $$
  select regexp_replace(regexp_replace(
    case when value ~ '^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?Z$' then value
      else coalesce(to_char(value::timestamptz at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'), '0001-01-01T00:00:00Z') end,
    '(\.\d*?)0+Z$', '\1Z'), '\.Z$', 'Z')
$$;

-- The bytes of Go's encoding/json for an actor, an act, a resolution or a list of words.
create function by_hand.text_of(value jsonb) returns text language plpgsql stable as $$
begin
  return case jsonb_typeof(value)
    when 'object' then (
      select '{' || coalesce(string_agg(by_hand.text_of(to_jsonb(member.key)) || ':'
        || case when member.key = 'at' then by_hand.text_of(to_jsonb(by_hand.time_of(member.value #>> '{}'))) else by_hand.text_of(member.value) end, ','
        order by array_position(array['kind', 'reason', 'dispatch_words', 'actor', 'id', 'origin', 'host', 'machine', 'cwd', 'tmux', 'pane',
          'session_title', 'owner', 'service', 'project', 'act', 'session', 'session_proven', 'token_id', 'token_name', 'scopes', 'agent',
          'run', 'proven', 'at'], member.key)), '') || '}'
      from jsonb_each(value) member where member.value not in ('null', 'false'))
    when 'array' then (
      select '[' || coalesce(string_agg(by_hand.text_of(item.value), ',' order by item.ordinality), '') || ']'
      from jsonb_array_elements(value) with ordinality item)
    when 'string' then replace(replace(replace(replace(replace(value::text,
      '&', '\u0026'), '<', '\u003c'), '>', '\u003e'), U&'\2028', '\u2028'), U&'\2029', '\u2029')
    else value::text end;
end $$;

create function by_hand.write_node(p_kind text, p_id text, p_at timestamptz, p_who jsonb, p_project text default null, p_parties text[] default null)
returns void language sql as $$
  with made as (
    insert into public.graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key, parties)
    values (p_kind, p_id, p_kind, 'project', 'live', p_at, p_who, 0, p_project, p_parties)
    on conflict (kind, id) do nothing
    returning *)
  insert into public.graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
  select made.kind, made.id, base.kind, 'value', base.value, made.made_at, made.made_by, 0
  from made cross join lateral (values
    (1, 'visibility', made.visibility), (2, 'state', made.state), (3, 'project', made.project_key),
    (4, 'parties', array_to_string(made.parties, ' '))) base (place, kind, value)
  where base.value is not null
  order by base.place
$$;

create function by_hand.write_fact(p_from_kind text, p_from_id text, p_kind text, p_to_kind text, p_to_id text, p_at timestamptz, p_who jsonb, p_asserted boolean default true)
returns void language sql as $$
  insert into public.graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
  values (p_from_kind, p_from_id, p_kind, p_to_kind, p_to_id, p_at, p_who, 0, p_asserted)
$$;

create function by_hand.write_author(p_kind text, p_id text, p_at timestamptz, p_author jsonb) returns void language plpgsql as $$
declare
  act jsonb := p_author -> 'act';
  owner text := public.user_threads_login(p_author ->> 'owner');
  author_kind text;
  author_id text;
begin
  case
    when p_author ->> 'kind' = 'user' and p_author ->> 'id' <> '' then author_kind := 'person'; author_id := public.user_threads_login(p_author ->> 'id');
    when p_author ->> 'kind' = 'session' and p_author ->> 'id' <> '' then author_kind := 'session'; author_id := p_author ->> 'id';
    when p_author ->> 'owner' <> '' then author_kind := 'person'; author_id := owner;
    else return;
  end case;
  if octet_length(author_id) > 1024 then return; end if;
  perform by_hand.write_node(author_kind, author_id, p_at, p_author);
  perform by_hand.write_fact(p_kind, p_id, 'authored_by', author_kind, author_id, p_at, p_author);
  if author_kind = 'session' then
    if owner <> '' and (act ->> 'session' = author_id
      or (p_author ->> 'proven')::boolean and (act ->> 'session_proven')::boolean and act ->> 'session' is distinct from author_id) then
      perform by_hand.write_node('person', owner, p_at, p_author);
      perform by_hand.write_fact('session', author_id, 'alias_of', 'person', owner, p_at, p_author);
    end if;
    return;
  end if;
  if act ->> 'session' <> '' and coalesce(act ->> 'token_id', '') = '' and octet_length(act ->> 'session') <= 1024 then
    perform by_hand.write_fact('session', act ->> 'session', 'alias_of', 'person', author_id, p_at, p_author);
  end if;
  if p_author ->> 'id' <> '' and p_author ->> 'id' <> author_id then
    perform by_hand.write_fact('person', author_id, 'recorded_as', 'value', p_author ->> 'id', p_at, p_author);
  end if;
end $$;

-- The documents of a row, by the relation that names each. A question in a block that quotes nothing
-- else quotes the block's document.
create function by_hand.documents_of(p_anchor jsonb, p_owner uuid, p_block uuid) returns table (relation text, address text) language sql stable as $$
  select named.relation, document.ref_key
  from (values
    ('anchored_to', coalesce(case when pg_input_is_valid(p_anchor ->> 'artifact_id', 'uuid') then (p_anchor ->> 'artifact_id')::uuid end, p_block)),
    ('owned_by', p_owner), ('part_of', p_block)) named (relation, id)
  join public.artifacts document on document.id = named.id
$$;

create function by_hand.owner_of(p_issue text, p_owner uuid, p_block uuid) returns table (project text, members text[]) language sql stable as $$
  select nullif(named.project, ''), case when coalesce(named.project, '') = '' and named.session <> '' then array['session:' || named.session] end
  from (select coalesce((select issue.project_key from public.issues issue where issue.key = p_issue), document.project_key) as project, document.session_id as session
    from (values (coalesce(p_block, p_owner))) one (id) left join public.artifacts document on document.id = one.id) named
$$;

create function by_hand.answer_of(p_state text, p_answer jsonb, p_resolution jsonb) returns table (kind text, to_kind text, to_id text) language sql stable as $$
  select fact.kind, fact.to_kind, fact.to_id
  from (select nullif(public.user_threads_login(p_answer ->> 'user'), '') as login) answerer
  cross join lateral (values
    ('answered_by', 'person', answerer.login),
    ('decided_by', 'person', answerer.login),
    ('answer_state', 'value', p_state),
    ('answer', 'value', p_answer ->> 'text'),
    ('selected', 'value', case when p_answer is not null then by_hand.text_of(coalesce(nullif(p_answer -> 'selected', 'null'), '[]')) end),
    ('answered_at', 'value', case when p_answer is not null then by_hand.time_of(p_answer ->> 'at') end),
    ('answer_act', 'value', by_hand.text_of(nullif(p_answer -> 'act', 'null'))),
    ('resolution', 'value', by_hand.text_of('{"kind":"","reason":"","actor":{"kind":"","id":""},"at":"0001-01-01T00:00:00Z"}' || p_resolution))) fact (kind, to_kind, to_id)
  where fact.to_id is not null and (fact.to_kind = 'value' or octet_length(fact.to_id) <= 1024)
$$;

create function by_hand.held_of(p_kind text, p_id text, p_relations text[]) returns table (kind text, to_kind text, to_id text) language sql stable as $$
  select newest.kind, newest.to_kind, newest.to_id from (
    select distinct on (fact.kind, fact.to_kind, case when fact.to_kind = 'value' then '' else fact.to_id end) fact.kind, fact.to_kind, fact.to_id, fact.asserted
    from public.graph_tuples fact
    where fact.from_kind = p_kind and fact.from_id = p_id and fact.kind = any (p_relations)
    order by fact.kind, fact.to_kind, case when fact.to_kind = 'value' then '' else fact.to_id end, fact.seq desc) newest
  where newest.asserted
$$;

create function by_hand.write_answer(p_ask text, p_state text, p_answer jsonb, p_resolution jsonb) returns void language plpgsql as $$
declare
  who jsonb := case p_state
    when 'answered' then jsonb_strip_nulls(jsonb_build_object('kind', 'user', 'id', p_answer ->> 'user', 'act', p_answer -> 'act'))
    when 'resolved' then coalesce(p_resolution -> 'actor', '{"kind":"","id":""}') 
    else (select node.made_by from public.graph_nodes node where node.kind = 'ask' and node.id = p_ask) end;
  ended_at timestamptz := coalesce(case p_state when 'answered' then p_answer ->> 'at' when 'resolved' then p_resolution ->> 'at' end::timestamptz, clock_timestamp());
begin
  insert into public.graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
  select 'ask', p_ask, held.kind, held.to_kind, held.to_id, ended_at, who, 0, false
  from by_hand.held_of('ask', p_ask, array['answered_by', 'decided_by', 'answer', 'selected', 'answered_at', 'answer_act', 'resolution']) held
  where not exists (select from by_hand.answer_of(p_state, p_answer, p_resolution) given
    where given.kind = held.kind and (held.to_kind = 'value' or given.to_id = held.to_id));
  perform by_hand.write_node(given.to_kind, given.to_id, ended_at, who) from by_hand.answer_of(p_state, p_answer, p_resolution) given where given.kind = 'answered_by';
  perform by_hand.write_fact('ask', p_ask, given.kind, given.to_kind, given.to_id, ended_at, who) from by_hand.answer_of(p_state, p_answer, p_resolution) given;
end $$;

create function by_hand.give_facts() returns trigger language plpgsql as $$
declare
  item text := case tg_table_name when 'comments' then 'comment' else 'ask' end;
  block uuid;
  owned record;
  asker jsonb;
begin
  if current_query() ~* '\mnode_kind\M' then return new; end if;
  if tg_table_name = 'ask_followers' then
    select node.made_by into asker from public.graph_nodes node where node.kind = 'ask' and node.id = new.ask_id::text;
    if not found or octet_length(new.session_id) > 1024
      or exists (select from public.ask_followers held where held.ask_id = new.ask_id and held.session_id = new.session_id) then
      return new;
    end if;
    if asker ->> 'kind' is distinct from 'session' or asker ->> 'id' is distinct from new.session_id then
      asker := jsonb_build_object('kind', 'session', 'id', new.session_id);
    end if;
    perform by_hand.write_node('session', new.session_id, new.since, asker);
    perform by_hand.write_fact('ask', new.ask_id::text, 'followed_by', 'session', new.session_id, new.since, asker);
    new.node_kind := 'ask';
    new.node_address := new.ask_id::text;
    return new;
  end if;
  if exists (select from public.graph_nodes node where node.kind = item and node.id = new.id::text) then return new; end if;
  if item = 'ask' then block := new.block_artifact_id; end if;
  if exists (select from by_hand.documents_of(new.anchor, new.artifact_id, block) document where octet_length(document.address) > 1024) then return new; end if;
  select * into owned from by_hand.owner_of(new.issue_key, new.artifact_id, block);
  perform by_hand.write_node(item, new.id::text, new.created_at, new.author, owned.project, owned.members);
  perform by_hand.write_fact(item, new.id::text, document.relation, 'artifact', document.address, new.created_at, new.author)
  from by_hand.documents_of(new.anchor, new.artifact_id, block) document;
  perform by_hand.write_author(item, new.id::text, new.created_at, new.author);
  if item = 'ask' then
    if new.state <> 'open' then
      perform by_hand.write_answer(new.id::text, new.state, new.answer, new.resolution);
    end if;
  end if;
  new.node_kind := item;
  new.node_address := new.id::text;
  return new;
end $$;

create trigger hand_written_facts before insert on public.comments for each row when (new.node_kind is null) execute function by_hand.give_facts();
create trigger hand_written_facts before insert on public.asks for each row when (new.node_kind is null) execute function by_hand.give_facts();
create trigger hand_written_facts before insert on public.ask_followers for each row when (new.node_kind is null) execute function by_hand.give_facts();

-- What a test or a seed calls to change a row that has its facts. Each writes the facts and the row.
create function by_hand.settle(p_ask uuid, p_state text, p_answer jsonb default null, p_resolution jsonb default null) returns void language plpgsql as $$
begin
  update public.asks set state = p_state, answer = p_answer, resolution = p_resolution where id = p_ask;
  if not found then raise exception 'there is no question %', p_ask; end if;
  perform by_hand.write_answer(p_ask::text, p_state, p_answer, p_resolution);
end $$;

create function by_hand.set_author(p_kind text, p_id uuid, p_author jsonb) returns void language plpgsql as $$
declare
  made record;
begin
  select node.made_by, node.made_at into made from public.graph_nodes node where node.kind = p_kind and node.id = p_id::text;
  if not found then raise exception 'there is no node of the % %', p_kind, p_id; end if;
  update public.graph_nodes node set made_by = p_author where node.kind = p_kind and node.id = p_id::text;
  update public.graph_tuples fact set who = p_author
    where fact.from_kind = p_kind and fact.from_id = p_id::text and fact.who = made.made_by and fact.at = made.made_at;
  delete from public.graph_tuples fact where fact.from_kind = p_kind and fact.from_id = p_id::text and fact.kind = 'authored_by';
  perform by_hand.write_author(p_kind, p_id::text, made.made_at, p_author);
  if p_kind = 'comment' then update public.comments set author = p_author where id = p_id;
  else update public.asks set author = p_author where id = p_id; end if;
end $$;

create function by_hand.follow(p_ask uuid, p_session text, p_since timestamptz default now()) returns void language sql as $$
  insert into public.ask_followers (ask_id, session_id, since) values (p_ask, p_session, p_since) on conflict (ask_id, session_id) do nothing
$$;

create function by_hand.unfollow(p_ask uuid, p_session text) returns void language plpgsql as $$
begin
  delete from public.ask_followers where ask_id = p_ask and session_id = p_session;
  perform by_hand.write_fact('ask', p_ask::text, held.kind, held.to_kind, held.to_id, clock_timestamp(), jsonb_build_object('kind', 'session', 'id', p_session), false)
  from by_hand.held_of('ask', p_ask::text, array['followed_by']) held where held.to_id = p_session;
end $$;

-- Makes the graph say of each comment and question what its row says of the author, the time, the
-- documents and the project, as if the server had written the row so.
create function by_hand.follow_rows() returns void language plpgsql as $$
declare
  held record;
begin
  for held in
    select item.*, node.made_by, node.made_at, node.project_key as node_project, node.parties, owned.project, owned.members,
      array(select row(document.relation, document.address)::text from by_hand.documents_of(item.anchor, item.artifact_id, item.block) document order by 1)
        is distinct from array(select row(fact.kind, fact.to_id)::text from by_hand.held_of(item.kind, item.id, array['anchored_to', 'owned_by', 'part_of']) fact
          where fact.to_kind = 'artifact' order by 1) as moved
    from (select 'comment' as kind, id::text as id, author, created_at, anchor, artifact_id, null::uuid as block, issue_key from public.comments where node_kind is not null
      union all select 'ask', id::text, author, created_at, anchor, artifact_id, block_artifact_id, issue_key from public.asks where node_kind is not null) item
    join public.graph_nodes node on node.kind = item.kind and node.id = item.id
    cross join lateral by_hand.owner_of(item.issue_key, item.artifact_id, item.block) owned
  loop
    if held.made_by <> held.author then perform by_hand.set_author(held.kind, held.id::uuid, held.author); end if;
    if held.made_at <> held.created_at then
      update public.graph_nodes node set made_at = held.created_at where node.kind = held.kind and node.id = held.id;
      update public.graph_tuples fact set at = held.created_at where fact.from_kind = held.kind and fact.from_id = held.id and fact.at = held.made_at;
    end if;
    if held.moved then
      delete from public.graph_tuples where from_kind = held.kind and from_id = held.id and to_kind = 'artifact' and graph_tuples.kind in ('anchored_to', 'owned_by', 'part_of');
      perform by_hand.write_fact(held.kind, held.id, document.relation, 'artifact', document.address, held.created_at, held.author)
      from by_hand.documents_of(held.anchor, held.artifact_id, held.block) document;
    end if;
    if (held.node_project, held.parties) is distinct from (held.project, held.members) then
      update public.graph_nodes set project_key = held.project, parties = held.members where graph_nodes.kind = held.kind and graph_nodes.id = held.id;
      delete from public.graph_tuples where from_kind = held.kind and from_id = held.id and to_kind = 'value' and graph_tuples.kind in ('project', 'parties');
      perform by_hand.write_fact(held.kind, held.id, scope.kind, 'value', scope.value, held.created_at, held.author)
      from (values ('project', held.project), ('parties', array_to_string(held.members, ' '))) scope (kind, value) where scope.value is not null;
    end if;
  end loop;
end $$;

-- For a test that needs a row without its facts, or one that differs from them: in its database, no
-- trigger gives a row its facts and no guard refuses it.
create function by_hand.let_rows_differ() returns void language plpgsql as $$
declare
  held record;
begin
  for held in select tgname, tgrelid::regclass as relation from pg_trigger
    where tgname in ('hand_written_facts', 'item_guard_insert', 'item_guard_update', 'item_guard_delete')
      and tgrelid in ('public.asks'::regclass, 'public.comments'::regclass, 'public.ask_followers'::regclass, 'public.graph_nodes'::regclass, 'public.graph_tuples'::regclass)
  loop
    execute format('drop trigger %I on %s', held.tgname, held.relation);
  end loop;
end $$;
