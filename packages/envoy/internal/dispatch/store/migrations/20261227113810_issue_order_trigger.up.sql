-- Serialize updates with the existing resolved-priority and cursor-fill writers.
set local lock_timeout = '500ms';
create constraint trigger issues_issue_order_values
  after update of rank, created_at, updated_at, project_key, status on issues
  deferrable initially deferred for each row
  when ((old.rank, old.created_at, old.updated_at, old.project_key, old.status)
        is distinct from (new.rank, new.created_at, new.updated_at, new.project_key, new.status))
  execute function issue_order_on_change();
