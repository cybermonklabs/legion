create function public.dispatch_rekey_ask_children(ask_ids uuid[])
returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  update public.answer_agreements g set project_key = k.project_key, owner = k.owner, parties = k.parties
    from public.answer_agreements m
    cross join lateral public.dispatch_agreement_owner(m.ask_id, m.answer_event_id, m.login) k
    where m.ask_id = any(ask_ids) and (g.login, g.answer_event_id) = (m.login, m.answer_event_id)
      and (g.project_key, g.owner, g.parties) is distinct from (k.project_key, k.owner, k.parties);
  update public.ask_block_refs t set project_key = a.project_key, owner = a.owner, parties = a.parties
    from public.asks a where a.id = any(ask_ids) and t.ask_id = a.id
      and (t.project_key, t.owner, t.parties) is distinct from (a.project_key, a.owner, a.parties);
  update public.ask_block_state t set project_key = a.project_key, owner = a.owner, parties = a.parties
    from public.asks a where a.id = any(ask_ids) and t.ask_id = a.id
      and (t.project_key, t.owner, t.parties) is distinct from (a.project_key, a.owner, a.parties);
  update public.ask_block_texts t set project_key = a.project_key, owner = a.owner, parties = a.parties
    from public.asks a where a.id = any(ask_ids) and t.ask_id = a.id
      and (t.project_key, t.owner, t.parties) is distinct from (a.project_key, a.owner, a.parties);
  update public.ask_blocks t set project_key = a.project_key, owner = a.owner, parties = a.parties
    from public.asks a where a.id = any(ask_ids) and t.ask_id = a.id
      and (t.project_key, t.owner, t.parties) is distinct from (a.project_key, a.owner, a.parties);
  update public.ask_followers t set project_key = a.project_key, owner = a.owner, parties = a.parties
    from public.asks a where a.id = any(ask_ids) and t.ask_id = a.id
      and (t.project_key, t.owner, t.parties) is distinct from (a.project_key, a.owner, a.parties);
  update public.ask_rewrites t set project_key = a.project_key, owner = a.owner, parties = a.parties
    from public.asks a where a.id = any(ask_ids) and t.ask_id = a.id
      and (t.project_key, t.owner, t.parties) is distinct from (a.project_key, a.owner, a.parties);
  update public.user_ask_snooze t set project_key = a.project_key, owner = a.owner, parties = a.parties
    from public.asks a where a.id = any(ask_ids) and t.ask_id = a.id
      and (t.project_key, t.owner, t.parties) is distinct from (a.project_key, a.owner, a.parties);
  update public.definitions t set project = a.project_key, owner = a.owner, parties = a.parties
    from public.asks a where a.id = any(ask_ids) and t.ask_id = a.id
      and (t.project, t.owner, t.parties) is distinct from (a.project_key, a.owner, a.parties);
end $$;
revoke execute on function public.dispatch_rekey_ask_children(uuid[]) from public;
grant execute on function public.dispatch_rekey_ask_children(uuid[]) to dispatch_app;

create function public.dispatch_rekey_ask_party_children() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  perform public.dispatch_rekey_ask_children(array[new.id]);
  return null;
end $$;
revoke execute on function public.dispatch_rekey_ask_party_children() from public;
grant execute on function public.dispatch_rekey_ask_party_children() to dispatch_app;

create function public.dispatch_rekey_item_rows(item_issue text, document uuid, key_project text, key_owner text, key_parties text[])
returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  ask_ids uuid[];
  comment_ids uuid[];
