-- 20261225064832_github_send_allowances.up.sql
--
-- The fifth of the seven migrations that store the facts the results reads rest on
-- (20261225064828 says which): the shares of GitHub REST sends that every Dispatch process counts
-- against. It adds:
--
--   github_send_allowances
--                        one row per share (name): the instants of the sends it admitted in the
--                        last hour (sends), on the database's clock, and the time until which
--                        its first callers hold it (priority_until), during which a caller that
--                        asks last is refused. One upsert admits each send, so two processes
--                        never admit the same last send.
--
-- The table is new and starts empty, so the statement takes no lock on an existing relation. No
-- earlier build reads or writes it: an image rollback leaves it in place, unread. The .down.sql
-- drops it.
create table github_send_allowances (
    name text primary key,
    sends timestamptz[] not null default '{}',
    priority_until timestamptz
);
