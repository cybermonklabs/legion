-- Run by hand outside a transaction. An image rollback can leave this index in place, since it changes
-- no answer; without it, each write that changes an input of the close check reads every close request
-- of the issues it reaches.
drop index concurrently if exists issue_close_requests_refused;
