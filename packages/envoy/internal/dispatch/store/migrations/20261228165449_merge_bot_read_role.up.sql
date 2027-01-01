-- Restore the named merge bot grants if the reader cutover ran after the tables were created.
-- The journal payload carries the Build Service Job token.
grant select (tester, landing_target_checks) on public.merge_bot_stagings to dispatch_reader;
grant select (id, repo, staging, push, kind, job, recorded_at)
    on public.merge_bot_build_journal to dispatch_reader;
grant select (repo, commit_sha, staging, push, digest, chunk_index, chunk_count, data)
    on public.merge_bot_target_report_chunks to dispatch_reader;

-- Validate in a later transaction so the lock from adding the constraint is released first.
alter table public.merge_bot_stagings validate constraint merge_bot_stagings_tester;