begin
  if item_issue is not null then
    select array_agg(a.id) into ask_ids from public.asks a where a.issue_key = item_issue;
    select array_agg(c.id) into comment_ids from public.comments c where c.issue_key = item_issue;
  else
    select array_agg(a.id) into ask_ids from public.asks a where a.artifact_id = document and a.issue_key is null;
    select array_agg(c.id) into comment_ids from public.comments c where c.artifact_id = document and c.issue_key is null;
  end if;
  -- Old writers hold the post row when they enqueue search terms or block indexing.
  -- Wait on that row first, so a later statement sees any rows their commit adds.
  update public.asks a set project_key = key_project, owner = key_owner,
      parties = public.dispatch_item_parties(key_parties, a.author, array[a.asked_of, a.answer->>'user'])
    where a.id = any(ask_ids) and (a.project_key, a.owner, a.parties) is distinct from
      (key_project, key_owner, public.dispatch_item_parties(key_parties, a.author, array[a.asked_of, a.answer->>'user']));
  update public.comments c set project_key = key_project, owner = key_owner,
      parties = public.dispatch_item_parties(key_parties, c.author, null)
    where c.id = any(comment_ids) and (c.project_key, c.owner, c.parties) is distinct from
      (key_project, key_owner, public.dispatch_item_parties(key_parties, c.author, null));
  perform public.dispatch_rekey_ask_children(ask_ids);
  update public.comment_block_refs t set project_key = c.project_key, owner = c.owner, parties = c.parties
    from public.comments c where c.id = any(comment_ids) and t.comment_id = c.id
      and (t.project_key, t.owner, t.parties) is distinct from (c.project_key, c.owner, c.parties);
  update public.comment_block_state t set project_key = c.project_key, owner = c.owner, parties = c.parties
    from public.comments c where c.id = any(comment_ids) and t.comment_id = c.id
      and (t.project_key, t.owner, t.parties) is distinct from (c.project_key, c.owner, c.parties);
  update public.comment_block_texts t set project_key = c.project_key, owner = c.owner, parties = c.parties
    from public.comments c where c.id = any(comment_ids) and t.comment_id = c.id
      and (t.project_key, t.owner, t.parties) is distinct from (c.project_key, c.owner, c.parties);
  update public.comment_blocks t set project_key = c.project_key, owner = c.owner, parties = c.parties
    from public.comments c where c.id = any(comment_ids) and t.comment_id = c.id
      and (t.project_key, t.owner, t.parties) is distinct from (c.project_key, c.owner, c.parties);
  update public.comment_deliveries t set project_key = c.project_key, owner = c.owner, parties = c.parties
    from public.comments c where c.id = any(comment_ids) and t.comment_id = c.id
      and (t.project_key, t.owner, t.parties) is distinct from (c.project_key, c.owner, c.parties);
  update public.comment_fallback_copies t set project_key = c.project_key, owner = c.owner, parties = c.parties
    from public.comments c where c.id = any(comment_ids) and t.comment_id = c.id
      and (t.project_key, t.owner, t.parties) is distinct from (c.project_key, c.owner, c.parties);
  update public.comment_mentions t set project_key = c.project_key, owner = c.owner, parties = c.parties
    from public.comments c where c.id = any(comment_ids) and t.comment_id = c.id
      and (t.project_key, t.owner, t.parties) is distinct from (c.project_key, c.owner, c.parties);
  update public.comment_thread_follows t set project_key = c.project_key, owner = c.owner, parties = c.parties
    from public.comments c where c.id = any(comment_ids) and t.comment_id = c.id
      and (t.project_key, t.owner, t.parties) is distinct from (c.project_key, c.owner, c.parties);
  update public.definitions set project = key_project, owner = key_owner, parties = key_parties
    where ask_id is null and artifact_id = document and (project, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.comment_list_marks set project_key = key_project, owner = key_owner, parties = key_parties
    where (issue_key = item_issue or artifact_id = document)
      and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.comment_watermarks set project_key = key_project, owner = key_owner, parties = key_parties
    where (issue_key = item_issue or artifact_id = document)
      and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.question_owner_revisions set project_key = key_project, owner = key_owner, parties = key_parties
    where (issue_key = item_issue or artifact_id = document)
      and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.search_term_queue set project_key = key_project, owner = key_owner, parties = key_parties
    where (issue_key = item_issue or (issue_key is null and artifact_id = document))
      and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
end $$;
revoke execute on function public.dispatch_rekey_item_rows(text, uuid, text, text, text[]) from public;
grant execute on function public.dispatch_rekey_item_rows(text, uuid, text, text, text[]) to dispatch_app;

create or replace function public.dispatch_rekey_document_rows(document uuid, key_project text, key_owner text, key_parties text[])
returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  update public.artifact_deletions set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.artifact_retirements set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.artifact_reviews set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.artifact_version_counts set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.artifact_versions set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.block_refs set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.decision_keeps set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.doc_ask_block_authors set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.doc_checkpoints set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.doc_closed_edit_sources set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.doc_conditional_edit_queue set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.doc_guarded_ranges set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.doc_pending_authors set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.doc_refused_clients set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.doc_retired_clients set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.doc_snapshots set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.doc_updates set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.document_block_texts set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.document_block_versions set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.document_blocks set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.document_edit_notices set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.document_indexed_versions set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.document_search set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.question_document_revisions set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.question_version_revisions set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.reference_excerpt_freshness set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.reference_excerpt_owed set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  update public.user_document_reads set project_key = key_project, owner = key_owner, parties = key_parties
    where artifact_id = document and (project_key, owner, parties) is distinct from (key_project, key_owner, key_parties);
  perform public.dispatch_rekey_item_rows(null, document, key_project, key_owner, key_parties);
end $$;

create function public.dispatch_rekey_issue_items() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  perform public.dispatch_rekey_item_rows(new.key, null, new.project_key, null, null);
  return null;
end $$;
revoke execute on function public.dispatch_rekey_issue_items() from public;
grant execute on function public.dispatch_rekey_issue_items() to dispatch_app;

create function public.dispatch_lock_issue_item_tables() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  -- A writer can hold a child table before its key trigger locks the issue.
  lock table public.answer_agreements, public.ask_block_refs, public.ask_block_state,
    public.ask_block_texts, public.ask_blocks, public.ask_followers, public.ask_rewrites, public.asks,
    public.comment_block_refs, public.comment_block_state, public.comment_block_texts, public.comment_blocks,
    public.comment_deliveries, public.comment_fallback_copies, public.comment_list_marks, public.comment_mentions,
    public.comment_thread_follows, public.comment_watermarks, public.comments, public.definitions,
    public.question_owner_revisions, public.search_term_queue, public.user_ask_snooze in row exclusive mode;
  return null;
end $$;
revoke execute on function public.dispatch_lock_issue_item_tables() from public;
grant execute on function public.dispatch_lock_issue_item_tables() to dispatch_app;

create trigger issues_move_lock_order_items before update of project_key on public.issues
  for each statement execute function public.dispatch_lock_issue_item_tables();
create trigger issues_rekey_items after update of project_key on public.issues
  for each row when (old.project_key is distinct from new.project_key)
  execute function public.dispatch_rekey_issue_items();
