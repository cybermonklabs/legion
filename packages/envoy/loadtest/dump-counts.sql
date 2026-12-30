-- Whether a restored production dump may become a load-test copy: counts of what it must not hold and
-- of what a copy has to know, and one last line of JSON that says whether the dump holds, why not, and
-- which repair it needs.
--
--     psql -X -d <restored database> -f dump-counts.sql
--
-- `loadgen copy` runs this same file before its scrub's first write, without the lines that begin
-- with a backslash, and stops where the last line says "holds": false. The file reads in one
-- read-only transaction and prints numbers, column names and node kinds alone: never a key, a login
-- or a text. An error prints its SQLSTATE alone for the same reason, and leaves no last line, so a
-- reader takes a missing last line as a dump that does not hold.
--
-- Two settings, given as PGOPTIONS='-c dump_counts.named_projects=AB,CD -c dump_counts.version_ids=on':
--   dump_counts.named_projects  the public projects, by key, whose text the scrub is told to replace:
--                               the logins in them count as private.
--   dump_counts.version_ids     on: the last line also holds the ids of at most 20 versions whose text
--                               cannot be read. The copy leaves it off.
--
-- Three counts stop a copy. The scrub is not relied on for a project that is not public, whoever names
-- it, nor for an issue or a document that only its author may read, also where it was removed: its graph
-- node stays, in state gone. And the multiply breaks a packed version, one that is stored as its
-- difference from a later one. The other counts are reported. A project whose newest switch to private is not
-- cancelled is not public here, whatever its visibility says: the server hides it (store.HiddenProjectSQL).
--
-- A row is private by the rules of the scrub (copyIDSchema.private and PrivateScrubWhere in copyRules):
-- it belongs to a private project, or to an item that only its author may read. A login is public where
-- somebody other than its owner sees it: on a public issue as its assignee or author, on a public ask or
-- comment, or as the actor of a public event or the owner of the session that acted. A document that
-- belongs to a session has no project, so it shows nobody anything.
--
-- An older dump can lack a table or a column that is named here. It is then listed as absent and not
-- read; `loadgen copy` migrates the dump first, so there nothing is absent.
\set ON_ERROR_STOP on
\set VERBOSITY sqlstate
\set SHOW_CONTEXT never
\set QUIET on
\pset format unaligned
\pset tuples_only on
begin transaction isolation level repeatable read read only;
set local statement_timeout = 0;
set local lock_timeout = '10s';
set local jit = off;
set local max_parallel_workers_per_gather = 8;
do $counts$
declare
  named_projects constant text[] := string_to_array(replace(coalesce(current_setting('dump_counts.named_projects', true), ''), ' ', ''), ',');
  print_version_ids constant boolean := coalesce(nullif(current_setting('dump_counts.version_ids', true), ''), 'off')::boolean;

  -- How many versions one statement reads, on several workers at once. Only where that statement fails
  -- is each of its versions tried by itself, so that one unreadable version hides no other.
  versions_at_once constant integer := 5000;

  -- The projects whose switch to private stands.
  switching text[] := '{}';

  -- What is private: $1 to $7 of each statement, in this order.
  projects text[];
  issues text[];
  artifacts uuid[];
  comments uuid[];
  asks uuid[];
  messages uuid[];
  events bigint[];

  -- The projects whose rows a pass takes as private: none in the first, which so finds what only its
  -- author may read, whatever its project.
  owners text[];

  private_nodes constant text := $sql$
    select n.kind, n.id from public.%1$I n where n.visibility = 'author'%3$s
    union
    select n.kind, n.id from public.%2$I p join public.%1$I n on n.kind = p.from_kind and n.id = p.from_id
     where p.kind = 'part_of' and p.to_kind = 'issue' and p.to_id = any($2)$sql$;
  graph_nodes constant text := format(private_nodes, 'graph_nodes', 'graph_tuples', ' or n.project_key = any($1)');
  priority_nodes constant text := format(private_nodes, 'priority_nodes', 'priority_tuples', '');
  workflow_nodes constant text := format(private_nodes, 'workflow_nodes', 'workflow_tuples', '');
  private_event constant text := $sql$(%1$s.project_key = any($1) or %1$s.issue_key = any($2) or %1$s.artifact_id = any($3)
    or %1$s.payload ->> 'issue' = any($2) or %1$s.id = any($7))$sql$;
  public_document constant text := 'exists (select 1 from public.artifacts d where d.id = t.artifact_id and d.session_id is null)';

  -- A table with its columns that hold a person's login and its private rows. An item of columns is a
  -- column's name, or a name and the SQL of the logins in it.
  source record;
  present text[];
  absent text[] := '{}';
  found jsonb;
  held jsonb := '[]';
  login_columns integer := 0;
  unproven text[];
  proven text[];
  login_places jsonb;

  shares uuid[];
  share integer;
  version record;
  versions_read bigint := 0;
  unreadable bigint := 0;
  unreadable_ids text[] := '{}';

  -- The pass that packs the stored versions of every document, each as its difference from the next. It
  -- has to end on the single copy: a multiplied one leaves it as much more to do.
  pass_finished boolean;
  pass_state text := 'no such table';
  packed bigint;
  owed bigint;

  not_public bigint;
  author_only jsonb;
  refusals jsonb;
