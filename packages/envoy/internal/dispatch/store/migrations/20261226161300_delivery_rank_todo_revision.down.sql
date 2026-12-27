set local lock_timeout = '500ms';

-- Back to the trigger of 20261212070505, which advances on done-ness alone.
drop trigger delivery_rank_issue_revision on issues;
create trigger delivery_rank_issue_revision after update of rank, priority, status, parent_key on issues
  for each row
  when (old.rank is distinct from new.rank or old.priority is distinct from new.priority
    or (old.status = 'done') is distinct from (new.status = 'done') or old.parent_key is distinct from new.parent_key)
  execute function delivery_rank_issue_revision();
