set local lock_timeout = '500ms';
revoke select on public.merge_bot_marks, public.merge_bot_judgements, public.merge_bot_outcome_claims, public.merge_bot_staging_claims from dispatch_reader;
