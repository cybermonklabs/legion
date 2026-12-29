-- Adds production's small projects to a restored or freshly seeded expert-press database: 19 with
-- the issue counts below, which are production's, and 3 with no issue, keyed SMALL01 to SMALL22.
--
-- Each issue is a copy of one of the seed's own, from the public projects in turn, under new ids,
-- with what a search reads of it: its documents, its comments, asks and messages and those of its
-- documents, all their blocks, the nodes of each, the facts that the nodes of all but the blocks
-- state, the events that name them, and its embeddings. Two things stay behind. A document comes at
-- its newest version alone, so a search at a time before that version finds no such document. And
-- only an embedding that holds a vector comes, since the seed embeds about half of its windows and
-- another would be owed to an embedder.
--
-- An issue whose own window has no vector is not copied, nor is one with more than 100 kB of text:
-- those are the seed's few subjects of extreme size, with documents of up to 660 kB or hundreds of
-- comments. A seed with fewer issues to copy than the projects take, as a smoke's, gives each
-- several times.
--
-- It names a table's columns only where a copy differs, so it runs on the full seed's schema
-- (migration 20261218183802) and on the head's, which a smoke's database has. The tables' triggers
-- make the search vectors and document_search. What they leave for a running server is done here,
-- since none runs before the first search: the rows of search_items, the related terms' statistics
-- and the marks of the blocks and windows that are not owed.
\set ON_ERROR_STOP on
\pset footer off
set statement_timeout = 0;
set client_min_messages = warning;
\timing on

-- speed-texts.sql searches the name of each public project, so a small one takes the name of one
-- of the seed's and adds no text of its own.
create temp table small_projects as
  select 'SMALL' || lpad(place::text, 2, '0') as key, issues, place,
         seed.keys[1 + (place - 1) % cardinality(seed.keys)] as template
    from unnest(array[1, 1, 2, 5, 6, 9, 12, 13, 19, 22, 23, 23, 23, 42, 47, 52, 78, 101, 295, 0, 0, 0])
           with ordinality as counts(issues, place),
         (select array_agg(key order by key) as keys from projects where visibility = 'public') seed;

create temp table copied_issues as
  with sources as (
    select key, row_number() over (order by turn, md5(key)) - 1 as place
      from (select i.key, row_number() over (partition by i.project_key order by md5(i.key)) as turn
              from issues i join projects p on p.key = i.project_key
              join embeddings e on e.kind = 'issue' and e.id = i.key
              join (select issue_key, sum(octet_length(text)) as bytes from search_items group by 1) texts on texts.issue_key = i.key
             where p.visibility = 'public' and e.embedding is not null and e.embedded_hash = e.content_hash
               and texts.bytes <= 100000) ordinary
  ), slots as (
    select p.key as project_key, n as number, p.key || '-' || n as key,
           row_number() over (order by p.place, n) - 1 as place
      from small_projects p cross join generate_series(1, p.issues) n
  )
  select slots.project_key, slots.number, slots.key, sources.key as source
    from slots join sources on sources.place = slots.place % (select count(*) from sources);
alter table copied_issues add primary key (key);
create index on copied_issues (source);
analyze copied_issues;

-- source_windows and windows are what the ids of the item's embeddings, of window_kind, start with, up
-- to their #.
create temp table copied_items as
  with artifact as (
    select c.key as issue, a.id as source from copied_issues c join artifacts a on a.issue_key = c.source
  ), owned as (
    select 'artifact' as kind, issue, source from artifact
    union all select 'ask', c.key, k.id from copied_issues c join asks k on k.issue_key = c.source
    union all select 'ask', a.issue, k.id from artifact a join asks k on k.artifact_id = a.source
    union all select 'comment', c.key, m.id from copied_issues c join comments m on m.issue_key = c.source
    union all select 'comment', a.issue, m.id from artifact a join comments m on m.artifact_id = a.source
    union all select 'message', c.key, m.id from copied_issues c join messages m on m.issue_key = c.source
  )
  select o.kind, o.issue, c.source as source_issue, c.project_key, o.source, made.id,
         case o.kind when 'artifact' then 'document_block' when 'ask' then 'ask_part' else o.kind || '_block' end as window_kind,
         case o.kind when 'artifact' then '' else o.kind || '/' end || o.source as source_windows,
         case o.kind when 'artifact' then '' else o.kind || '/' end || made.id as windows
    from owned o join copied_issues c on c.key = o.issue
    cross join lateral (select md5(o.issue || ' ' || o.source)::uuid as id) made;
