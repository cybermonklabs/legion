-- replaces: 20261203165023_question_revisions_document_blocks_triggers.up.sql sha256:3456f812e115661cf704f61350a448a2e625301d17f9390b820fbe78dfd8d206
-- replaces: 20261203165023_question_revisions_document_blocks_triggers.up.sql sha256:b46417216bccfd112336661da1d309d94d236db0b6dc7c948927f325be2c1564
-- replaces: 20261203165023_question_revisions_document_blocks_triggers.up.sql sha256:a3318551ff23d89f76db1bc8be82404981bb32eb5b2535c0bda0d8968999d504
set local lock_timeout = '500ms';

create or replace trigger document_blocks_question_revisions_inserted after insert on document_blocks
  for each row when (new.node_address is not null)
  execute function document_blocks_question_revisions();
create or replace trigger document_blocks_question_revisions_changed after update on document_blocks
  for each row when ((old.artifact_id is distinct from new.artifact_id or old.block_id is distinct from new.block_id
      or old.node_kind is distinct from new.node_kind or old.node_address is distinct from new.node_address)
    and (old.node_address is not null or new.node_address is not null))
  execute function document_blocks_question_revisions();
create or replace trigger document_blocks_question_revisions_deleted after delete on document_blocks
  for each row when (old.node_address is not null)
  execute function document_blocks_question_revisions();
