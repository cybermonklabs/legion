-- replaces: 20261215043907_delivery_pull_requests_head_repo.up.sql sha256:156e58b8637a2e048bc0462e70814e9a0fa9aefa91042ce8c8d7c86f4faa9102
-- replaces: 20261215043907_delivery_pull_requests_head_repo.up.sql sha256:56be2b6fd16558c8075ae22795211ac772875e6cdff325220ef0731847b9fbf9
-- 20261215043907_delivery_pull_requests_head_repo.up.sql
--
-- The repository a merged pull request's head branch lives in, stored beside its attribution
-- inputs (delivery/attribution.go, AttributionInputs):
--
--   attribution_head_repo  the repository GitHub names for the head branch at the read the
--                          inputs came from, '' where it names none (a deleted fork), what the
--                          head row decides where GitHub answered gone for a row whose inputs were
--                          stored (goneHeadRepository, until a later read of GitHub), and null
--                          where no read of this build stored it: every row stored before this
--                          migration, and every row the release before stores while both builds
--                          run, or after an image rollback, since its writes name no such column.
--
-- A read of GitHub credits nobody for a pull request whose head is not in the pull request's own
-- repository (headInOwnRepository), and the walk of the stored rows (AttributePullRequests) judges
-- the same pull request again from its stored inputs. With the head repository stored, the walk
-- judges a fork's head as the read does, so the two never move one pull request back and forth.
--
-- A row that holds null here cannot be judged so, and it is every merged pull request a
-- deployment holds when this migration runs. So the backfill reads such a row from GitHub again
-- (delivery.ListUnreadAttributionPullRequests): it takes a complete row whose head repository is
-- null, beside the rows whose title keys or body trailer keys are null or whose inputs an edit
-- made stale. Until that read the walk writes nothing of the row but its checked stamp, neither a
-- move of its head row nor the head row's issue over its own, and after it the walk moves the pull request, with the
-- move's events, where its head row disagrees with what its inputs now name. The backfill's call
-- budget bounds the reads, newest merge first: about 58 rows a pass while nearly every pull request
-- has under 100 commits, so 4,000 rows take about 70 passes, six hours (attributionBackfillCalls,
-- delivery/reconcile.go).
--
-- delivery_pull_requests_attribution_unread (20261128154633) follows the backfill's condition, so
-- its read stays an index scan. Replacing it leaves the release before this one working, which is
-- what the expand-then-contract rule asked of a drop when this migration shipped
-- (internal/dispatch/store/README.md, "Rolling releases"): that release's condition is
-- `(attribution_title_keys is null or
-- attribution_body_trailer_keys is null or attribution_inputs_stale) and not partial and
-- unfetchable_at is null`, which implies the new predicate, so every row it wants is in the new
-- index, with the narrower test left to the recheck; and an index decides a plan, never an answer.
--
-- One nullable column with no default is a change to the catalog alone and rewrites no row. The
-- ALTER takes ACCESS EXCLUSIVE on delivery_pull_requests, and the runner's one transaction holds
-- it until the commit, so every read and write of the table waits through the `drop index` and the
-- build of the new index too. The new index's predicate names the new column, so it cannot be
-- built before the ALTER. The build reads the delivery population's merged pull requests,
-- thousands of rows, not millions. The release before this one neither reads nor writes the
-- column, and its writes name their columns, so it serves beside this one unchanged. Rolling back
-- past this migration is an image rollback alone, with no down step
-- (internal/dispatch/store/README.md, "Rolling releases"). This migration refuses and rewrites no
-- row.
-- attribution_gone_since and attribution_retry_after back off a row whose stored inputs are stale
-- (an edit's forget, or a head write's copy) when GitHub answers its pull request gone: the row
-- keeps its inputs and its mark (delivery.StoreGoneAttributionInputs), and without a back-off it
-- would take one of the backfill's newest-first slots at every pass, so enough such rows would
-- starve every older unread row. gone_since is when GitHub first answered gone since the last
-- successful read; retry_after is when the backfill lists the row again, each wait as long as the
-- time gone so far, between 15 minutes and a day, so the waits double. The backfill's store, an
-- edit's forget and a completion that carries inputs clear both; a head write's copy clears them
-- only where it changes the row's issue, the only rows it writes. Both are nullable with no
-- default, a change to the catalog alone.
alter table delivery_pull_requests add column attribution_head_repo text,
  add column attribution_gone_since timestamptz,
  add column attribution_retry_after timestamptz;
-- delivery_pull_requests_changed, as 20261203200310 left it, is replaced with the two back-off
-- columns beside the four it already ignores: a back-off and its clearing say nothing the views
-- read, and the change log is what the Delivery timeline's reads page by, so logging a row for
-- each would hand those reads work for a write no reader of theirs can see. A write of any other
-- column still logs its change.
create or replace function delivery_pull_requests_changed() returns trigger language plpgsql as $$
declare
  ignored constant text[] := array['updated_at', 'attribution_checked_at', 'facts_refused_at', 'attribution_tried_at',
    'attribution_gone_since', 'attribution_retry_after'];
begin
  if tg_op = 'INSERT' then
    perform delivery_change_log('pull_request', null, new.repo, new.number::text, null, new.merged_at);
  elsif tg_op = 'DELETE' then
    perform delivery_change_log('pull_request', null, old.repo, old.number::text, old.merged_at, null);
  elsif (to_jsonb(old) - ignored) is distinct from (to_jsonb(new) - ignored) then
    perform delivery_change_log('pull_request', null, new.repo, new.number::text, old.merged_at, new.merged_at);
  end if;
  return null;
end $$;
-- The ALTER above already holds ACCESS EXCLUSIVE on the table until the commit, so a concurrent
-- drop or build would block nothing less, and neither can run inside this transaction, which the
-- ALTER needs to precede the build (the predicate names its column). The table holds the delivery
-- population's merged pull requests, thousands of rows.
-- squawk-ignore require-concurrent-index-deletion
drop index delivery_pull_requests_attribution_unread;
-- squawk-ignore require-concurrent-index-creation
create index delivery_pull_requests_attribution_unread on delivery_pull_requests (merged_at desc)
  where (attribution_title_keys is null or attribution_body_trailer_keys is null or attribution_head_repo is null
    or attribution_inputs_stale)
    and not partial and unfetchable_at is null;
