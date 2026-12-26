-- 20261226055917_comment_scope_facts.up.sql
--
-- A page of a comment list names the document each comment, and each block it quotes, resolves
-- against (refs.ScopeOf). That is decided by a walk up the replies, whose length no page bounds.
-- comment_scope_facts keeps the walk's outcome for each comment: the document it selects, whoever
-- may see that document; whom the comments it passes are reserved for; and what a reply quoting the
-- comment shows of it. comment_scope_dependencies retains consulted identities even where no row
-- exists. A stored SQL message pointer can consume a coincident reply, its displayed post and a
-- different original scope source; none can stand in for another's dependency.
--
-- Writers of the release before this one, and bare SQL, keep both: immediate triggers record what
-- a statement wrote in the transaction's own tables and take no shared lock, and the one deferred
-- settlement (kept_values_settle_now, 20261223201201) recomputes at the commit. It takes its
-- advisory guards, then the kept rows, and a comment list's watermark last. comment_list_mark used
-- to raise a watermark while its caller's statements ran, before those guards, which can deadlock
-- against a commit holding a guard, so it now records the mark and the settlement raises it.
--
-- The migration takes SHARE ROW EXCLUSIVE on the eight source tables, held to its commit. Half a
-- second makes it give up, applying nothing, where a write holds them in another order, and the
-- runner tries it again (20261213074229 says why).
set local lock_timeout = '500ms';

create table public.comment_scope_facts (
  comment_id uuid primary key,
  document_id uuid,
  author_key jsonb,
  blocked boolean not null,
  edited_at timestamptz,
  deleted_at timestamptz,
  deleted_by jsonb,
  status_projects text[] not null
);
create table public.comment_scope_dependencies (
  comment_id uuid not null,
  dependency text not null,
  primary key (comment_id, dependency)
);
create index comment_scope_dependencies_dependency on public.comment_scope_dependencies (dependency, comment_id);

create function public.comment_scope_uuid(value text) returns uuid language sql stable as $$
  select case when pg_catalog.pg_input_is_valid($1, 'uuid') then $1::uuid end
$$;

-- comment_scope_author is graphstore.AuthorKeySQL, which a trigger cannot call. The two must
-- answer alike: a reader compares this with graphstore.BoundAuthorKeySQL.
create function public.comment_scope_author(made_by jsonb) returns jsonb language sql stable as $$
  select case
    when coalesce($1->>'owner', '') <> '' then jsonb_build_object('kind', 'person', 'id', public.user_threads_login($1->>'owner'))
    when $1->>'kind' = 'user' and coalesce($1->>'id', '') <> '' then jsonb_build_object('kind', 'person', 'id', public.user_threads_login($1->>'id'))
    when coalesce($1->>'id', '') <> '' and (coalesce($1->>'kind', '') <> 'session' or $1->>'proven' = 'true')
      then jsonb_build_object('kind', coalesce($1->>'kind', ''),
                              'id', case when $1->>'kind' = 'person' then public.user_threads_login($1->>'id') else $1->>'id' end)
    when coalesce($1->>'service', '') <> '' then jsonb_build_object('kind', 'service', 'id', $1->>'service')
  end
$$;

