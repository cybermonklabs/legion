-- replaces: 20261226161300_delivery_rank_todo_revision.up.sql sha256:8cf7d6ae0eb1c25cfb492566af64f4b29a8f0fced007a7b5da95eb2e16f8c4a1
-- The earlier text dropped and created the trigger, which takes ACCESS EXCLUSIVE on issues. This
-- text replaces it under SHARE ROW EXCLUSIVE, which no issue read waits on. Both histories leave
-- one trigger with this definition, so a todo move advances the revision once in each
-- (delivery_rank_todo_revision_migration_test.go).
set local lock_timeout = '500ms';

-- The committed delivery-rank order now reads of a status both whether it is done and whether it is
-- todo: at one rank an eligible active issue comes before one in todo (R48, deliveryrank's
-- CompareAdmission). So a move into or out of todo moves an issue's rank inputs, and its revision
-- advances with it, as a move into or out of done does. The trigger of 20261212070505 advanced on
-- done-ness alone; this one keeps its every other condition.
create or replace trigger delivery_rank_issue_revision after update of rank, priority, status, parent_key on issues
  for each row
  when (old.rank is distinct from new.rank or old.priority is distinct from new.priority
    or (old.status = 'done') is distinct from (new.status = 'done')
    or (old.status = 'todo') is distinct from (new.status = 'todo')
    or old.parent_key is distinct from new.parent_key)
  execute function delivery_rank_issue_revision();
