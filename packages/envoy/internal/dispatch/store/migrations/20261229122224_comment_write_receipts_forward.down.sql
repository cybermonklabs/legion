-- Run by hand. Without the trigger, a build of the release before this one can again replace a
-- stored not_written with written.
drop trigger if exists comment_write_receipt_forward on comment_deliveries;
drop function if exists comment_write_receipt_forward();