alter table copied_items add primary key (issue, source);
create unique index on copied_items (id);
create index on copied_items (source);
create index on copied_items (source_windows);
analyze copied_items;

-- renamed is p_text with what it names of the copied issue p_source named as in its copy p_issue:
-- the issue's key, alone or at the head of a document's address, or each uuid of an item copied
-- with the issue. What names anything else still names the seed's own.
create function pg_temp.renamed(p_issue text, p_source text, p_text text) returns text language plpgsql stable strict as $$
declare
  v record;
begin
  if p_text = p_source or starts_with(p_text, p_source || '/') then
    return p_issue || substr(p_text, length(p_source) + 1);
  end if;
  for v in select i.source::text as source, i.id::text as id
             from (select distinct m[1]::uuid as id
                     from regexp_matches(p_text, '([0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})', 'g') m) named
             join pg_temp.copied_items i on i.issue = p_issue and i.source = named.id
  loop
    p_text := replace(p_text, v.source, v.id);
  end loop;
  return p_text;
end $$;

-- copy_of is the copy of item p_source in the copied issue p_issue, null where it was not copied.
create function pg_temp.copy_of(p_issue text, p_source uuid) returns uuid language sql stable as $$
  select i.id from pg_temp.copied_items i where i.issue = p_issue and i.source = p_source
$$;

-- copy_rows copies the rows s of p_table that p_from, the rest of a from clause, joins and keeps.
-- p_changed gives a column's expression where a copy differs, and null where the column is left to
-- its default.
create function pg_temp.copy_rows(p_table text, p_from text, p_changed jsonb) returns bigint language plpgsql as $$
declare
  v_table regclass := ('public.' || p_table)::regclass;
  v_columns text;
  v_values text;
  v_unknown text;
  v_copied bigint;
begin
  select string_agg(k, ', ') into v_unknown from jsonb_object_keys(p_changed) k
   where not exists (select from pg_attribute where attrelid = v_table and attname = k and not attisdropped);
  if v_unknown is not null then
    raise exception '% has no column %', p_table, v_unknown;
  end if;
  select string_agg(quote_ident(attname), ', ' order by attnum),
         string_agg(coalesce(p_changed ->> attname, 's.' || quote_ident(attname)), ', ' order by attnum)
    into v_columns, v_values
    from pg_attribute
   where attrelid = v_table and attnum > 0 and not attisdropped and attgenerated = ''
     and p_changed -> attname is distinct from 'null'::jsonb;
  execute format('insert into %s (%s) select %s from %s s %s', v_table, v_columns, v_values, v_table, p_from);
  get diagnostics v_copied = row_count;
  return v_copied;
end $$;

\echo PHASE projects, issues and their nodes
select pg_temp.copy_rows('projects', 'join small_projects p on p.template = s.key',
  '{"key": "p.key", "next_number": "p.issues + 1", "last_seq": "0"}') as projects;

-- A row names its node by a foreign key, so the nodes go in first.
create temp table copied_nodes as
  select 'issue' as kind, source, key as id, project_key, key as issue, source as source_issue from copied_issues
  union all
  select 'artifact', a.ref_key, pg_temp.renamed(t.issue, t.source_issue, a.ref_key), t.project_key, t.issue, t.source_issue
    from copied_items t join artifacts a on a.id = t.source where t.kind = 'artifact'
  union all
  select b.node_kind, b.node_address, pg_temp.renamed(t.issue, t.source_issue, b.node_address), t.project_key, t.issue, t.source_issue
    from copied_items t join document_blocks b on b.artifact_id = t.source where t.kind = 'artifact' and b.node_kind is not null
  union all
  select kind, source::text, id::text, project_key, issue, source_issue from copied_items where kind <> 'artifact';
create index on copied_nodes (kind, source);
analyze copied_nodes;
select pg_temp.copy_rows('graph_nodes', 'join copied_nodes n on n.kind = s.kind and n.source = s.id',
  '{"id": "n.id", "project_key": "n.project_key"}') as nodes;
select pg_temp.copy_rows('graph_tuples',
  $$join copied_nodes n on n.kind = s.from_kind and n.source = s.from_id
    where n.kind in ('issue', 'artifact', 'ask', 'comment', 'message') order by s.seq$$,
  $${"seq": null, "from_id": "n.id",
     "to_id": "case when s.to_kind <> 'value' then pg_temp.renamed(n.issue, n.source_issue, s.to_id) when s.kind = 'project' then n.project_key else s.to_id end"}$$) as facts;