-- comment_scope_status_projects is contracts.DispatchStatusCommentProjects: the projects a reader
-- must see to read a quote of a generated status comment.
create function public.comment_scope_status_projects(body text) returns text[] language plpgsql immutable as $$
declare
  repair constant text := 'Dispatch''s parent status rule (R24): ';
  phrases constant text[] := array['''s status change of ', ' with ', 'Dispatch removed this issue from ', 'reopened ', 'because '];
  line text;
  phrase text;
  named text;
  keys text[] := '{}';
begin
  foreach line in array pg_catalog.string_to_array(body, E'\n') loop
    if pg_catalog.starts_with(line, repair) then
      keys := keys || pg_catalog.regexp_replace(pg_catalog.substr(line, pg_catalog.length(repair) + 1), '[ ,.].*$', '');
    elsif pg_catalog.starts_with(line, '- ') then
      keys := keys || pg_catalog.split_part(pg_catalog.substr(line, 3), ' ', 1);
    elsif pg_catalog.starts_with(line, 'Dispatch ') then
      foreach phrase in array phrases loop
        if pg_catalog.strpos(line, phrase) > 0 then
          named := pg_catalog.substr(line, pg_catalog.strpos(line, phrase) + pg_catalog.length(phrase));
          keys := keys || pg_catalog.regexp_replace(named, '[ ,.].*$', '');
        end if;
      end loop;
    end if;
  end loop;
  return array(select distinct pg_catalog.split_part(k.key, '-', 1) from unnest(keys) as k(key)
                where k.key ~ '^[A-Z][A-Z0-9]{1,9}-[0-9]+$' order by 1);
end $$;

-- The transaction's debt. Being rows of temporary tables it rolls back with the savepoint that
-- wrote it. comment_hydration_due's trigger queues the settlement of a mark that comes with no
-- write of a table that has a deferred trigger of its own.
create function public.comment_hydration_tables_ready() returns void language plpgsql as $$
begin
  if pg_catalog.to_regclass('pg_temp.comment_hydration_due') is not null then
    return;
  end if;
  create temporary table comment_hydration_changed (
    identity text primary key, dependents boolean not null
  ) on commit delete rows;
  create temporary table comment_hydration_mark_seeds (
    operation text not null, item text not null, spec text not null, primary key (operation, item, spec)
  ) on commit delete rows;
  create temporary table comment_hydration_marks (
    owner_kind text not null, owner_key text not null, comment_id uuid not null,
    primary key (owner_kind, owner_key, comment_id)
  ) on commit delete rows;
  create temporary table comment_hydration_affected (id uuid primary key) on commit delete rows;
  create temporary table comment_hydration_identities (
    identity text primary key, exclusive_guard boolean not null
  ) on commit delete rows;
  create temporary table comment_hydration_due (
    singleton boolean primary key default true check (singleton)
  ) on commit delete rows;
  create constraint trigger comment_hydration_due after insert on pg_temp.comment_hydration_due
    deferrable initially deferred for each row execute function public.kept_values_settle();
  alter table pg_temp.comment_hydration_due enable always trigger comment_hydration_due;
end $$;

-- comment_hydration_schedule queues the settlement. The comment lists' storage identity cannot
-- see a session's temporary trigger, so a transaction whose own is missing or disabled is refused
-- here rather than left to commit a change no kept list learns of.
create function public.comment_hydration_schedule() returns void language plpgsql as $$
begin
  perform public.kept_values_owed_ready();
  perform pg_catalog.set_config('dispatch.comment_hydration_owed', 'on', true);
  if exists (select 1 from pg_temp.comment_hydration_due) then
    return;
  end if;
  if not exists (
    select 1 from pg_catalog.pg_trigger t
     where t.tgrelid = pg_catalog.to_regclass('pg_temp.comment_hydration_due') and t.tgname = 'comment_hydration_due'
       and t.tgenabled = 'A' and t.tgdeferrable and t.tginitdeferred
       and t.tgfoid = pg_catalog.to_regprocedure('public.kept_values_settle()')
  ) then
    raise exception 'comment hydration requires its ENABLE ALWAYS deferred settlement trigger'
      using errcode = 'object_not_in_prerequisite_state';
  end if;
  insert into pg_temp.comment_hydration_due default values;
end $$;

-- comment_list_mark_raw is comment_list_mark as 20261213074229 wrote it. Only the settlement calls
-- it, in one order of owners and comments.
create function public.comment_list_mark_raw(mark_issue_key text, mark_artifact_id uuid, mark_comment_id uuid) returns void
language plpgsql as $$
declare
  raised bigint;
begin
  if mark_issue_key is not null then
    insert into public.comment_watermarks as w (issue_key, seq)
      values (mark_issue_key, coalesce((select pg_catalog.max(m.seq) from public.comment_list_marks m where m.issue_key = mark_issue_key), 0) + 1)
      on conflict (issue_key) where issue_key is not null
      do update set seq = greatest(w.seq,
        coalesce((select pg_catalog.max(m.seq) from public.comment_list_marks m where m.issue_key = mark_issue_key), 0)) + 1
      returning w.seq into raised;
    insert into public.comment_list_marks (issue_key, comment_id, seq) values (mark_issue_key, mark_comment_id, raised)
      on conflict (issue_key, comment_id) where issue_key is not null
      do update set seq = excluded.seq;
  elsif mark_artifact_id is not null then
    insert into public.comment_watermarks as w (artifact_id, seq)
      values (mark_artifact_id, coalesce((select pg_catalog.max(m.seq) from public.comment_list_marks m where m.artifact_id = mark_artifact_id), 0) + 1)
      on conflict (artifact_id) where artifact_id is not null
      do update set seq = greatest(w.seq,
        coalesce((select pg_catalog.max(m.seq) from public.comment_list_marks m where m.artifact_id = mark_artifact_id), 0)) + 1
      returning w.seq into raised;
    insert into public.comment_list_marks (artifact_id, comment_id, seq) values (mark_artifact_id, mark_comment_id, raised)
      on conflict (artifact_id, comment_id) where artifact_id is not null
      do update set seq = excluded.seq;
  end if;
end $$;

create or replace function public.comment_list_mark(mark_issue_key text, mark_artifact_id uuid, mark_comment_id uuid) returns void
language plpgsql as $$
begin
  if mark_comment_id is null or (mark_issue_key is null and mark_artifact_id is null) then
    return;
  end if;
  perform public.comment_hydration_tables_ready();
  insert into pg_temp.comment_hydration_marks (owner_kind, owner_key, comment_id)
    values (case when mark_issue_key is not null then 'issue' else 'artifact' end,
            coalesce(mark_issue_key, mark_artifact_id::text), mark_comment_id)
    on conflict do nothing;
  if coalesce(pg_catalog.current_setting('dispatch.comment_hydration_discovering', true), '') <> 'on' then
    perform public.comment_hydration_schedule();
  end if;
end $$;

-- comment_hydration_expand_marks adds every comment the recorded writes reach, by the closures of
-- 20261221224053, which now record their marks.
create function public.comment_hydration_expand_marks() returns void language plpgsql as $$
declare
  seed record;
  held record;
begin
  perform pg_catalog.set_config('dispatch.comment_hydration_discovering', 'on', true);
  perform public.comment_list_mark_scope(array(select s.item::uuid from pg_temp.comment_hydration_mark_seeds s where s.operation = 'scope'));
  perform public.comment_list_mark_below(array(select s.item::uuid from pg_temp.comment_hydration_mark_seeds s where s.operation = 'below'));
  for seed in
    select s.operation, s.item, s.spec from pg_temp.comment_hydration_mark_seeds s where s.operation not in ('scope', 'below')
  loop
    if seed.operation = 'document' then
      perform public.comment_list_mark_document(seed.item::uuid, nullif(seed.spec, ''));
    elsif seed.operation = 'address' then
      for held in select a.id, a.issue_key, a.is_primary from public.artifacts a where a.ref_key = seed.item loop
        perform public.comment_list_mark_document(held.id, case when held.is_primary then held.issue_key end);
      end loop;
    else
      for held in select c.issue_key, c.artifact_id, c.id from public.comments c
                   where seed.operation = 'every' or c.id = public.comment_scope_uuid(seed.item) loop
        perform public.comment_list_mark(held.issue_key, held.artifact_id, held.id);
      end loop;
    end if;
  end loop;
  perform pg_catalog.set_config('dispatch.comment_hydration_discovering', '', true);
end $$;

create function public.comment_hydration_quote_dependencies(of_comment uuid) returns text[]
language sql stable as $$
  select coalesce(array_agg(distinct consulted.identity) filter (where consulted.identity is not null), '{}'::text[])
    from public.comments c
    left join public.messages r on r.id = c.id
    left join public.message_blocks b on b.node_id = r.replies_to_block
    left join public.messages source on source.id = public.comment_quoted_item(c.replies_to_block)
    left join public.artifacts document on document.issue_key = source.issue_key and document.is_primary
    cross join lateral (values
      ('message/' || c.id::text),
      ('message/' || public.comment_quoted_item(c.replies_to_block)::text),
      ('message_block/' || r.replies_to_block),
      ('message/' || b.message_id::text),
      ('spec/' || source.issue_key),
      ('artifact/' || document.id::text)
    ) consulted (identity)
   where c.id = $1 and pg_catalog.starts_with(c.replies_to_block, 'message/')
$$;

-- comment_hydration_discover reads the marks to raise, the comments whose facts to recompute,
-- and the identities the recompute reads or writes: exclusive for what the transaction changed
-- and the facts it writes, shared for what a walk only passes. The temporary tables have no
-- planner statistics, so arrays bound permanent-table reads to the ids actually recorded.
create function public.comment_hydration_discover(exclusive_facts boolean) returns void language plpgsql as $$
declare
  changed record;
  changed_message_id uuid;
  all_comments boolean;
  dependent_names text[];
  affected_ids uuid[];
  climbed_ids uuid[];
  frontier_ids uuid[];
  parent_ids uuid[];
  ask_ids uuid[];
  quoted_ids uuid[];
begin
  perform public.comment_hydration_expand_marks();
  select exists (select 1 from pg_temp.comment_hydration_changed c where c.identity = '*') into all_comments;
  select coalesce(array_agg(c.identity) filter (where c.dependents), '{}'::text[])
    into dependent_names from pg_temp.comment_hydration_changed c;
  delete from pg_temp.comment_hydration_affected;
  insert into pg_temp.comment_hydration_affected (id)
    select public.comment_scope_uuid(pg_catalog.split_part(c.identity, '/', 2)) from pg_temp.comment_hydration_changed c
     where pg_catalog.starts_with(c.identity, 'comment/')
    union
    select d.comment_id from public.comment_scope_dependencies d where d.dependency = any(dependent_names);
  for changed in
    select c.identity from pg_temp.comment_hydration_changed c
     where pg_catalog.starts_with(c.identity, 'message/') or pg_catalog.starts_with(c.identity, 'message_block/')
  loop
    if pg_catalog.starts_with(changed.identity, 'message/') then
      changed_message_id := public.comment_scope_uuid(pg_catalog.substr(changed.identity, 9));
      insert into pg_temp.comment_hydration_affected (id)
        select c.id from public.comments c where c.id = changed_message_id and pg_catalog.starts_with(c.replies_to_block, 'message/')
        union
        select c.id from public.comments c
         where c.replies_to_block is not null and public.comment_quoted_item(c.replies_to_block) = changed_message_id
           and pg_catalog.starts_with(c.replies_to_block, 'message/')
        union
        select c.id from public.message_blocks b
          join public.messages r on r.replies_to_block = b.node_id
          join public.comments c on c.id = r.id
         where b.message_id = changed_message_id and pg_catalog.starts_with(c.replies_to_block, 'message/')
        on conflict do nothing;
    else
      insert into pg_temp.comment_hydration_affected (id)
        select c.id from public.messages r join public.comments c on c.id = r.id
         where r.replies_to_block = pg_catalog.substr(changed.identity, 15)
           and pg_catalog.starts_with(c.replies_to_block, 'message/')
        on conflict do nothing;
    end if;
  end loop;
  if all_comments then
    insert into pg_temp.comment_hydration_affected (id)
      select f.comment_id from public.comment_scope_facts f union select c.id from public.comments c
      on conflict do nothing;
  end if;
  select coalesce(array_agg(a.id), '{}'::uuid[]) into affected_ids from pg_temp.comment_hydration_affected a;
  if exclusive_facts then
    insert into pg_temp.comment_hydration_marks (owner_kind, owner_key, comment_id)
      select case when c.issue_key is not null then 'issue' else 'artifact' end,
             coalesce(c.issue_key, c.artifact_id::text), c.id
        from public.comments c where c.id = any(affected_ids)
      on conflict do nothing;
  end if;

  climbed_ids := affected_ids;
  if not all_comments then
    frontier_ids := affected_ids;
    loop
      select coalesce(array_agg(distinct c.reply_to), '{}'::uuid[]) into parent_ids
        from public.comments c where c.id = any(frontier_ids) and c.reply_to is not null
          and not (c.reply_to = any(climbed_ids));
      exit when pg_catalog.cardinality(parent_ids) = 0;
      climbed_ids := climbed_ids || parent_ids;
      frontier_ids := parent_ids;
    end loop;
  end if;
  select coalesce(array_agg(distinct c.ask_id) filter (where c.ask_id is not null), '{}'::uuid[]),
         coalesce(array_agg(distinct public.comment_quoted_item(c.replies_to_block))
                    filter (where c.replies_to_block is not null), '{}'::uuid[])
    into ask_ids, quoted_ids from public.comments c where c.id = any(climbed_ids);
  ask_ids := ask_ids || quoted_ids;

  delete from pg_temp.comment_hydration_identities;
  with nodes as materialized (
    select c.ask_id, c.issue_key, coalesce(public.comment_scope_uuid(c.anchor->>'artifact_id'), c.artifact_id) as artifact_id,
           pg_catalog.split_part(c.replies_to_block, '#', 1) as quoted
      from public.comments c where c.id = any(climbed_ids)
  ), asked as materialized (
    select k.issue_key, coalesce(k.block_artifact_id, public.comment_scope_uuid(k.anchor->>'artifact_id'), k.artifact_id) as artifact_id
      from public.asks k where k.id = any(ask_ids)
  ), named (identity, exclusive_guard) as (
    select c.identity, exclusive_facts from pg_temp.comment_hydration_changed c
    union all select 'comment/' || a.id::text, exclusive_facts from unnest(affected_ids) a (id)
    union all select 'comment/' || climbed.id::text, false from unnest(climbed_ids) climbed (id)
    union all select 'ask/' || n.ask_id::text, false from nodes n
    union all select n.quoted, false from nodes n
    union all select d.dependency, false from public.comment_scope_dependencies d where d.comment_id = any(affected_ids)
    union all select quoted.dependency, false from unnest(affected_ids) a (id)
      cross join lateral unnest(public.comment_hydration_quote_dependencies(a.id)) quoted (dependency)
    union all select 'artifact/' || held.artifact_id::text, false
      from (select n.artifact_id from nodes n union select asked.artifact_id from asked) held
    union all select 'spec/' || held.issue_key, false
      from (select n.issue_key from nodes n union select asked.issue_key from asked
            union select m.issue_key from public.messages m where m.id = any(quoted_ids)) held
  )
  insert into pg_temp.comment_hydration_identities (identity, exclusive_guard)
    select named.identity, bool_or(named.exclusive_guard) from named where named.identity is not null group by named.identity;
end $$;

-- comment_hydration_acquire takes the guards of every identity discovery names, one of 256
-- advisory stripes each, in ascending order. Two writers whose changes meet at a comment, an ask, a
-- document or an issue's spec, one no row holds yet among them, share its stripe, so the later
-- recompute reads what the earlier committed. Discovery runs again under the guards on a fresh
-- snapshot, and where it names more, or needs a shared stripe exclusive, the attempt's guards are
-- released with its subtransaction and the larger set taken from the lowest stripe: a stripe is
-- never raised in place. The set only grows, so this ends. It locks no source row.
create function public.comment_hydration_acquire(exclusive_facts boolean) returns void language plpgsql as $$
declare
  guard_class constant integer := pg_catalog.hashtext('dispatch-comment-hydration');
  held_stripes integer[] := '{}';
  held_exclusive boolean[] := '{}';
  next_stripes integer[];
  next_exclusive boolean[];
  holding boolean;
begin
  if pg_catalog.current_setting('transaction_isolation') <> 'read committed' then
    raise exception
      'comment hydration settles only under READ COMMITTED isolation (got %): under a fixed snapshot its discovery would miss a change committed while it waited on a guard',
      pg_catalog.current_setting('transaction_isolation')
      using errcode = 'object_not_in_prerequisite_state';
  end if;
  loop
    begin
      for stripe_index in 1 .. pg_catalog.cardinality(held_stripes) loop
        if held_exclusive[stripe_index] then
          perform pg_catalog.pg_advisory_xact_lock(guard_class, held_stripes[stripe_index]);
        else
          perform pg_catalog.pg_advisory_xact_lock_shared(guard_class, held_stripes[stripe_index]);
        end if;
      end loop;
      perform public.comment_hydration_discover(exclusive_facts);
      with wanted (stripe, exclusive_guard) as (
        select held.stripe, held.exclusive_guard from unnest(held_stripes, held_exclusive) as held (stripe, exclusive_guard)
        union all
        select (pg_catalog.hashtextextended(i.identity, 0) & 255)::integer, i.exclusive_guard from pg_temp.comment_hydration_identities i
        union all
        select all_stripes.stripe, true from generate_series(0, 255) as all_stripes (stripe)
         where exists (select 1 from pg_temp.comment_hydration_changed c where c.identity = '*')
      ), merged as (
        select wanted.stripe, bool_or(wanted.exclusive_guard) as exclusive_guard from wanted group by wanted.stripe
      )
      select coalesce(array_agg(merged.stripe order by merged.stripe), '{}'),
             coalesce(array_agg(merged.exclusive_guard order by merged.stripe), '{}')
        into next_stripes, next_exclusive from merged;
      exit when next_stripes = held_stripes and next_exclusive = held_exclusive;
      holding := pg_catalog.cardinality(held_stripes) > 0;
      held_stripes := next_stripes;
      held_exclusive := next_exclusive;
      if holding then
        raise exception 'the comment hydration guards grew' using errcode = 'CHG01';
      end if;
    exception when sqlstate 'CHG01' then
      null;
    end;
  end loop;
end $$;

create function public.comment_hydration_guard() returns void language plpgsql as $$
begin
  perform public.comment_hydration_acquire(true);
end $$;

-- comment_scope_own is refs.commentOwnScopeOf of one comment, whoever may see the document, with
-- the ask and the spec it consulted.
create function public.comment_scope_own(of_comment uuid) returns table (document_id uuid, dependencies text[])
language sql stable as $$
  select coalesce(own.document_id, k.block_artifact_id, public.comment_scope_uuid(k.anchor->>'artifact_id'), k.artifact_id,
                  (select a.id from public.artifacts a where a.issue_key = k.issue_key and a.is_primary)),
         case when own.document_id is null and c.ask_id is not null then
           array['ask/' || c.ask_id::text] ||
           case when k.issue_key is not null
                 and coalesce(k.block_artifact_id, public.comment_scope_uuid(k.anchor->>'artifact_id'), k.artifact_id) is null
                then array['spec/' || k.issue_key] else '{}'::text[] end
         else '{}'::text[] end
    from public.comments c
    cross join lateral (select coalesce(public.comment_scope_uuid(c.anchor->>'artifact_id'), c.artifact_id) as document_id) own
    left join public.asks k on k.id = c.ask_id
   where c.id = $1
$$;

-- comment_scope_walk is refs.commentScopeWalk of each of seeds for no reader in particular: it
-- answers every step, and the deepest of a seed is its outcome. author_key and blocked are the
-- condition the comments passed set on a reader: none, one author, or an author no reader can be.
create function public.comment_scope_walk(seeds uuid[]) returns table (
  start_id uuid, depth integer, document_id uuid, author_key jsonb, blocked boolean, dependencies text[]
) language sql stable as $$
  with recursive walk (start_id, depth, document_id, author_key, blocked, dependencies, issue_key, reply_to, path) as (
    select c.id, 1, own.document_id, reserved.author_key, reserved.held and reserved.author_key is null,
           array['comment/' || c.id::text] || own.dependencies, c.issue_key, c.reply_to, array[c.id]
      from public.comments c
      cross join lateral public.comment_scope_own(c.id) own
      cross join lateral (
        select node.made_by is not null as held, public.comment_scope_author(node.made_by) as author_key
          from (values (true)) one (present)
          left join public.graph_nodes node on node.kind = 'comment' and node.id = c.id::text and node.visibility = 'author'
      ) reserved
     where c.id = any($1)
    union all
    select w.start_id, w.depth + 1, own.document_id, coalesce(w.author_key, reserved.author_key),
           w.blocked or (reserved.held and reserved.author_key is null) or coalesce(w.author_key <> reserved.author_key, false),
           w.dependencies || ('comment/' || c.id::text) || own.dependencies, c.issue_key, c.reply_to, w.path || c.id
      from walk w
      join public.comments c on c.id = w.reply_to
      cross join lateral public.comment_scope_own(c.id) own
      cross join lateral (
        select node.made_by is not null as held, public.comment_scope_author(node.made_by) as author_key
          from (values (true)) one (present)
          left join public.graph_nodes node on node.kind = 'comment' and node.id = c.id::text and node.visibility = 'author'
      ) reserved
     where w.document_id is null and not (w.reply_to = any(w.path))
  )
  select w.start_id, w.depth,
         case when w.document_id is null and w.reply_to is null
              then (select a.id from public.artifacts a where a.issue_key = w.issue_key and a.is_primary)
              else w.document_id end,
         w.author_key, w.blocked,
         w.dependencies || case when w.document_id is not null then '{}'::text[]
                                when w.reply_to is not null then array['comment/' || w.reply_to::text]
                                when w.issue_key is not null then array['spec/' || w.issue_key]
                                else '{}'::text[] end
    from walk w
$$;

create function public.comment_hydration_refresh() returns void language plpgsql as $$
declare
  fact record;
  affected_ids uuid[];
  missing_ids uuid[];
begin
  select coalesce(array_agg(a.id), '{}'::uuid[]) into affected_ids from pg_temp.comment_hydration_affected a;
  select array(
    select id from unnest(affected_ids) a (id)
    except
    select c.id from public.comments c where c.id = any(affected_ids)
  ) into missing_ids;
  delete from public.comment_scope_dependencies d where d.comment_id = any(missing_ids);
  delete from public.comment_scope_facts f where f.comment_id = any(missing_ids);
  for fact in
    with source as materialized (
      select c.id, c.author, c.body, c.edited_at, c.deleted_at, c.deleted_by
        from public.comments c where c.id = any(affected_ids)
    ), outcome as (
      select distinct on (w.start_id) w.start_id, w.document_id, w.author_key, w.blocked, w.dependencies
        from public.comment_scope_walk(affected_ids) w
       order by w.start_id, w.depth desc
    )
    select c.id, o.document_id, o.author_key, o.blocked,
           o.dependencies || public.comment_hydration_quote_dependencies(c.id) as dependencies,
           c.edited_at, c.deleted_at, c.deleted_by,
           case when c.author->>'kind' = 'system' and c.author->>'id' = 'parent-status-rule'
                then public.comment_scope_status_projects(c.body) else '{}'::text[] end as status_projects
      from outcome o join source c on c.id = o.start_id
     order by c.id
  loop
    insert into public.comment_scope_facts as kept
        (comment_id, document_id, author_key, blocked, edited_at, deleted_at, deleted_by, status_projects)
      values (fact.id, fact.document_id, fact.author_key, fact.blocked, fact.edited_at, fact.deleted_at, fact.deleted_by, fact.status_projects)
      on conflict (comment_id) do update
        set document_id = excluded.document_id, author_key = excluded.author_key, blocked = excluded.blocked,
            edited_at = excluded.edited_at, deleted_at = excluded.deleted_at, deleted_by = excluded.deleted_by,
            status_projects = excluded.status_projects
        where (kept.document_id, kept.author_key, kept.blocked, kept.edited_at, kept.deleted_at, kept.deleted_by, kept.status_projects)
              is distinct from (excluded.document_id, excluded.author_key, excluded.blocked, excluded.edited_at,
                                excluded.deleted_at, excluded.deleted_by, excluded.status_projects);
    delete from public.comment_scope_dependencies d where d.comment_id = fact.id and d.dependency <> all(fact.dependencies);
    insert into public.comment_scope_dependencies (comment_id, dependency)
      select distinct fact.id, consulted.dependency from unnest(fact.dependencies) as consulted (dependency)
      on conflict do nothing;
  end loop;
end $$;

create function public.comment_hydration_settle() returns void language plpgsql as $$
declare
  mark record;
begin
  perform public.comment_hydration_refresh();
  for mark in select m.owner_kind, m.owner_key, m.comment_id from pg_temp.comment_hydration_marks m
               order by m.owner_kind, m.owner_key, m.comment_id loop
    perform public.comment_list_mark_raw(case when mark.owner_kind = 'issue' then mark.owner_key end,
                                         case when mark.owner_kind = 'artifact' then mark.owner_key::uuid end, mark.comment_id);
  end loop;
  delete from pg_temp.comment_hydration_marks;
  delete from pg_temp.comment_hydration_mark_seeds;
  delete from pg_temp.comment_hydration_changed;
  delete from pg_temp.comment_hydration_due;
  perform pg_catalog.set_config('dispatch.comment_hydration_owed', '', true);
end $$;

-- comment_hydration_change records that identity moved, and whether the comments whose walks
-- consulted it must be recomputed. A later record never takes that back.
create function public.comment_hydration_change(changed_identity text, reaches_dependents boolean) returns void language plpgsql as $$
begin
  insert into pg_temp.comment_hydration_changed as recorded (identity, dependents)
    values (changed_identity, reaches_dependents)
    on conflict (identity) do update set dependents = true where excluded.dependents and not recorded.dependents;
end $$;

create function public.comment_hydration_reach(seed_operation text, seed_item text, seed_spec text) returns void language plpgsql as $$
begin
  insert into pg_temp.comment_hydration_mark_seeds (operation, item, spec)
    values (seed_operation, seed_item, coalesce(seed_spec, '')) on conflict do nothing;
end $$;

-- comment_hydration_collect records a source write as the statement makes it, under the names it
-- had and has, since the settlement cannot read a row the transaction deleted or moved.
create function public.comment_hydration_collect() returns trigger language plpgsql as $$
declare
  old_row jsonb;
  new_row jsonb;
  written jsonb;
  structural boolean;
  held record;
begin
  if tg_op = 'TRUNCATE' then
    perform public.comment_hydration_tables_ready();
    perform public.comment_hydration_change('*', true);
    perform public.comment_hydration_reach('every', '', '');
    if tg_table_name = 'comments' then
      insert into pg_temp.comment_hydration_marks (owner_kind, owner_key, comment_id)
        select case when c.issue_key is not null then 'issue' else 'artifact' end,
               coalesce(c.issue_key, c.artifact_id::text), c.id from public.comments c
        on conflict do nothing;
    end if;
    perform public.comment_hydration_schedule();
    return null;
  end if;
  if tg_op <> 'INSERT' then
    old_row := to_jsonb(old);
  end if;
  if tg_op <> 'DELETE' then
    new_row := to_jsonb(new);
  end if;
  structural := (old_row->'id', old_row->'reply_to', old_row->'ask_id', old_row->'artifact_id', old_row->'block_artifact_id',
                 old_row->'issue_key', old_row->'anchor'->'artifact_id', old_row->'ref_key', old_row->'is_primary',
                 old_row->'kind', old_row->'visibility', old_row->'made_by')
    is distinct from (new_row->'id', new_row->'reply_to', new_row->'ask_id', new_row->'artifact_id', new_row->'block_artifact_id',
                      new_row->'issue_key', new_row->'anchor'->'artifact_id', new_row->'ref_key', new_row->'is_primary',
                      new_row->'kind', new_row->'visibility', new_row->'made_by');
  if not structural and tg_table_name in ('asks', 'artifacts', 'graph_nodes') then
    return null;
  end if;
  if not structural and tg_table_name = 'messages'
    and (old_row->'replies_to_block', old_row->'replies_to_quote', old_row->'replies_to_occurrence',
         old_row->'edited_at', old_row->'deleted_at', old_row->'deleted_by')
        is not distinct from
        (new_row->'replies_to_block', new_row->'replies_to_quote', new_row->'replies_to_occurrence',
         new_row->'edited_at', new_row->'deleted_at', new_row->'deleted_by') then
    return null;
  end if;
  if tg_table_name = 'message_blocks'
    and (old_row->'message_id', old_row->'node_id', old_row->'block_id', old_row->'excerpt', old_row->'position')
        is not distinct from
        (new_row->'message_id', new_row->'node_id', new_row->'block_id', new_row->'excerpt', new_row->'position') then
    return null;
  end if;
  perform public.comment_hydration_tables_ready();
  foreach written in array array[old_row, new_row] loop
    continue when written is null;
    if tg_table_name = 'comments' then
      insert into pg_temp.comment_hydration_marks (owner_kind, owner_key, comment_id)
        values (case when written->>'issue_key' is not null then 'issue' else 'artifact' end,
                coalesce(written->>'issue_key', written->>'artifact_id'), (written->>'id')::uuid)
        on conflict do nothing;
      perform public.comment_hydration_change('comment/' || (written->>'id'), structural);
      if structural then
        perform public.comment_hydration_reach('below', written->>'id', '');
      end if;
    elsif tg_table_name in ('comment_mentions', 'comment_deliveries') then
      perform public.comment_hydration_reach('comment', written->>'comment_id', '');
    elsif tg_table_name = 'asks' then
      perform public.comment_hydration_change('ask/' || (written->>'id'), true);
      perform public.comment_hydration_reach('below', written->>'id', '');
    elsif tg_table_name = 'messages' then
      perform public.comment_hydration_change('message/' || (written->>'id'), true);
      perform public.comment_hydration_reach('below', written->>'id', '');
    elsif tg_table_name = 'message_blocks' then
      perform public.comment_hydration_change('message_block/' || (written->>'node_id'), true);
      perform public.comment_hydration_change('message/' || (written->>'message_id'), true);
    elsif tg_table_name = 'artifacts' then
      perform public.comment_hydration_change('artifact/' || (written->>'id'), false);
      if (written->>'is_primary')::boolean and written->>'issue_key' is not null then
        perform public.comment_hydration_change('spec/' || (written->>'issue_key'), true);
        perform public.comment_hydration_reach('document', written->>'id', written->>'issue_key');
      else
        perform public.comment_hydration_reach('document', written->>'id', '');
      end if;
    elsif written->>'kind' = 'artifact' then
      perform public.comment_hydration_reach('address', written->>'id', '');
      for held in select a.id, a.issue_key, a.is_primary from public.artifacts a where a.ref_key = written->>'id' loop
        perform public.comment_hydration_change('artifact/' || held.id::text, false);
        if held.is_primary and held.issue_key is not null then
          perform public.comment_hydration_change('spec/' || held.issue_key, false);
        end if;
      end loop;
    elsif written->>'kind' in ('ask', 'comment', 'message') and public.comment_scope_uuid(written->>'id') is not null then
      perform public.comment_hydration_change((written->>'kind') || '/' || public.comment_scope_uuid(written->>'id')::text,
                                              written->>'kind' in ('comment', 'message'));
      perform public.comment_hydration_reach(case when written->>'kind' = 'comment' then 'scope' else 'below' end, written->>'id', '');
    end if;
  end loop;
  perform public.comment_hydration_schedule();
  return null;
end $$;

-- The deferred triggers of 20261106020619 and 20261221224053 keep their names, which a pod of the
-- release before this one reads its kept lists' storage by. What they used to read at the commit is
-- recorded by then, so each only settles it, and none finds another list once a watermark is held.
create or replace function public.comments_watermark() returns trigger language plpgsql as $$
begin
  perform public.kept_values_settle_now();
  return null;
end $$;
create or replace function public.comment_side_table_watermark() returns trigger language plpgsql as $$
begin
  perform public.kept_values_settle_now();
  return null;
end $$;
create or replace function public.comments_scope_marks() returns trigger language plpgsql as $$
begin
  perform public.kept_values_settle_now();
  return null;
end $$;
create or replace function public.asks_scope_marks() returns trigger language plpgsql as $$
begin
  perform public.kept_values_settle_now();
  return null;
end $$;
create or replace function public.messages_scope_marks() returns trigger language plpgsql as $$
begin
  perform public.kept_values_settle_now();
  return null;
end $$;
create or replace function public.artifacts_scope_marks() returns trigger language plpgsql as $$
begin
  perform public.kept_values_settle_now();
  return null;
end $$;
create or replace function public.graph_nodes_scope_marks() returns trigger language plpgsql as $$
begin
  perform public.kept_values_settle_now();
  return null;
end $$;

create trigger comments_hydration_collect after insert or update or delete on public.comments
  for each row execute function public.comment_hydration_collect();
create trigger comment_mentions_hydration_collect after insert or update or delete on public.comment_mentions
  for each row execute function public.comment_hydration_collect();
create trigger comment_deliveries_hydration_collect after insert or update or delete on public.comment_deliveries
  for each row execute function public.comment_hydration_collect();
create trigger asks_hydration_collect after insert or update or delete on public.asks
  for each row execute function public.comment_hydration_collect();
create trigger messages_hydration_collect after insert or update or delete on public.messages
  for each row execute function public.comment_hydration_collect();
create trigger message_blocks_hydration_collect after insert or update or delete on public.message_blocks
  for each row execute function public.comment_hydration_collect();
create trigger artifacts_hydration_collect after insert or update or delete on public.artifacts
  for each row execute function public.comment_hydration_collect();
create trigger graph_nodes_hydration_collect_insert after insert on public.graph_nodes for each row
  when (new.kind in ('artifact', 'ask', 'comment', 'message') and new.visibility <> 'project')
  execute function public.comment_hydration_collect();
create trigger graph_nodes_hydration_collect_delete after delete on public.graph_nodes for each row
  when (old.kind in ('artifact', 'ask', 'comment', 'message') and old.visibility <> 'project')
  execute function public.comment_hydration_collect();
create trigger graph_nodes_hydration_collect_update after update on public.graph_nodes for each row
  when ((old.kind in ('artifact', 'ask', 'comment', 'message') or new.kind in ('artifact', 'ask', 'comment', 'message'))
    and (old.visibility is distinct from new.visibility or old.made_by is distinct from new.made_by
      or old.kind is distinct from new.kind or old.id is distinct from new.id))
  execute function public.comment_hydration_collect();
create trigger comments_hydration_truncate before truncate on public.comments
  for each statement execute function public.comment_hydration_collect();
create trigger asks_hydration_truncate after truncate on public.asks
  for each statement execute function public.comment_hydration_collect();
create trigger messages_hydration_truncate after truncate on public.messages
  for each statement execute function public.comment_hydration_collect();
create trigger message_blocks_hydration_truncate after truncate on public.message_blocks
  for each statement execute function public.comment_hydration_collect();
create trigger artifacts_hydration_truncate after truncate on public.artifacts
  for each statement execute function public.comment_hydration_collect();
create trigger graph_nodes_hydration_truncate after truncate on public.graph_nodes
  for each statement execute function public.comment_hydration_collect();

alter table public.comments enable always trigger comments_hydration_collect;
alter table public.comment_mentions enable always trigger comment_mentions_hydration_collect;
alter table public.comment_deliveries enable always trigger comment_deliveries_hydration_collect;
alter table public.asks enable always trigger asks_hydration_collect;
alter table public.messages enable always trigger messages_hydration_collect;
alter table public.message_blocks enable always trigger message_blocks_hydration_collect;
alter table public.artifacts enable always trigger artifacts_hydration_collect;
alter table public.graph_nodes enable always trigger graph_nodes_hydration_collect_insert;
alter table public.graph_nodes enable always trigger graph_nodes_hydration_collect_delete;
alter table public.graph_nodes enable always trigger graph_nodes_hydration_collect_update;
alter table public.comments enable always trigger comments_hydration_truncate;
alter table public.asks enable always trigger asks_hydration_truncate;
alter table public.messages enable always trigger messages_hydration_truncate;
alter table public.message_blocks enable always trigger message_blocks_hydration_truncate;
alter table public.artifacts enable always trigger artifacts_hydration_truncate;
alter table public.graph_nodes enable always trigger graph_nodes_hydration_truncate;
