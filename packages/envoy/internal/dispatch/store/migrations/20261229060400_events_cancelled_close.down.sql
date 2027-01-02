-- Run outside a transaction, after every server that needs this index has stopped.
drop index concurrently if exists events_cancelled_close;