select pg_temp.copy_rows('issues', 'join copied_issues c on c.source = s.key',
  '{"key": "c.key", "project_key": "c.project_key", "number": "c.number", "parent_key": null}') as issues;

\echo PHASE documents
select pg_temp.copy_rows('artifacts', 'join copied_items t on t.source = s.id',
  '{"id": "t.id", "issue_key": "t.issue", "project_key": "t.project_key"}') as documents;
select pg_temp.copy_rows('artifact_versions',
  $$join copied_items t on t.source = s.artifact_id
    where s.number = (select max(v.number) from artifact_versions v where v.artifact_id = s.artifact_id)$$,
  '{"id": null, "artifact_id": "t.id"}') as versions;
select pg_temp.copy_rows('document_blocks', 'join copied_items t on t.source = s.artifact_id',
  '{"artifact_id": "t.id", "node_id": "pg_temp.renamed(t.issue, t.source_issue, s.node_id)",
    "node_address": "pg_temp.renamed(t.issue, t.source_issue, s.node_address)"}') as document_blocks;

\echo PHASE asks, comments and messages
select pg_temp.copy_rows('asks', 'join copied_items t on t.source = s.id',
  $${"id": "t.id", "issue_key": "case when s.issue_key is not null then t.issue end", "node_address": "case when s.node_kind is not null then t.id::text end",
     "artifact_id": "pg_temp.copy_of(t.issue, s.artifact_id)",
     "block_artifact_id": "pg_temp.copy_of(t.issue, s.block_artifact_id)",
     "anchor": "pg_temp.renamed(t.issue, t.source_issue, s.anchor::text)::jsonb",
     "approval": "pg_temp.renamed(t.issue, t.source_issue, s.approval::text)::jsonb", "handed_back_reply_id": null}$$) as asks;
select pg_temp.copy_rows('ask_blocks', 'join copied_items t on t.source = s.ask_id',
  '{"ask_id": "t.id", "node_id": "pg_temp.renamed(t.issue, t.source_issue, s.node_id)"}') as ask_blocks;
select pg_temp.copy_rows('comments', 'join copied_items t on t.source = s.id',
  $${"id": "t.id", "issue_key": "case when s.issue_key is not null then t.issue end", "node_address": "case when s.node_kind is not null then t.id::text end",
     "artifact_id": "pg_temp.copy_of(t.issue, s.artifact_id)",
     "ask_id": "pg_temp.copy_of(t.issue, s.ask_id)",
     "reply_to": "pg_temp.copy_of(t.issue, s.reply_to)",
     "answers": "pg_temp.copy_of(t.issue, s.answers)",
     "replies_to_block": "pg_temp.renamed(t.issue, t.source_issue, s.replies_to_block)",
     "anchor": "pg_temp.renamed(t.issue, t.source_issue, s.anchor::text)::jsonb"}$$) as comments;
select pg_temp.copy_rows('comment_blocks', 'join copied_items t on t.source = s.comment_id',
  '{"comment_id": "t.id", "node_id": "pg_temp.renamed(t.issue, t.source_issue, s.node_id)"}') as comment_blocks;
select pg_temp.copy_rows('messages', 'join copied_items t on t.source = s.id',
  $${"id": "t.id", "issue_key": "t.issue",
     "in_reply_to": "pg_temp.copy_of(t.issue, s.in_reply_to)",
     "replies_to_block": "pg_temp.renamed(t.issue, t.source_issue, s.replies_to_block)"}$$) as messages;
select pg_temp.copy_rows('message_blocks', 'join copied_items t on t.source = s.message_id',
  '{"message_id": "t.id", "node_id": "pg_temp.renamed(t.issue, t.source_issue, s.node_id)"}') as message_blocks;

\echo PHASE search_items
-- An issue's row holds its key in the name and the text, which newSearchItemSources in
-- store/search_items.go makes; any other row differs from its source's in what it names alone.
select pg_temp.copy_rows('search_items', $$join copied_issues c on c.source = s.id and s.kind = 'issue'$$,
  $${"id": "c.key", "project_key": "c.project_key", "issue_key": "c.key", "node_id": "c.key",
     "name": "lower(replace(c.key, '-', ' ')) || substr(s.name, length(c.source) + 1)",
     "text": "search_text(c.key) || substr(s.text, length(search_text(c.source)) + 1)",
     "search": "(select i.search from issues i where i.key = c.key)"}$$) as issues,
  pg_temp.copy_rows('search_items',
  $$join copied_items t on t.source::text = s.id and s.kind = case t.kind when 'artifact' then 'document' else t.kind end$$,
  $${"id": "t.id::text", "project_key": "t.project_key", "issue_key": "case when s.issue_key is not null then t.issue end",
     "node_id": "pg_temp.renamed(t.issue, t.source_issue, s.node_id)"}$$) as other_items;
