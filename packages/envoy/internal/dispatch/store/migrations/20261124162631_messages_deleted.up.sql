-- pgmigrate:non-transactional
-- replaces: 20261124162631_messages_deleted.up.sql sha256:7fa1a62eded79dcbd2bd70ce751cc8fd39bb2429093f15ee4fa0e61538d7ba74
-- replaces: 20261124162631_messages_deleted.up.sql sha256:b8cf9068de60f04f48c4c6541ed11dd234d694b5b46f569c65b827e0d4bb4250
-- replaces: 20261124162631_messages_deleted.up.sql sha256:0001aa3ec07acd7b5621f83c55f12ef804e421dcea31875f61bf2b98b967b711
-- 20261124162631_messages_deleted.up.sql: the index of the deleted messages, through which a
-- keyword search at a cut leaves out a deleted issue message without reading the message's row,
-- built concurrently.
--
-- What a failed build leaves. A build that fails, or that is cancelled or killed, leaves an index
-- of this name that is marked invalid. The planner does not use an invalid index, and PostgreSQL
-- can go on updating it on each write. A search at a cut stays correct, but its anti-join has
-- to find the deleted ids without the index. The runner records the version only after
-- a build that finished. At the next boot it drops the invalid index with DROP INDEX CONCURRENTLY
-- and builds it again (pgmigrate/nontransactional.go, ExecNonTransactional and dropOwnLeftover).
-- Do not drop it by hand.
create index concurrently if not exists messages_deleted
    on messages (id)
    where deleted_at is not null;
