-- 20261128154633_delivery_pull_requests_trailer_keys.up.sql
-- replaces: 20261128154633_delivery_pull_requests_trailer_keys.up.sql sha256:4a37b264a32363e867316e12041ddd539f9b7421dd23910f5df0ea6a2276c331
--
-- The keys a pull request's `Dispatch:` trailer lines name, which the attribution ranks above
-- every key the same text only mentions (delivery/attribution.go, dispatchTrailer):
--
--   attribution_body_trailer_keys    the keys the body's trailer lines name
--   attribution_commit_trailer_keys  the keys the commit messages' trailer lines name, in commit
--                                    order
--
-- They are read from GitHub with the other four attribution inputs and stored beside them, so
-- AttributePullRequests judges a stored row by the same rule as the head row. A row stored before
-- this migration holds null in both, and so does a row whose inputs the previous release stores
-- while both builds run, or after an image rollback, since its writes name neither column. The
-- attribution reads null as no trailer, so a row read no further would be judged by its mentions
-- alone, while its head row, which the reconcile read from GitHub again under rule 10 when this
-- migration shipped, is judged by its trailer: two rows of one pull request that would disagree
-- for good. So the walk of the stored rows writes nothing but its checked stamp of such a row
-- (attributionInputsUnread), and the backfill reads it again (ListUnreadAttributionPullRequests):
-- it takes a complete row whose title keys or body trailer keys are null, where it took one whose
-- title keys are null alone.
-- What the backfill stores, and which rows a failed read may mark, is below. Every write of
-- this build stores all six inputs or none, so a row with body trailer keys has commit trailer
-- keys too. The backfill's call budget bounds the reads, newest merge first: about 58 rows a pass
-- while nearly every pull request has under 100 commits, so 4,000 rows take about 70 passes, six
-- hours (attributionBackfillCalls, delivery/reconcile.go).
--
-- delivery_pull_requests_attribution_unread (0085) follows the backfill's condition, so its read
-- stays an index scan. Replacing it leaves the release before this one working, which is what the
-- expand-then-contract rule asked of a drop when this migration shipped
-- (`internal/dispatch/store/README.md`): that release's condition is
-- `attribution_title_keys is null and not partial and unfetchable_at is null`, which implies the
-- new predicate, so every row it wants is in the new index, with the test on the title keys left
-- to the recheck; and an index decides a plan, never an answer. The README now also asks that an
-- index the release before reads be dropped no earlier than the release after the one that stops
-- reading it, and by the store once the process serves rather than by a migration.
--
-- The two nullable columns with no default are a change to the catalog alone and rewrite no row.
-- attribution_inputs_stale, `boolean not null default false`, marks a row whose stored inputs an
-- edit of the merged pull request's title or body made stale (delivery.ForgetAttributionInputs):
-- the backfill reads it again too, and the stored inputs stay until that read replaces them. Only
-- a read that began after the edit's forget ends the mark: the forget moves the row's updated_at,
-- and the backfill stores only while the row holds the updated_at it listed
-- (delivery.StoreAttributionInputs). At this release, a read of a row with stored inputs that
-- GitHub answered gone (404, or no installation) stored those inputs back, an empty array in place
-- of a null trailer column, which ended the mark (delivery.StoreAttributionInputs again). Only a
-- row whose inputs were never read, or a partial row, is marked unfetchable
-- (delivery.MarkPullRequestUnfetchable, whose condition is unchanged). The constant default writes
-- the catalog alone.
-- Since 20261215043907_delivery_pull_requests_head_repo, delivery.StoreGoneAttributionInputs
-- stores a gone read's inputs back and writes nothing of a row whose inputs are stale: that row
-- keeps them and its mark and stays unread, so the issue the newer read gave stands until a read
-- of GitHub answers again, and 20261215043907's attribution_gone_since and attribution_retry_after
-- back such a row off.
--
-- The ALTER takes ACCESS EXCLUSIVE on delivery_pull_requests, and the runner's one transaction
-- holds it until the commit, so every read and write of the table waits through the `drop index`
-- and the build of the new index too. The new index's predicate names the new columns, so it
-- cannot be built before the ALTER. The build reads the delivery population's merged pull
-- requests, thousands of rows, not millions. This migration refuses and rewrites no row.
-- replaces: 20261128154633_delivery_pull_requests_trailer_keys.up.sql sha256:7101238e87b3df1c99f2a7a309fa03297c23ebebbbf87c5108915ce0f8e8cce9
-- replaces: 20261128154633_delivery_pull_requests_trailer_keys.up.sql sha256:8c56f7446a45a96b51bf76f78fcf1c1ce236349ae868047fd61dd66b3de4c1a3
-- replaces: 20261128154633_delivery_pull_requests_trailer_keys.up.sql sha256:682ac3ba8e040aa45ac979dcd657eaeaa7a9062b8923b8a2d5caa5f18a1f0aac
-- replaces: 20261128154633_delivery_pull_requests_trailer_keys.up.sql sha256:27991f22604803af226eeaa7f58988a0defca4aa1fa05a15431cbb3fc36e9efe
--
-- Both trailer columns are `text[]`. An `edited` envelope that arrives while the backfill reads
-- prevents it from storing stale inputs; the next pass reads the edited text. If GitHub instead
-- says the pull request is gone, storing the inputs back keeps the row complete for the timeline's
-- metrics and takes it out of the backfill; since 20261215043907 a row whose inputs are stale is
-- not stored back (above). The previous release names its insert columns and ignores these, so
-- the two builds can run together and an image rollback leaves them in place.
alter table delivery_pull_requests
  add column attribution_body_trailer_keys text[],
  add column attribution_commit_trailer_keys text[],
  add column attribution_inputs_stale boolean not null default false;
drop index delivery_pull_requests_attribution_unread;
create index delivery_pull_requests_attribution_unread on delivery_pull_requests (merged_at desc)
  where (attribution_title_keys is null or attribution_body_trailer_keys is null or attribution_inputs_stale)
    and not partial and unfetchable_at is null;