begin
  if to_regclass('public.project_privacy_preparations') is not null then
    select coalesce(array_agg(newest.project_key), '{}') into switching
      from (select distinct on (s.project_key) s.project_key, s.state
              from public.project_privacy_preparations s order by s.project_key, s.revision desc) newest
     where newest.state <> 'cancelled';
  end if;
  select coalesce(array_agg(key), '{}'), count(*) filter (where visibility <> 'public' or key = any (switching)) into projects, not_public
    from public.projects where visibility <> 'public' or key = any (switching) or key = any (named_projects);

  for pass in 1..2 loop
    owners := case pass when 2 then projects else '{}' end;
    select coalesce(array_agg(i.key), '{}') into issues from public.issues i
     where i.project_key = any (owners)
        or i.key in (select g.id from public.graph_nodes g where g.visibility = 'author' and g.kind = 'issue');
    select coalesce(array_agg(a.id), '{}') into artifacts from public.artifacts a
     where a.project_key = any (owners) or a.issue_key = any (issues)
        or a.ref_key in (select g.id from public.graph_nodes g where g.visibility = 'author' and g.kind = 'artifact');
    execute format($sql$
      select coalesce(array_agg(t.id), '{}') from public.asks t
       where t.issue_key = any($2) or t.artifact_id = any($3) or t.block_artifact_id = any($3)
          or t.id::text in (select g.id from public.graph_nodes g where g.visibility = 'author' and g.kind = 'ask')
          or (t.node_kind, t.node_address) in (%s)$sql$, graph_nodes)
      into asks using owners, issues, artifacts;
    execute format($sql$
      select coalesce(array_agg(t.id), '{}') from public.comments t
       where t.issue_key = any($2) or t.artifact_id = any($3)
          or t.id::text in (select g.id from public.graph_nodes g where g.visibility = 'author' and g.kind = 'comment')
          or (t.node_kind, t.node_address) in (%s)$sql$, graph_nodes)
      into comments using owners, issues, artifacts;
    select comments || coalesce(array_agg(c.id), '{}'), asks || (
        select coalesce(array_agg(a.id), '{}') from public.asks a where a.handed_back_reply_id = any (comments) and a.id <> all (asks))
      into comments, asks
      from public.comments c where c.ask_id = any (asks) and c.id <> all (comments);
    if pass = 1 then
      author_only := jsonb_build_object(
        'nodes', (select coalesce(jsonb_object_agg(n.kind, n.held), '{}') from (
          select g.kind, count(*) as held from public.graph_nodes g where g.visibility = 'author' group by 1) n),
        'issues_and_documents', (select count(*) from public.graph_nodes g where g.visibility = 'author' and g.kind in ('issue', 'artifact')),
        'asks', cardinality(asks), 'comments', cardinality(comments));
    end if;
  end loop;
  select coalesce(array_agg(m.id), '{}') into messages from public.messages m
   where m.issue_key = any (issues)
      or m.id::text in (select g.id from public.graph_nodes g where g.visibility = 'author' and g.kind = 'message');
  select coalesce(array_agg(distinct g.source_event), '{}') into events from public.graph_nodes g where g.visibility = 'author';

  for source in select * from (values
    ('projects', array['default_assignee', 'owner'], 't.key = any($1)'),
    ('project_access', array['added_by', $$principal=case when t.principal_kind = 'person' then t.principal end$$], 't.project_key = any($1)'),
    ('project_access_changes', array['principal', 'owner'], format('exists (select 1 from public.events e where e.id = t.event_id and %s)', format(private_event, 'e'))),
    ('project_privacy_preparations', array['asked_by'], 't.project_key = any($1)'),
    ('repo_projects', array['created_by'], 't.project = any($1)'),
    ('spec_sources', array['created_by'], 't.project_key = any($1)'),
    ('architecture_sources', array['created_by'], 't.project_key = any($1)'),
    ('legion_settings', array['created_by'], 't.project = any($1)'),
    ('core_outage_items', array['assignee'], 't.project = any($1)'),
    ('going_requests', array['author', 'card_person'], 'true'),
    ('near_copy_checks', array[$$actor_id=case when t.actor_kind = 'user' then t.actor_id end$$], 't.project_key = any($1) or t.issue_key = any($2)'),
    ('issues', array['created_by', 'claimed_by', 'assignee'], 't.key = any($2)'),
    ('design_gate_publications', array['published_by'], 't.issue = any($2)'),
    ('handoffs', array['author'], 't.issue_key = any($2)'),
    ('delivery_pull_requests', array['author'], 't.issue_key = any($2)'),
    ('check_results', array['actor'], 't.issue_key = any($2) or t.check_issue_key = any($2) or t.check_artifact_id = any($3)'),
    ('check_result_retractions', array['actor'], $$exists (select 1 from public.check_results r where r.id = t.result_id
      and (r.issue_key = any($2) or r.check_issue_key = any($2) or r.check_artifact_id = any($3)))$$),
    ('check_result_supersessions', array['recorded_by'], $$exists (select 1 from public.check_results r where r.id in (t.later_result_id, t.earlier_result_id)
      and (r.issue_key = any($2) or r.check_issue_key = any($2) or r.check_artifact_id = any($3)))$$),
    ('issue_close_requests', array['actor'], 't.issue_key = any($2)'),
    ('workflow_run_report_refusals', array['key_owner'], 't.issue_key = any($2)'),
    ('workflow_run_report_acceptances', array['key_owner'], 'exists (select 1 from public.workflow_run_reports r where r.id = t.receipt_id and r.issue_key = any($2))'),
    ('artifacts', array['created_by'], 't.id = any($3)'),
    ('artifact_versions', array['authors'], 't.artifact_id = any($3)'),
    ('artifact_reviews', array['actor'], 't.artifact_id = any($3) or t.ask_id = any($5)'),
    ('artifact_deletions', array['deleted_by'], 't.artifact_id = any($3)'),
    ('decision_keeps', array['kept_by'], 't.artifact_id = any($3)'),
    ('doc_ask_block_authors', array['actor'], 't.artifact_id = any($3)'),
    ('doc_closed_edit_sources', array['last_actor'], 't.artifact_id = any($3)'),
    ('doc_pending_authors', array['actor', $$actor_id=case when t.actor_kind = 'user' then t.actor_id end$$], 't.artifact_id = any($3)'),
    ('doc_settlements_pending', array['last_actor', 'last_person'], 't.artifact_id = any($3)'),
    ('comments', array['author', 'resolved_by', 'deleted_by'], 't.id = any($4)'),
    ('comment_deliveries', array['requested_by'], 't.comment_id = any($4) or t.reply_id = any($4)'),
    ('asks', array['author', 'asked_of', 'asked_of_by', $$answer=t.answer -> 'user'$$], 't.id = any($5)'),
    ('ask_blocks', array['made_by'], $$t.ask_id = any($5) or exists (select 1 from public.graph_nodes g
      where g.visibility = 'author' and g.kind = 'ask_block' and g.id = 'ask/' || t.ask_id || '#' || t.block_id)$$),
    ('messages', array['author', 'deleted_by'], 't.id = any($6)'),
    ('message_deliveries', array['requested_by'], 't.message_id = any($6) or t.reply_id = any($6)'),
    ('post_body_history', array['edited_by'], 't.comment_id = any($4) or t.message_id = any($6)'),
    ('item_person_mentions', array['login', 'writer'], 't.comment_id = any($4) or t.ask_id = any($5) or t.message_id = any($6)'),
    ('related_checks', array[$$actor_id=case when t.actor_kind = 'user' then t.actor_id end$$],
      't.project_key = any($1) or t.source_issue_key = any($2) or t.source_artifact_id = any($3) or t.source_ask_id = any($5)'),
    ('write_suggestions', array[$$actor_id=case when t.actor_kind = 'user' then t.actor_id end$$],
      't.source_issue_key = any($2) or t.suggested_issue_key = any($2) or t.source_artifact_id = any($3) or t.source_ask_id = any($5)'),
    ('search_records', array[$$caller_id=case when t.caller_kind <> 'session' then t.caller_id end$$, $$filters=t.filters -> 'author'$$],
      $$cardinality($1) > 0 and (t.filters -> 'projects' ?| $1 or t.filters ->> 'number_project' = any($1)
      or exists (select 1 from unnest(t.result_kinds, t.result_ids) r(kind, id) where
        (r.kind = 'issue' and exists (select 1 from public.issues i where i.key = r.id and i.project_key = any($1)))
        or (r.kind in ('document', 'artifact') and exists (select 1 from public.artifacts a where a.id::text = r.id and a.project_key = any($1)))
        or (r.kind = 'comment' and exists (select 1 from public.comments c left join public.issues i on i.key = c.issue_key
          left join public.artifacts a on a.id = c.artifact_id where c.id::text = r.id and coalesce(i.project_key, a.project_key) = any($1)))
        or (r.kind = 'ask' and exists (select 1 from public.asks k left join public.issues i on i.key = k.issue_key
          left join public.artifacts a on a.id = k.artifact_id where k.id::text = r.id and coalesce(i.project_key, a.project_key) = any($1)))
        or (r.kind = 'message' and exists (select 1 from public.messages m join public.issues i on i.key = m.issue_key
          where m.id::text = r.id and i.project_key = any($1)))))$$),
    ('events', array['actor', $$payload=jsonb_build_array(
      case when starts_with(t.type, 'issue.') then t.payload -> 'assignee' end,
      case when starts_with(t.type, 'ask.') then jsonb_build_array(t.payload -> 'asked_of', t.payload -> 'asked_of_by', t.payload #> '{answer,user}') end)$$], format(private_event, 't')),
    ('graph_nodes', array['made_by', $$id=case when t.kind = 'person' then t.id end$$, 'parties'], format('(t.kind, t.id) in (%s)', graph_nodes)),
    ('graph_tuples', array['who', $$from_id=case when t.from_kind = 'person' then t.from_id end$$,
      $$to_id=case when t.to_kind = 'person' or t.kind = 'recorded_as' then t.to_id end$$], format('(t.from_kind, t.from_id) in (%s)', graph_nodes)),
    ('priority_nodes', array['made_by', $$attributes=t.attributes -> 'owner'$$], format('(t.kind, t.id) in (%s)', priority_nodes)),
    ('priority_tuples', array['who', $$to_id=case when t.to_kind = 'person' or t.kind = 'owner' then t.to_id end$$], format('(t.from_kind, t.from_id) in (%s)', priority_nodes)),
    ('workflow_nodes', array['made_by'], format('(t.kind, t.id) in (%s)', workflow_nodes)),
    ('workflow_tuples', array['who'], format('(t.from_kind, t.from_id) in (%s)', workflow_nodes)),
    ('answer_agreements', array['login'], 'true'),
    ('user_ask_snooze', array['login'], 'true'),
    ('user_document_reads', array['login'], 'true'),
    ('user_issue_state', array['login'], 'true'),
    ('user_threads', array['login'], 'true')
  ) sources (tbl, cols, private)
  loop
    present := array(select c from unnest(source.cols) c join pg_attribute a on a.attrelid = to_regclass('public.' || source.tbl)
      and a.attname = substring(c from '^\w+') and not a.attisdropped);
    absent := absent || array(select source.tbl || '.' || substring(c from '^\w+') from unnest(source.cols) c where c <> all (present));
    continue when present = '{}';
    login_columns := login_columns + cardinality(present);
    execute format($sql$
      select jsonb_agg(distinct jsonb_build_array(%2$L || '.' || v.col, v.login)) from (
        select c.col, lower(regexp_replace(s.v #>> '{}', '^(person|user):', '')) as login
          from public.%1$I t cross join lateral (values %3$s) c (col, held)
          cross join lateral jsonb_path_query(c.held, '$.** ? (@.type() == "string" && @ like_regex "@")') s (v)
         where %4$s) v
       where v.login ~ '^[^@[:space:]]+@[^@[:space:]]+$'$sql$,
        source.tbl, source.tbl,
        (select string_agg(format('(%L, to_jsonb(%s))', substring(c from '^\w+'),
          coalesce(substring(c from '^\w+=(.*)$'), 't.' || quote_ident(c))), ', ') from unnest(present) c),
        source.private)
      into found using projects, issues, artifacts, comments, asks, messages, events;
    held := held || coalesce(found, '[]');
  end loop;

  select array_agg(distinct h ->> 1) into unproven from jsonb_array_elements(held) h;
  for source in select * from (values
    ('issues', array['t.assignee', $$t.created_by ->> 'id'$$, $$t.created_by ->> 'owner'$$], 't.key <> all($2)'),
    ('asks', array['t.asked_of', 't.asked_of_by', $$t.author ->> 'id'$$, $$t.author ->> 'owner'$$, $$t.answer ->> 'user'$$],
      't.id <> all($5) and (t.issue_key is not null or ' || public_document || ')'),
    ('comments', array[$$t.author ->> 'id'$$, $$t.author ->> 'owner'$$, $$t.resolved_by ->> 'id'$$, $$t.resolved_by ->> 'owner'$$],
      't.id <> all($4) and (t.issue_key is not null or ' || public_document || ')'),
    ('events', array[$$case when t.actor ->> 'kind' = 'user' then t.actor ->> 'id' end$$, $$t.actor ->> 'owner'$$],
      format('coalesce(not %s, true) and (t.project_key is not null or t.issue_key is not null or %s)', format(private_event, 't'), public_document))
  ) sources (tbl, logins, public)
  loop
    exit when unproven is null;
    execute format($sql$
      select array_agg(distinct lower(v.login)) from public.%I t cross join lateral unnest(array[%s]) v (login)
       where lower(v.login) = any($8) and %s$sql$,
        source.tbl, array_to_string(source.logins, ', '), source.public)
      into proven using projects, issues, artifacts, comments, asks, messages, events, unproven;
    select array_agg(l) into unproven from unnest(unproven) l where l <> all (coalesce(proven, '{}'));
  end loop;
  select coalesce(jsonb_object_agg(p.place, p.logins), '{}') into login_places from (
    select h ->> 0 as place, count(*) as logins from jsonb_array_elements(held) h where h ->> 1 = any (unproven) group by 1) p;

  set local plan_cache_mode = force_custom_plan;
  set local parallel_setup_cost = 0;
  set local parallel_tuple_cost = 0;
  set local min_parallel_table_scan_size = 0;
  set local min_parallel_index_scan_size = 0;
  if to_regclass('public.artifact_version_forms') is not null then
    select count(*) into packed from public.artifact_version_forms where text_form = 2;
    select count(*), array_agg(v.artifact_id order by v.artifact_id) filter (where v.nth % versions_at_once = 0)
      into versions_read, shares
      from (select v.artifact_id, row_number() over (order by v.artifact_id) as nth
        from public.artifact_version_forms f join public.artifact_versions v on v.id = f.version_id
       where f.text_form is not null and v.markdown is null) v;
    shares := array_prepend('00000000-0000-0000-0000-000000000000'::uuid, shares) || 'ffffffff-ffff-ffff-ffff-ffffffffffff'::uuid;
    for share in 2..cardinality(shares) loop
      begin
        perform count(public.artifact_version_text(v.artifact_id, v.number))
           from public.artifact_version_forms f join public.artifact_versions v on v.id = f.version_id
          where f.text_form is not null and v.markdown is null and v.artifact_id > shares[share - 1] and v.artifact_id <= shares[share];
      exception when data_corrupted or character_not_in_repertoire then
        for version in
          select v.id, v.artifact_id, v.number from public.artifact_version_forms f join public.artifact_versions v on v.id = f.version_id
           where f.text_form is not null and v.markdown is null and v.artifact_id > shares[share - 1] and v.artifact_id <= shares[share]
           order by v.id
        loop
          begin
            perform public.artifact_version_text(version.artifact_id, version.number);
          exception when data_corrupted or character_not_in_repertoire then
            unreadable := unreadable + 1;
            if print_version_ids and unreadable <= 20 then
              unreadable_ids := unreadable_ids || version.id::text;
            end if;
          end;
        end loop;
      end;
    end loop;
  end if;
  if to_regclass('public.artifact_version_pass_sweep') is not null then
    execute 'select coalesce(bool_and(finished_at is not null), false) from public.artifact_version_pass_sweep' into pass_finished;
    pass_state := case when pass_finished then 'finished' else 'not finished' end;
    execute 'select count(*) from public.artifact_version_pass_owed' into owed;
  end if;

  select coalesce(jsonb_agg(jsonb_build_object('count', r.name, 'reason', r.reason, 'repair', r.repair) order by r.nth), '[]') into refusals
    from (values
      (1, not_public > 0, 'private_projects',
        format('projects that are not public: %s', not_public),
        'leave them out of the dump, with every row that belongs to them'),
      (2, author_only -> 'issues_and_documents' <> '0', 'author_only_items',
        format('issues and documents that only their author may read, removed ones too: %s', author_only -> 'issues_and_documents'),
        'leave them out of the dump, with every row that belongs to them'),
      (3, packed > 0, 'packed_versions',
        format('document versions that are stored packed: %s', packed),
        'this program cannot multiply packed versions, so take a dump that holds none')
    ) r (nth, refused, name, reason, repair)
   where r.refused;
  perform set_config('dump_counts.result', jsonb_build_object(
    'holds', refusals = '[]', 'refusals', refusals,
    'private_projects', not_public,
    'private_logins', jsonb_build_object('columns_read', login_columns, 'absent', absent, 'not_public', coalesce(cardinality(unproven), 0), 'places', login_places),
    'unreadable_versions', jsonb_build_object('read', versions_read, 'unreadable', unreadable)
      || case when print_version_ids then jsonb_build_object('ids', unreadable_ids) else '{}' end,
    'author_only', author_only,
    'version_pass', jsonb_build_object('state', pass_state, 'owed', owed, 'packed', packed))::text, true);
end $counts$;
select line from (select current_setting('dump_counts.result')::jsonb as r) result cross join lateral (values
  (1, format('projects that are not public: %s', r -> 'private_projects')),
  (2, format('logins in a private row and on no public row: %s, by column %s', r #> '{private_logins,not_public}', r #> '{private_logins,places}')),
  (3, format('stored document versions whose text cannot be read: %s of %s%s', r #> '{unreadable_versions,unreadable}', r #> '{unreadable_versions,read}',
    case when r #> '{unreadable_versions,unreadable}' <> '0' and r #> '{unreadable_versions,ids}' is null
      then $$; psql with PGOPTIONS='-c dump_counts.version_ids=on' gives the ids of at most 20 in the last line$$ end)),
  (4, format('graph nodes that only their author may read, by kind: %s; issues and documents among them %s, asks on them %s, comments on them %s',
    r #> '{author_only,nodes}', r #> '{author_only,issues_and_documents}', r #> '{author_only,asks}', r #> '{author_only,comments}')),
  (5, format('pass that packs the stored versions: %s; documents that it owes a look: %s; versions packed: %s', r #>> '{version_pass,state}',
    coalesce(r #>> '{version_pass,owed}', 'no such table'), coalesce(r #>> '{version_pass,packed}', 'no such table'))),
  (6, r::text)) l (nth, line) order by nth;
commit;
