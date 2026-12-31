-- replaces: 20261206010001_issue_components_priority_members_exclusive.up.sql sha256:33be207ec45b420f5c1ae1b00b921423bccfce6902221a64ca74dd7aa938eda3
-- replaces: 20261206010001_issue_components_priority_members_exclusive.up.sql sha256:a3bd2f2e518f0c192acb10ef8febf4f4423f722a452193926c912c010ad74952
-- replaces: 20261206010001_issue_components_priority_members_exclusive.up.sql sha256:37399023b65ae789da62f8a67e04dc083e4d90fedc7d59107fb2b64e1ddeede7
set local lock_timeout = '500ms';

create trigger issue_components_issue_resolved_exclusive
  after insert or delete on issue_components
  for each row
  execute function priority_members_mark_exclusive();

create trigger issue_components_issue_resolved_moved_exclusive
  after update of issue_key on issue_components
  for each row
  when (old.issue_key is distinct from new.issue_key)
  execute function priority_members_mark_exclusive();
