-- pgmigrate:non-transactional
-- replaces: 20261114081435_message_deliveries_session_taken.up.sql sha256:cc8a21c632342840987138b67ef49d99f82bf63cfa27518bd6fc4769619d10ca
-- replaces: 20261114081435_message_deliveries_session_taken.up.sql sha256:3e518de5e89f076e6d5a554314f959f227c735118f283cc825c05d125efb24d4
-- replaces: 20261114081435_message_deliveries_session_taken.up.sql sha256:0c18f625f1af3893068ee29102a503ba8027bce8e251fe5e24de221203fdda45
create index concurrently if not exists message_deliveries_session_taken
  on message_deliveries (session_id, created_at desc)
  include (message_id, state)
  where state in ('sent', 'queued');
