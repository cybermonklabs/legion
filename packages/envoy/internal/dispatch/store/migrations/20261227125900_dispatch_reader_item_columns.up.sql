do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (source, source_key, repository_id, repository, previous_repository, queried_repository, action,
      visibility, observed_at, last_observed_at, recorded_at)
    on public.github_repository_observations to dispatch_reader;
  grant select (singleton, cycle, after_repository) on public.github_repository_identity_cursor to dispatch_reader;
  grant select (repo, number, item_claim_issue_keys, item_claims_unread, item_own_claimed, item_words_unread,
      unfound_issue_keys, own_issue_keys, own_claims_unread, own_words_unread, own_inputs, own_words_owed_head,
      first_unread_at, item_claims_gone_since, item_claims_retry_after,
      target_project_keys, target_owner_required, target_parties, source_rule_required, words_unread,
      copied_project_keys, copied_owner_required, copied_parties)
    on public.pull_request_items to dispatch_reader;
  grant select (repo, number, head_sha, head_ref, read_via,
      target_project_keys, target_owner_required, target_parties, source_rule_required, words_unread,
      copied_project_keys, copied_owner_required, copied_parties)
    on public.pull_request_item_heads to dispatch_reader;
  grant select (id, repo, number, writer_xid, created_at, head_sha, head_ref, read_via, own_issue_keys, own_unread,
      own_words_unread)
    on public.pull_request_item_claim_marks to dispatch_reader;
  grant select (session_id, place, after_kind, after_at, after_seq, done, made_at)
    on public.session_tuple_marks to dispatch_reader;
end
$$;
