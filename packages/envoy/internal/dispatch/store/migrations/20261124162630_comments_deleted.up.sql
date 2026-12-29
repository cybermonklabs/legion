-- pgmigrate:non-transactional
-- replaces: 20261124162630_comments_deleted.up.sql sha256:e8a13a8cef5a2641dc890e814d40bc287102062b78c01f23b3f43fb072f208f5
-- replaces: 20261124162630_comments_deleted.up.sql sha256:db2a34c9dbd2defe615a79e9dd5914c70b6e6b279b0f408d88d01cdd0e775ae9
-- replaces: 20261124162630_comments_deleted.up.sql sha256:61bdc493a6881500969eeb8dea4ef1dc79d23206768021bc636494a3c7eccc14
-- 20261124162630_comments_deleted.up.sql: the index of the deleted comments, through which a
-- keyword search at a cut leaves out a deleted comment without reading the comment's row, built
-- concurrently.
--
-- What a failed build leaves. A build that fails, or that is cancelled or killed, leaves an index
-- of this name that is marked invalid. The planner does not use an invalid index, and PostgreSQL
-- can go on updating it on each write. A search at a cut stays correct, but its anti-join has
-- to find the deleted ids without the index. The runner records the version only after
-- a build that finished. At the next boot it drops the invalid index with DROP INDEX CONCURRENTLY
-- and builds it again (pgmigrate/nontransactional.go, ExecNonTransactional and dropOwnLeftover).
-- Do not drop it by hand.
create index concurrently if not exists comments_deleted
    on comments (id)
    where deleted_at is not null;