delete from search_items_queue q using copied_issues c where q.kind = 'issue' and q.item_id = c.key;
delete from search_items_queue q using copied_items t where q.kind <> 'issue' and q.item_id = t.id::text;

\echo PHASE events that name the copies
-- A search at a past time reads an issue and an ask from the events that name it, and its words
-- from the versions that the keyword fill makes of them. It answers no time at which the log holds
-- an event past the fill's cursor, so the versions are copied too and the cursor stands at the
-- newest event again.
create temp table copied_events as
  select source, nextval('events_id_seq') as id, issue, source_issue, project_key
    from (select e.id as source, c.key as issue, c.source as source_issue, c.project_key
            from copied_issues c join events e on e.issue_key = c.source and e.type like 'issue.%'
          union all
          select e.id, t.issue, t.source_issue, t.project_key
            from copied_items t join events e on e.payload ->> 'id' = t.source::text and e.type like t.kind || '.%'
           order by 1, 2) named;
create index on copied_events (source);
analyze copied_events;
-- The texts of a payload stay as the item's own row holds them, whatever they name.
create function pg_temp.renamed_payload(p_issue text, p_source text, p_payload jsonb) returns jsonb language sql stable as $$
  select p_payload
         || pg_temp.renamed(p_issue, p_source, (p_payload - array['title', 'body', 'question', 'options', 'answer', 'resolution'])::text)::jsonb
         || case when p_payload ->> 'key' = p_source then jsonb_build_object('key', p_issue) else '{}' end
         || case when p_payload ->> 'issue_key' = p_source then jsonb_build_object('issue_key', p_issue) else '{}' end
$$;
select pg_temp.copy_rows('events', 'join copied_events v on v.source = s.id',
  $${"id": "v.id", "issue_key": "case when s.issue_key is not null then v.issue end",
     "artifact_id": "pg_temp.copy_of(v.issue, s.artifact_id)",
     "payload": "pg_temp.renamed_payload(v.issue, v.source_issue, s.payload)"}$$) as events;
select pg_temp.copy_rows('search_text_versions', 'join copied_events v on v.source = s.event_id',
  $${"id": "pg_temp.renamed(v.issue, v.source_issue, s.id)", "issue_key": "case when s.issue_key is not null then v.issue end",
     "project_key": "v.project_key", "event_id": "v.id", "spec_artifact_id": "pg_temp.copy_of(v.issue, s.spec_artifact_id)",
     "search": "case when s.kind = 'issue' then issue_search_vector(v.issue, s.body, (select a.markdown from artifact_versions a where a.artifact_id = s.spec_artifact_id and a.number = s.spec_version)) else s.search end"}$$) as text_versions;
update search_text_versions_fill f set event_id = e.id, event_at = e.created_at
  from (select id, created_at from events order by id desc limit 1) e
 where not exists (select from events o where o.id > f.event_id and o.id not in (select id from copied_events));

\echo PHASE marks of what is not owed
-- The triggers marked each copy's blocks and windows owed; a copy stands as its source does.
delete from document_block_versions d using copied_items t where t.id = d.artifact_id;
delete from ask_block_state d using copied_items t where t.id = d.ask_id;
delete from comment_block_state d using copied_items t where t.id = d.comment_id;
delete from message_block_state d using copied_items t where t.id = d.message_id;
select pg_temp.copy_rows('document_block_versions', 'join copied_items t on t.source = s.artifact_id', '{"artifact_id": "t.id"}') as documents,
       pg_temp.copy_rows('ask_block_state', 'join copied_items t on t.source = s.ask_id', '{"ask_id": "t.id"}') as asks,
       pg_temp.copy_rows('comment_block_state', 'join copied_items t on t.source = s.comment_id', '{"comment_id": "t.id"}') as comments,
       pg_temp.copy_rows('message_block_state', 'join copied_items t on t.source = s.message_id', '{"message_id": "t.id"}') as messages;

