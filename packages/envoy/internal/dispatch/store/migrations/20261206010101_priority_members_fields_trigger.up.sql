-- replaces: 20261206010101_priority_members_fields_trigger.up.sql sha256:d94c2f9e701db84ac90696cdf32c315f5eed7a89f33fe1b58a2fdb4e6b9012ef
-- replaces: 20261206010101_priority_members_fields_trigger.up.sql sha256:66c90a6f6f57cccf3c7a8a5145f7c2b268f17b17307f71005667e634e9394cba
-- replaces: 20261206010101_priority_members_fields_trigger.up.sql sha256:7884190f71afb0ac734d3b90594ecf29aef93f7dd719a1a71566904320f89127
-- replaces: 20261206010101_priority_members_fields_trigger.up.sql sha256:c74185ccf9d930f1585203654a199cd61a75138f7777fa541ab35a9831bd386c
set local lock_timeout = '500ms';

create constraint trigger issues_priority_members_fields
  after update of project_key, status, closed_at, claimed_by on issues
  deferrable initially deferred
  for each row
  when (old.project_key is distinct from new.project_key
        or old.status is distinct from new.status
        or old.closed_at is distinct from new.closed_at
        or (old.claimed_by is null) <> (new.claimed_by is null))
  execute function issues_priority_members_fields();

create constraint trigger issues_priority_members_pair
  after update of last_seq, last_event_at, last_event_at_seq on issues
  deferrable initially deferred
  for each row
  when (old.last_seq is distinct from new.last_seq
        or old.last_event_at is distinct from new.last_event_at
        or old.last_event_at_seq is distinct from new.last_event_at_seq)
  execute function issues_priority_members_pair();

create constraint trigger issues_priority_members_delete
  after delete on issues
  deferrable initially deferred
  for each row
  execute function issues_priority_members_delete();

create trigger issues_priority_members_insert_exclusive
  after insert on issues
  for each row
  when (new.parent_key is not null)
  execute function priority_members_mark_exclusive();

create trigger issues_priority_members_parent_exclusive
  after update of parent_key on issues
  for each row
  when (old.parent_key is distinct from new.parent_key)
  execute function priority_members_mark_exclusive();

create trigger issues_issue_resolved_insert_exclusive
  after insert on issues
  for each row
  execute function priority_members_mark_exclusive();

create trigger issues_issue_resolved_update_exclusive
  after update of parent_key, project_key, priority, repo on issues
  for each row
  when (old.parent_key is distinct from new.parent_key
     or old.project_key is distinct from new.project_key
     or old.priority is distinct from new.priority
     or old.repo is distinct from new.repo)
  execute function priority_members_mark_exclusive();

create or replace function events_session_title() returns trigger language plpgsql as $$
begin
  perform public.priority_members_lock_shared();
  insert into session_titles (session_id, title, titled_at)
  values (new.actor->>'id', new.actor->'origin'->>'session_title', new.created_at)
  on conflict (session_id) do update
     set title = excluded.title, titled_at = excluded.titled_at
   where excluded.titled_at > session_titles.titled_at;
  return null;
end;
$$;
