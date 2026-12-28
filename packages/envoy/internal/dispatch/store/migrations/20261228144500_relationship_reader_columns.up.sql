-- The read login reads a column only where a migration grants it by name.
do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (after_repository, cycle, singleton)
            on public.github_repository_identity_cursor to dispatch_reader;
        grant select (action, last_observed_at, observed_at, previous_repository, queried_repository, recorded_at,
            repository, repository_id, source, source_key, visibility)
            on public.github_repository_observations to dispatch_reader;
        grant select (named_pull_requests)
            on public.merge_bot_staging_left to dispatch_reader;
        grant select (created_at, head_ref, head_sha, id, number, own_issue_keys, own_unread, own_words_unread, read_via,
            repo, writer_xid)
            on public.pull_request_item_claim_marks to dispatch_reader;
        grant select (copied_owner_required, copied_parties, copied_project_keys, head_ref, head_sha, number, read_via,
            repo, source_rule_required, target_owner_required, target_parties, target_project_keys, words_unread)
            on public.pull_request_item_heads to dispatch_reader;
        grant select (copied_owner_required, copied_parties, copied_project_keys, first_unread_at, item_claim_issue_keys,
            item_claims_gone_since, item_claims_retry_after, item_claims_unread, item_own_claimed,
            item_words_unread, number, own_claims_unread, own_inputs, own_issue_keys, own_words_owed_head,
            own_words_unread, repo, source_rule_required, target_owner_required, target_parties,
            target_project_keys, unfound_issue_keys, words_unread)
            on public.pull_request_items to dispatch_reader;
    end if;
end
$$;
