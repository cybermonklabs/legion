insert into projects (key, name, default_assignee) values ('PP', 'PP', 'alice');
insert into issues (key, project_key, number, title, created_by, rank) select 'PP-' || n, 'PP', n, 't', '{"kind":"user","id":"alice"}', 'U' || n from generate_series(1, 2) n;
insert into artifacts (id, issue_key, project_key, name, slug, kind, is_primary, created_by)
select ('00000000-0000-0000-0000-00000000000' || n)::uuid, 'PP-' || n, 'PP', 'spec', 'spec', 'doc', true, '{"kind":"user","id":"alice"}' from generate_series(1, 2) n;
insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
select 'block', a.ref_key || '#d' || b, 'decision', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0 from artifacts a, generate_series(1, 9) b;

create table wanted (login text, artifact_id uuid, block_id text, text_sha256 text, agent text, primary key (login, artifact_id, block_id, text_sha256));

create function actor_of(person text, agent text) returns jsonb language sql as $$
  select jsonb_build_object('kind', 'user', 'id', person) || case when agent is null then '{}'
    else jsonb_build_object('act', jsonb_build_object(case when agent like 'token%' then 'token_id' else 'session' end, agent)) end $$;

create function want_agreement(person text, document uuid, block text, words text, agent text) returns void language sql as $$
  insert into wanted values (person, document, block, words, agent)
  on conflict (login, artifact_id, block_id, text_sha256) do update set agent = case when wanted.agent is null then null else excluded.agent end $$;

create function older_agrees(issue int, block text, person text, words text, agent text, version int default 1) returns void language plpgsql as $$
declare
  document artifacts;
  address text;
  moment timestamptz;
  event bigint;
begin
  perform from issues where key = 'PP-' || issue for no key update;
  moment := clock_timestamp();
  select * into document from artifacts where issue_key = 'PP-' || issue;
  address := document.ref_key || '#' || block;
  if block like 'd%' then
    insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
    values ('person', person, 'person', 'project', 'live', moment, actor_of(person, agent), 0) on conflict (kind, id) do nothing;
  end if;
  insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by, kept_at) values (document.id, block, words, version, person, moment)
  on conflict (artifact_id, block_id) do update
    set text_sha256 = excluded.text_sha256, changed_version = excluded.changed_version, kept_by = excluded.kept_by, kept_at = excluded.kept_at;
  insert into events (issue_key, seq, type, actor, payload, notify, created_at)
  select 'PP-' || issue, coalesce(max(seq), 0) + 1, 'decision.kept', actor_of(person, agent),
    jsonb_build_object('artifact_id', document.id, 'block_id', block, 'changed_version', version), false, moment
  from events where issue_key = 'PP-' || issue returning id into event;
  if block like 'd%' then
    insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
    select 'block', address, 'kept_by', 'person', link.to_id, moment, actor_of(person, agent), event, false
    from (select distinct on (to_id) to_id, asserted from graph_tuples where from_kind = 'block' and from_id = address and kind = 'kept_by' order by to_id, seq desc) link
    where link.asserted and link.to_id <> person;
    insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
      ('block', address, 'kept_by', 'person', person, moment, actor_of(person, agent), event, true),
      ('block', address, 'kept_text_sum', 'value', words, moment, actor_of(person, agent), event, true);
  end if;
  perform want_agreement(person, document.id, block, words, agent);
end $$;

create function older_restores(issue int, block text, person text, moment timestamptz) returns void language plpgsql as $$
declare
  document artifacts;
begin
  select * into document from artifacts where issue_key = 'PP-' || issue;
  insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
  values ('person', person, 'person', 'project', 'live', moment, actor_of(person, null), 0) on conflict (kind, id) do nothing;
  insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
  values ('block', document.ref_key || '#' || block, 'kept_by', 'person', person, moment, actor_of(person, null), 0, true);
  insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by, kept_at) values (document.id, block, '', 3, person, moment)
  on conflict (artifact_id, block_id) do update
    set text_sha256 = excluded.text_sha256, changed_version = excluded.changed_version, kept_by = excluded.kept_by, kept_at = excluded.kept_at;
  perform want_agreement(person, document.id, block, '', null);
end $$;

create function newer_agrees(issue int, block text, person text, words text, agent text) returns void language plpgsql as $$
declare
  document uuid;
begin
  perform from issues where key = 'PP-' || issue for no key update;
  select id into document from artifacts where issue_key = 'PP-' || issue;
  insert into agreements as held (login, artifact_id, block_id, text_sha256, changed_version, agreed_at, token_id, session)
  values (person, document, block, words, 1, clock_timestamp(), case when agent like 'token%' then agent end, case when agent not like 'token%' then agent end)
  on conflict (login, artifact_id, block_id, text_sha256) do update set
    token_id = case when held.token_id is null and held.session is null then null else excluded.token_id end,
    session = case when held.token_id is null and held.session is null then null else excluded.session end,
    agreed_at = case when (held.token_id is not null or held.session is not null) and excluded.token_id is null and excluded.session is null then excluded.agreed_at else held.agreed_at end;
  perform want_agreement(person, document, block, words, agent);
end $$;

create function takes_back(issue int, block text, person text, agent text) returns void language plpgsql as $$
declare
  document uuid;
begin
  perform from issues where key = 'PP-' || issue for no key update;
  select id into document from artifacts where issue_key = 'PP-' || issue for key share;
  delete from agreements g where g.login = person and g.artifact_id = document and g.block_id = block
    and (agent is null or g.token_id is not null or g.session is not null);
  delete from wanted w where w.login = person and w.artifact_id = document and w.block_id = block and (takes_back.agent is null or w.agent is not null);
end $$;
