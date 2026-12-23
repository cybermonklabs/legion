-- Binary rollback does not require removing these columns or the trigger.
-- Run this only after every Dispatch instance has rolled back to a build that
-- does not read or write ci_head_version or ci_read_version. It leaves the
-- migration's version recorded; reapply the up SQL before upgrading again.
drop trigger pull_request_heads_ci_version on pull_request_heads;
drop function pull_request_heads_ci_version();
alter table pull_request_heads
  drop column ci_read_version,
  drop column ci_head_version;
