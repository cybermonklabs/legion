-- 20261217062945_key_functions.up.sql — the functions that compute a row's stored key from its
-- parent's own columns: the key triggers of slice 2k's tables, and the two lookups later key slices
-- share.
--
-- A key column is set by a `before insert` row trigger from the row's parent, so no writer and no
-- older release in a rolling deploy ever writes it, and an insert that names a key is overwritten.
-- Each function computes the key from the parent's own columns (issues.project_key,
-- artifacts.project_key, agent_sessions.project_key), never from a key column a key slice adds, so a
-- child written before its parent is filled still gets its true key. store.FillKeys keys the rows
-- stored before each trigger from the same parent read.
--
-- - dispatch_keys_from_issue(<issue column>[, <second issue column>]) sets project_key to the
--   project of the issue its first argument's column names, and target_project_key to that of its
--   second's where it takes two (issue_links, check_results).
-- - dispatch_keys_from_issue_unlocked(<issue column>) sets project_key as the one above does, with
--   no lock on the issue, for search_coverage_issues alone (below).
-- - dispatch_keys_from_check_result() sets a retraction's project_key and target_project_key to its
--   result's two issues' projects, read through check_results.issue_key and check_issue_key.
-- - dispatch_keys_of_write_suggestion() sets project_key to the source's project
--   (dispatch_project_of_suggestion_source) and target_project_key to the suggested item's
--   (dispatch_project_of_item), null for an item that holds no project. Before it reads either, and
--   before its issue locks, it takes the suggested item's name lock shared (dispatch_share_item_name)
--   and the session-key lock shared on the session of each conversation file its source and its
--   target resolve through (dispatch_share_item_session_keys; plan ledger H96). The name lock comes
--   first so that a suggestion naming an issue whose insert is still open waits for that insert,
--   then takes the committed issue for key share and holds it, so a move that follows waits for the
--   suggestion and re-keys its committed row. Taken after the issue lock, the name lock would let
--   the suggestion find no issue to lock, wait, read the committed project and hold nothing, so a
--   move committing before it would leave it on the old key. The order closes no cycle: the
--   exclusive takers of a name lock (slice 4k's re-reads after an issue's insert, a project's insert,
--   and a document's insert, rename or removal) hold no committed issue row in a mode the
--   suggestion's for key share waits on: an issue's insert holds only its own uncommitted row, which
--   the suggestion's for key share cannot see; a project's insert holds no issue row; a document's
--   insert holds its issue for key share, through its foreign key's check, which conflicts with no
--   other key share, and its rename or removal takes no issue row lock; and a move
--   changes no ref_key, so it takes no name lock. Only an issue's delete that cascaded to its
--   documents would hold an issue row while it took a name lock, and no statement deletes an issue.
-- - dispatch_keys_of_word_question() keeps a row with a project keyed by that column and owns a row
--   of none: by `person:<person>`, its one party, or by `deployment`, with no party, where person is
--   null.
-- - dispatch_project_of_item(kind, id) is the project an item belongs to, read from each kind's
--   parent columns: an issue by its key; a document (kind document or artifact) by its id or its
--   ref_key, an issue's or a project's by its project_key and a conversation file by its session's
--   project; an ask and a comment by their issue, else their document; a message by its issue; a
--   block (`<owner>#<block>`) by its owner item; a component by the project its address names
--   (`<project>/<component>`); a check result by its issue. Any other kind (a value, a URL, a
--   person) holds no project, and the answer is null.
-- - dispatch_project_of_suggestion_source(source issue, source document, source ask) is a
--   suggestion's own project: its source issue's, else its source document's, else its source
--   ask's. It is the one place that rule is written, and the trigger above, store.FillKeys' fill
--   and census of write_suggestions, and the issue move's repair (20261217063010) all call it.
-- - dispatch_session_owner(session_id) is a session's project, from its own row, or else its owner
--   `session:<id>` and its parties: itself and each person session_owners ties it to.
-- - dispatch_session_of_item(item_kind, item_id) is the session of the conversation file an item
--   resolves through, as dispatch_project_of_item reads its project: a document by id or address,
--   a block of one, an ask or a comment on one with no issue project, or a block of either; null
--   for any other item. dispatch_share_item_session_keys(kinds, ids) takes the session-key lock
--   shared (pg_advisory_xact_lock_shared on hashtext('dispatch-session-key') and the session's
--   hashtext) on the sessions of those items, each once and in id order, so two writers that lock
--   two sessions take them in one order. A session's placement and tie take that lock exclusive
--   before they write their row (slice 4k's dispatch_lock_session_key), so a suggestion whose
--   source or target resolves through the session reads its key after any placement it waited on,
--   and a placement that waited on the suggestion re-keys the committed row (4k). Without it, a
--   suggestion written while its file's session is placed into a private project could commit the
--   key of a session of no project.
-- - dispatch_item_name(item_kind, item_id) is the one name a citation and the write of the item
--   it names both lock (plan ledger H96): issue:<key>; document:<address> or document:<id>, as the
--   citation names the document; document:<address> for a block, <address>#<block>; project:<KEY>
--   for a component, <KEY>/…, and for a project; null for an item named by an id made with it,
--   which no citation names before it exists. dispatch_share_item_name takes its advisory lock
--   (hashtext('dispatch-item-name') and the name's hashtext) shared. An issue's insert, a
--   document's insert, rename and removal, and a project's insert take it exclusive on what they
--   wrote before they re-read its citations (slice 4k's dispatch_lock_item_names), so a suggestion
--   and the write of the item it names commit in one order: the suggestion first, and the write's
--   re-read sees it; or the write first, and the suggestion reads the item after it.
--   store.TestASuggestionWrittenBesideItsTargetsWriteTakesItsKey holds both locks in both orders.
-- - Slice 4k calls dispatch_session_of_item, dispatch_share_item_session_keys, dispatch_item_name
--   and dispatch_share_item_name from its own citation triggers and makes none of them again, so
--   the rule for each is written once; its dispatch_share_item_targets takes the same name lock for
--   a list of items.
--
-- Each issue-keyed function but the unlocked one reads the issue it keys from `for key share`, as a
-- foreign key's check does, so a first insert and an issue's move to another project serialize. A
-- move updates project_key, a column of main's unique index issues (project_key, number)
-- (0001_init), so it takes the issue row's FOR UPDATE lock, which conflicts with FOR KEY SHARE:
-- an insert after the move reads the new project, and a move after an uncommitted insert waits for
-- it to commit, after which issues_rekey_children (20261217063010) sees the row and re-keys it.
-- Without the lock, an uncommitted insert keyed by the old project would commit after the move's
-- re-key ran and keep that key. search_coverage_issues takes the unlocked function: its rows are
-- written inside the embedding writer's own transaction (search_coverage_issue_refresh), on which
-- main holds an issue move to never wait (store.TestMeaningVectorProjectMoveRepairsConcurrentCopy),
-- so its key is kept by the move's `skip locked` re-key and the coverage recount's repair instead.
--
-- Each runs as its owner (security definer), so a key is read from the parent's true row and not
-- from what the writer's policy shows, with search_path pinned to pg_catalog, public, pg_temp, the
-- temporary schema last, so no object of the caller's temporary schema is found before the
-- catalog's or the schema's own (plan ledger H101). Each revokes
-- EXECUTE from PUBLIC, which the read login is part of, and grants it to dispatch_app
-- (store.TestNoOwnerRunFunctionIsOpenToTheReadLogin). A trigger's function is not checked for
-- EXECUTE when it fires, so every writer's insert runs it.
--
-- This makes functions. Making one takes no table lock, and nothing calls one until the key
-- migrations after this one create their triggers. Rollback is an image rollback; the functions
-- stay with the columns they fill.

create function public.dispatch_project_of_item(item_kind text, item_id text) returns text
language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  item uuid;
begin
  if item_id ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then
    item := item_id::uuid;
  end if;
  case item_kind
    when 'issue' then
      return (select i.project_key from public.issues i where i.key = item_id);
    when 'document', 'artifact' then
      if item is not null then
        return (select coalesce(a.project_key, s.project_key)
          from public.artifacts a left join public.agent_sessions s on s.id = a.session_id
          where a.id = item);
      end if;
      return (select coalesce(a.project_key, s.project_key)
        from public.artifacts a left join public.agent_sessions s on s.id = a.session_id
        where a.ref_key = item_id);
    when 'ask' then
      return (select coalesce(i.project_key, public.dispatch_project_of_item('document', k.artifact_id::text))
        from public.asks k left join public.issues i on i.key = k.issue_key
        where k.id = item);
    when 'comment' then
      return (select coalesce(i.project_key, public.dispatch_project_of_item('document', c.artifact_id::text))
        from public.comments c left join public.issues i on i.key = c.issue_key
        where c.id = item);
    when 'message' then
      return (select i.project_key
        from public.messages m join public.issues i on i.key = m.issue_key
        where m.id = item);
    when 'block', 'document_block' then
      return public.dispatch_project_of_item('document', split_part(item_id, '#', 1));
    when 'comment_block' then
      return public.dispatch_project_of_item('comment', split_part(item_id, '#', 1));
    when 'ask_block', 'ask_part' then
      return public.dispatch_project_of_item('ask', split_part(item_id, '#', 1));
    when 'message_block' then
      return public.dispatch_project_of_item('message', split_part(item_id, '#', 1));
    when 'component' then
      return (select p.key from public.projects p where p.key = split_part(item_id, '/', 1));
    when 'result', 'check_result' then
      return (select i.project_key
        from public.check_results r join public.issues i on i.key = r.issue_key
        where r.id = item);
    else
      return null;
  end case;
end $$;
revoke execute on function public.dispatch_project_of_item(text, text) from public;
grant execute on function public.dispatch_project_of_item(text, text) to dispatch_app;

create function public.dispatch_project_of_suggestion_source(source_issue_key text, source_artifact_id uuid, source_ask_id uuid) returns text
language sql stable security definer set search_path = pg_catalog, public, pg_temp
as $$
  select coalesce(
    (select i.project_key from public.issues i where i.key = $1),
    public.dispatch_project_of_item('document', $2::text),
    public.dispatch_project_of_item('ask', $3::text))
$$;
revoke execute on function public.dispatch_project_of_suggestion_source(text, uuid, uuid) from public;
grant execute on function public.dispatch_project_of_suggestion_source(text, uuid, uuid) to dispatch_app;

create function public.dispatch_session_owner(session_id text, out project_key text, out owner text, out parties text[])
language sql stable security definer set search_path = pg_catalog, public, pg_temp
as $$
  select placed.project_key,
    case when placed.project_key is null then 'session:' || $1 end,
    case when placed.project_key is null then array['session:' || $1] || array(
      select distinct 'person:' || o.login from public.session_owners o where o.session_id = $1 order by 1) end
  from (select (select a.project_key from public.agent_sessions a where a.id = $1) as project_key) placed
$$;
revoke execute on function public.dispatch_session_owner(text) from public;
grant execute on function public.dispatch_session_owner(text) to dispatch_app;

create function public.dispatch_keys_from_issue() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  written jsonb := to_jsonb(new);
begin
  select i.project_key into new.project_key from public.issues i where i.key = written ->> tg_argv[0] for key share;
  if tg_nargs > 1 then
    select i.project_key into new.target_project_key from public.issues i where i.key = written ->> tg_argv[1] for key share;
  end if;
  return new;
end $$;
revoke execute on function public.dispatch_keys_from_issue() from public;
grant execute on function public.dispatch_keys_from_issue() to dispatch_app;

create function public.dispatch_keys_from_issue_unlocked() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  written jsonb := to_jsonb(new);
begin
  new.project_key := (select i.project_key from public.issues i where i.key = written ->> tg_argv[0]);
  return new;
end $$;
revoke execute on function public.dispatch_keys_from_issue_unlocked() from public;
grant execute on function public.dispatch_keys_from_issue_unlocked() to dispatch_app;

create function public.dispatch_keys_from_check_result() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  select i.project_key into new.project_key
  from public.check_results r join public.issues i on i.key = r.issue_key
  where r.id = new.result_id
  for key share of i;
  select t.project_key into new.target_project_key
  from public.check_results r join public.issues t on t.key = r.check_issue_key
  where r.id = new.result_id
  for key share of t;
  return new;
end $$;
revoke execute on function public.dispatch_keys_from_check_result() from public;
grant execute on function public.dispatch_keys_from_check_result() to dispatch_app;

create function public.dispatch_session_of_item(item_kind text, item_id text) returns text
language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  item uuid;
begin
  if item_id ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then
    item := item_id::uuid;
  end if;
  case item_kind
    when 'document', 'artifact' then
      if item is not null then
        return (select a.session_id from public.artifacts a where a.id = item and a.project_key is null);
      end if;
      return (select a.session_id from public.artifacts a where a.ref_key = item_id and a.project_key is null);
    when 'ask' then
      return (select public.dispatch_session_of_item('document', k.artifact_id::text)
        from public.asks k left join public.issues i on i.key = k.issue_key
        where k.id = item and i.project_key is null);
    when 'comment' then
      return (select public.dispatch_session_of_item('document', c.artifact_id::text)
        from public.comments c left join public.issues i on i.key = c.issue_key
        where c.id = item and i.project_key is null);
    when 'block', 'document_block' then
      return public.dispatch_session_of_item('document', split_part(item_id, '#', 1));
    when 'comment_block' then
      return public.dispatch_session_of_item('comment', split_part(item_id, '#', 1));
    when 'ask_block', 'ask_part' then
      return public.dispatch_session_of_item('ask', split_part(item_id, '#', 1));
    else
      return null;
  end case;
end $$;
revoke execute on function public.dispatch_session_of_item(text, text) from public;
grant execute on function public.dispatch_session_of_item(text, text) to dispatch_app;

create function public.dispatch_share_item_session_keys(item_kinds text[], item_ids text[]) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  locked_session text;
begin
  for locked_session in
    select distinct s.session_id
    from unnest(item_kinds, item_ids) as i(kind, id)
    cross join lateral (select public.dispatch_session_of_item(i.kind, i.id) as session_id) s
    where s.session_id is not null
    order by s.session_id
  loop
    perform pg_advisory_xact_lock_shared(hashtext('dispatch-session-key'), hashtext(locked_session));
  end loop;
end $$;
revoke execute on function public.dispatch_share_item_session_keys(text[], text[]) from public;
grant execute on function public.dispatch_share_item_session_keys(text[], text[]) to dispatch_app;

create function public.dispatch_item_name(item_kind text, item_id text) returns text
language sql immutable security definer set search_path = pg_catalog, public, pg_temp
as $$
  select case
    when $1 = 'issue' then 'issue:' || $2
    when $1 in ('document', 'artifact') then 'document:' ||
      case when $2 ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then $2::uuid::text else $2 end
    when $1 in ('block', 'document_block') then 'document:' || split_part($2, '#', 1)
    when $1 = 'component' then 'project:' || split_part($2, '/', 1)
    when $1 = 'project' then 'project:' || $2
  end
$$;
revoke execute on function public.dispatch_item_name(text, text) from public;
grant execute on function public.dispatch_item_name(text, text) to dispatch_app;

create function public.dispatch_share_item_name(item_kind text, item_id text) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  item_name text := public.dispatch_item_name(item_kind, item_id);
begin
  if item_name is not null then
    perform pg_advisory_xact_lock_shared(hashtext('dispatch-item-name'), hashtext(item_name));
  end if;
end $$;
revoke execute on function public.dispatch_share_item_name(text, text) from public;
grant execute on function public.dispatch_share_item_name(text, text) to dispatch_app;

create function public.dispatch_keys_of_write_suggestion() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  perform public.dispatch_share_item_name(new.suggested_kind, new.suggested_id);
  perform public.dispatch_share_item_session_keys(array['document', 'ask', new.suggested_kind],
    array[new.source_artifact_id::text, new.source_ask_id::text, new.suggested_id]);
  perform 1 from public.issues i
  where i.key in (new.source_issue_key, new.suggested_issue_key,
      (select k.issue_key from public.asks k where k.id = new.source_ask_id),
      case when new.suggested_kind = 'issue' then new.suggested_id end)
  order by i.key
  for key share;
  new.project_key := public.dispatch_project_of_suggestion_source(
    new.source_issue_key, new.source_artifact_id, new.source_ask_id);
  new.target_project_key := public.dispatch_project_of_item(new.suggested_kind, new.suggested_id);
  return new;
end $$;
revoke execute on function public.dispatch_keys_of_write_suggestion() from public;
grant execute on function public.dispatch_keys_of_write_suggestion() to dispatch_app;

create function public.dispatch_keys_of_word_question() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  if new.project is not null then
    new.owner := null;
    new.parties := null;
  elsif new.person is not null then
    new.owner := 'person:' || new.person;
    new.parties := array['person:' || new.person];
  else
    new.owner := 'deployment';
    new.parties := '{}';
  end if;
  return new;
end $$;
revoke execute on function public.dispatch_keys_of_word_question() from public;
grant execute on function public.dispatch_keys_of_word_question() to dispatch_app;
