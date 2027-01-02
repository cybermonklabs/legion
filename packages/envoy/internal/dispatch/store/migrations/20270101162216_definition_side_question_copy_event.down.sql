-- Drops the event id of the copy the carrier stored with its own send. Later carrier runs then tie no 200 marked
-- duplicate to the carrier, and report it unproven. The drop takes ACCESS EXCLUSIVE on definitions until the
-- transaction ends, and rewrites no row.
set local lock_timeout = '500ms';
alter table definitions drop column side_question_copy_event_id;
