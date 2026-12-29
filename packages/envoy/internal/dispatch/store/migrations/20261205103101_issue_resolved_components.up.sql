-- replaces: 20261205103101_issue_resolved_components.up.sql sha256:70fee2fefc35862a7cc48fd1ac2dc677d2b1182945a8be94f6204a4b076eaa23
-- replaces: 20261205103101_issue_resolved_components.up.sql sha256:25fec744c897fd85ba7b85eff017eb16afc85360b8a83b0850ea8bfc5abb089d
-- replaces: 20261205103101_issue_resolved_components.up.sql sha256:8f847bdfa80ab6e201b0fb2e6085cf8c1fa19573026982f5a5b014358d188ab5
set local lock_timeout = '500ms';

create or replace function issue_components_issue_resolved() returns trigger language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    perform public.issue_resolved_recompute(array[new.issue_key], true);
  elsif tg_op = 'DELETE' then
    perform public.issue_resolved_recompute(array[old.issue_key], true);
  else
    perform public.issue_resolved_recompute(array[old.issue_key, new.issue_key], true);
  end if;
  return null;
end $$;

create constraint trigger issue_components_issue_resolved
  after insert or delete on issue_components
  deferrable initially deferred
  for each row
  execute function issue_components_issue_resolved();

create constraint trigger issue_components_issue_resolved_moved
  after update of issue_key on issue_components
  deferrable initially deferred
  for each row
  when (old.issue_key is distinct from new.issue_key)
  execute function issue_components_issue_resolved();
