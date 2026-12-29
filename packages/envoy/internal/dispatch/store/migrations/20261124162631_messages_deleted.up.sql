-- pgmigrate:non-transactional
-- replaces: 20261124162631_messages_deleted.up.sql sha256:7fa1a62eded79dcbd2bd70ce751cc8fd39bb2429093f15ee4fa0e61538d7ba74
-- replaces: 20261124162631_messages_deleted.up.sql sha256:b8cf9068de60f04f48c4c6541ed11dd234d694b5b46f569c65b827e0d4bb4250
-- replaces: 20261124162631_messages_deleted.up.sql sha256:0001aa3ec07acd7b5621f83c55f12ef804e421dcea31875f61bf2b98b967b711
create index concurrently if not exists messages_deleted
    on messages (id)
    where deleted_at is not null;
