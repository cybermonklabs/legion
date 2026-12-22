-- replaces: 0138_pending_delivery_indexes.up.sql sha256:49b67704beafe1c4fc706b64d4202850fca403a0c1b3d47f84090ed47dd43e82
--
-- INFRA-258: the delivery sweep (api/delivery_sweep.go, resumeOwedDeliveries) reads, once a minute
-- under the maintenance loop's lease, every message and comment-mention delivery attempt still
-- pending, oldest first, to resume what a process that died left owed. Pending attempts are the
-- few in flight and those a crash stranded, so a partial index on them keeps that read to their
-- number instead of a scan of every attempt ever made, which is what both tables otherwise hold.
--
-- Two indexes, nothing else: no row is refused or rewritten, and the release before this one
-- neither reads nor depends on them, which is what a rolling update requires of a migration
-- (`internal/dispatch/store/README.md`). Each build takes its table's SHARE lock, which holds that
-- table's writes - delivery attempts being recorded - until the migration commits. The file has no
-- `pgmigrate:non-transactional` marker, so both builds run in one transaction, and
-- message_deliveries' writes also wait through the comment_deliveries build.
--
-- The two partial indexes are `message_deliveries_pending` and `comment_deliveries_pending`.
-- replaces: 0138_pending_delivery_indexes.up.sql sha256:2855433f8e3422eb5439a07082b4f24a93155f077a85c77519a301fcb5887806
-- replaces: 0138_pending_delivery_indexes.up.sql sha256:2ff75246b39b57c1f2cd36b4240b749a97b29fee973f10b58ad44b5b1f4003b3
create index message_deliveries_pending on message_deliveries (created_at) where state = 'pending';
create index comment_deliveries_pending on comment_deliveries (created_at) where state = 'pending';
