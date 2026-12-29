-- replaces: 20261117100002_issue_facts_changes.up.sql sha256:0fa65c43073a89a4b655d29cfc57d6d055ab5aa6900da12971be57678d5539fd
-- replaces: 20261117100002_issue_facts_changes.up.sql sha256:6ec52bfff46f49edca4828994bc6bdd1eda10d673772adf4d75c897dddd807a7
-- replaces: 20261117100002_issue_facts_changes.up.sql sha256:25e821abbd14f03f150712120f06716c7c45b4bfc85583fc89c5ce44ee14fc32
-- replaces: 20261117100002_issue_facts_changes.up.sql sha256:36c02f3182f5f48dca91e71c243e6182d4276cf5f45d94f5740b82ccf813a57c
-- replaces: 20261117100002_issue_facts_changes.up.sql sha256:c711e03abf55c7457238ec6311f87ff88368c8ffc738c8ad662528f4942bb896
-- replaces: 20261117100002_issue_facts_changes.up.sql sha256:8cf39bc2ea0e138fc919693a7585b3d8de78b485cc30ae8afce858b1a1a8e2c2
-- replaces: 20261117100002_issue_facts_changes.up.sql sha256:a07830463c08222d94f216a176a0855c1b05ee9e4920e49338fff5d9afc7ec04
create function issue_facts_changed() returns trigger language plpgsql as $$
declare
  ignored constant text[] := array['updated_at'];
begin
  if tg_op = 'INSERT' then
    perform delivery_change_log_pending('issue_facts', null, new.project_key, new.issue_key, null, new.closed_at);
  elsif tg_op = 'DELETE' then
    perform delivery_change_log_pending('issue_facts', null, old.project_key, old.issue_key, old.closed_at, null);
  elsif (to_jsonb(old) - ignored) is distinct from (to_jsonb(new) - ignored) then
    perform delivery_change_log_pending('issue_facts', null, new.project_key, new.issue_key, old.closed_at, new.closed_at);
    if old.repo is distinct from new.repo then
      perform delivery_change_log_pending('issue_filings', null, filing.project_key, filing.issue_key, filing.filed_at, filing.filed_at)
      from issue_filings filing where filing.issue_key = new.issue_key;
    end if;
  end if;
  return null;
end $$;

create trigger issue_facts_changed after insert or update or delete on issue_facts
  for each row execute function issue_facts_changed();
