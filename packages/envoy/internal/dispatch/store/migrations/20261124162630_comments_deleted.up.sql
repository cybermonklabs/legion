-- pgmigrate:non-transactional
-- replaces: 20261124162630_comments_deleted.up.sql sha256:e8a13a8cef5a2641dc890e814d40bc287102062b78c01f23b3f43fb072f208f5
-- replaces: 20261124162630_comments_deleted.up.sql sha256:db2a34c9dbd2defe615a79e9dd5914c70b6e6b279b0f408d88d01cdd0e775ae9
-- replaces: 20261124162630_comments_deleted.up.sql sha256:61bdc493a6881500969eeb8dea4ef1dc79d23206768021bc636494a3c7eccc14
create index concurrently if not exists comments_deleted
    on comments (id)
    where deleted_at is not null;
