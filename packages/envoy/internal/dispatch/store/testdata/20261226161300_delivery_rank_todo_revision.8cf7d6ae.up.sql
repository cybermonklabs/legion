set local lock_timeout = '500ms';

-- The committed delivery-rank order now reads of a status both whether it is done and whether it is
-- todo: at one rank an eligible active issue comes before one in todo (R48, deliveryrank's
-- CompareAdmission). So a move into or out of todo moves an issue's rank inputs, and its revision
-- advances with it, as a move into or out of done does. The trigger of 20261212070505 advanced on
-- done-ness alone; this one keeps its every other condition.
drop trigger delivery_rank_issue_revision on issues;
create trigger delivery_rank_issue_revision after update of rank, priority, status, parent_key on issues
  for each row
  when (old.rank is distinct from new.rank or old.priority is distinct from new.priority
    or (old.status = 'done') is distinct from (new.status = 'done')
    or (old.status = 'todo') is distinct from (new.status = 'todo')
    or old.parent_key is distinct from new.parent_key)
  execute function delivery_rank_issue_revision();
