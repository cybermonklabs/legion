-- replaces: 20261206095643_priority_members_rank_trigger.up.sql sha256:49ce05a76389a1848953d246329bcc5c29bbc2a130663095a41df8a4ac70c793
-- replaces: 20261206095643_priority_members_rank_trigger.up.sql sha256:2f46092ac6b5ea439e975c3778f097958bccdda76ea95d2dec74a2f7bf9c5d4a
set local lock_timeout = '500ms';

create constraint trigger issues_priority_members_rank
  after update of rank on issues
  deferrable initially deferred
  for each row
  when (old.rank is distinct from new.rank)
  execute function issues_priority_members_rank();