\echo PHASE vectors
-- The issues' triggers queued a window without its vector for each.
delete from embeddings e using copied_issues c where e.kind = 'issue' and e.id = c.key;
-- This trigger copies each vector into meaning_vectors, and into its default partition here, since a
-- server makes a new project's own. The meaning vector fill makes the partitions and then the copies.
alter table embeddings disable trigger meaning_vectors_insert;
select pg_temp.copy_rows('embeddings',
  $$join copied_issues c on c.source = s.id where s.kind = 'issue' and s.embedding is not null and s.embedded_hash = s.content_hash$$,
  '{"id": "c.key", "project_key": "c.project_key"}') as issues,
  pg_temp.copy_rows('embeddings',
  $$join copied_items t on t.window_kind = s.kind and t.source_windows = split_part(s.id, '#', 1)
    where s.kind in ('document_block', 'comment_block', 'message_block', 'ask_part')
      and s.embedding is not null and s.embedded_hash = s.content_hash$$,
  '{"id": "t.windows || substr(s.id, length(t.source_windows) + 1)", "project_key": "t.project_key"}') as other_windows;
alter table embeddings enable trigger meaning_vectors_insert;

\echo PHASE statistics of the related terms
-- main's related check weighs its terms by these, which a server's refresh makes (refreshSearchTermStats
-- in api/related_terms.go).
create temp view project_searches as
  select c.project_key, i.search from copied_issues c join issues i on i.key = c.key
  union all select t.project_key, d.search from copied_items t join document_search d on d.artifact_id = t.id
  union all select t.project_key, k.search from copied_items t join asks k on k.id = t.id
  union all select t.project_key, m.search from copied_items t join comments m on m.id = t.id
  union all select t.project_key, m.search from copied_items t join messages m on m.id = t.id;
insert into search_term_stats (project_key, lexeme, ndoc)
  select p.key, w.word, w.ndoc
    from small_projects p, ts_stat(format('select search from pg_temp.project_searches where project_key = %L', p.key)) w;
insert into search_term_totals (project_key, items, refreshed_at)
  select p.key, (select count(*) from project_searches s where s.project_key = p.key), now() from small_projects p;

\echo PHASE what each project got
\timing off
select p.key as project, p.issues as "issues asked", count(distinct i.key) as issues,
       (select count(*) from artifacts a where a.project_key = p.key) as documents,
       (select count(*) from copied_items t join asks k on k.id = t.id where t.project_key = p.key) as asks,
       (select count(*) from copied_items t join comments c on c.id = t.id where t.project_key = p.key) as comments,
       (select count(*) from copied_items t join messages m on m.id = t.id where t.project_key = p.key) as messages,
       w.*
  from small_projects p left join issues i on i.project_key = p.key
  cross join lateral (
    select count(*) filter (where e.kind = 'issue') as "issue windows",
           count(*) filter (where e.kind = 'ask_part') as ask_part,
           count(*) filter (where e.kind = 'message_block') as message_block,
           count(*) filter (where e.kind = 'document_block') as document_block,
           count(*) filter (where e.kind = 'comment_block') as comment_block
      from embeddings e where e.project_key = p.key) w
 group by p.place, p.key, p.issues, w."issue windows", w.ask_part, w.message_block, w.document_block, w.comment_block
 order by p.place;

create temp table faults as
  select format('%s holds %s issues, not %s', p.key, count(i.key), p.issues) as fault
    from small_projects p left join issues i on i.project_key = p.key
   group by p.key, p.issues having count(i.key) <> p.issues
  union all
  select format('%s %s of %s has no owner in that project', e.kind, e.id, e.project_key)
    from small_projects p join embeddings e on e.project_key = p.key
   where embeddings_owner_project_key(e.kind, e.id) is distinct from e.project_key
  union all
  select format('%s %s of %s is owed to the embedder', e.kind, e.id, e.project_key)
    from small_projects p join embeddings e on e.project_key = p.key
   where e.embedded_hash is distinct from e.content_hash or e.embedding is null
  union all
  select format('issue %s has no window of its own', c.key) from copied_issues c
   where not exists (select from embeddings e where e.kind = 'issue' and e.id = c.key)
  union all
  select format('%s %s of %s has no row in search_items', t.kind, t.id, t.project_key) from copied_items t
   where not exists (select from search_items s where s.id = t.id::text and s.project_key = t.project_key);
do $$ begin
  if exists (select from faults) then
    raise exception 'the small projects are not as asked for, in % places: %', (select count(*) from faults),
      (select string_agg(fault, '; ') from (select fault from faults order by fault limit 10) shown);
  end if;
end $$;
select 'the small projects hold the issues asked for, and every window of theirs has its owner and its vector' as checked;
