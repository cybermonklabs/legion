set local lock_timeout = '3s';
alter table public.delivery_pull_requests
    drop column if exists item_words_unread,
    drop column if exists item_own_claimed,
    drop column if exists item_claims_unread,
    drop column if exists item_claim_issue_keys;
