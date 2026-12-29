-- Run by hand outside a transaction, and only once no server of a build that reads through this
-- index runs. An image rollback can leave the index in place: it holds cancelled closes alone, and
-- no older build needs it. Without it no answer changes, but a build that reads through it takes
-- events whole for every 4,000 issues of a list, and a long list does not finish.
-- Its migration version stays recorded, so a boot does not rebuild it.
drop index concurrently if exists events_cancelled_close;
