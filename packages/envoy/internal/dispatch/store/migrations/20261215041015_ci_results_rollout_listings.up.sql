-- 20261215041015_ci_results_rollout_listings.up.sql
--
-- The release before this one owed no read of a CI-results run: its delivery reconcile listed the
-- runs of both CI-results workflows of every default repository itself, on every pass. This
-- release reads only what a failed read owed (20261215034029), so a completed run whose read the
-- release before acknowledged undone, and which its own listing had not yet reached when it
-- stopped, would be read by nothing. This migration owes, once, one listing of each CI-results
-- workflow of each repository a project defaults to (lowercased, as the repair keys it), over the
-- 72 hours before it runs, due at once: the release before's listing reached every run older than
-- its last passes, and 72 hours covers a release that rolled slowly or a reconcile lease that sat
-- idle for days. The repair lists each window once and deletes its row once every run it names is
-- done (delivery.Reconcile.readOwedListings).
--
-- The runner applies a migration once per database, two booting processes taking turns on its
-- lock, so the rows are written once; `on conflict do nothing` keeps a row a listing already owes.
-- It reads projects and writes only the new table, which the release before neither reads nor
-- writes, so it rolls beside that release (cmd/dispatch/README.md, "Database migrations"). A run
-- that release fails to read after this migration has run is outside the window.
insert into ci_results_listings_owed (repository, workflow_path, created_since, created_until, owed_at, next_read_at)
select distinct lower(p.default_repo), w.path, now() - interval '72 hours', now(), now(), now()
from projects p
cross join (values ('.github/workflows/ci-results-push.yaml'), ('.github/workflows/ci-results.yaml')) as w(path)
where p.default_repo is not null and p.default_repo <> ''
on conflict (repository, workflow_path, created_until) do nothing;
