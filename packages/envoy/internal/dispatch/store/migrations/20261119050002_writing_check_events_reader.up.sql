-- replaces: 20261119050002_writing_check_events_reader.up.sql sha256:7d5ec41bbebf04e4a844ee0cd22e52e2dfa5c906183f55e89edad2b49512e20c
-- replaces: 20261119050002_writing_check_events_reader.up.sql sha256:3148000578bd2fb918bef1a337c5f8b5f8379486df70c0dea62d591f6aaf71cd
alter table writing_check_events
  add column reader text,
  drop constraint writing_check_events_outcome_check,
  add constraint writing_check_events_outcome_check check (outcome in (
    'findings', 'exempt_person', 'exempt_daemon', 'exempt_system', 'exempt_unread_upload',
    'exempt_generated', 'exempt_person_typed', 'exempt_no_reader', 'clean', 'held', 'passed',
    'edited', 'posted_as_written', 'rewrite_posted', 'posted_unreviewed', 'reviewed_after',
    'rewrite_requested'
  )) not valid;
