-- replaces: 20261118020802_github_read_attempts.up.sql sha256:cde59527010a8a7187710df1135f0dc541e07c0b1411a4823a498cd510ef5da4
-- replaces: 20261118020802_github_read_attempts.up.sql sha256:5dc90777686ab20439ff6afa2659cef5ab05ccb049e81acf83b5634eac14d072
-- replaces: 20261118020802_github_read_attempts.up.sql sha256:4f00ce7d188a892e84178ac43b3bec1c206df1ee5e210cf976bf19ce7f8499a0
-- replaces: 20261118020802_github_read_attempts.up.sql sha256:d24ecb068d259dcbf5cf456721d4d130d4b102c2beb9e905f6693592e3b37b46
create table github_read_attempts (
    read text primary key check (read in ('webhook_redelivery', 'architecture_import', 'delivery_reconcile', 'ci_reconcile')),
    at timestamptz not null,
    succeeded boolean not null,
    cause text,
    constraint github_read_attempts_cause_when_failed check ((cause is null) = succeeded),
    constraint github_read_attempts_cause_fits check (octet_length(cause) <= 1024)
);

-- Every write of a row wakes every envoy-dispatch process, each of which reads the record again
-- into its copy (githubreads.Copy, on cmd/dispatch's listener hub). The payload is the read's
-- name; the listener reads every row itself rather than trusting the notification's order.
--
-- A trigger rather than a statement beside the upsert, so every writer of the table reaches every
-- listening process. Postgres delivers the notification only when the writing transaction
-- commits, and folds repeats of one read within it. The table is new, so the trigger locks no
-- table any release already reads or writes.
create function github_read_attempts_notify() returns trigger language plpgsql as $$
begin
  perform pg_notify('dispatch_github_read_attempts', new.read);
  return null;
end $$;
create trigger github_read_attempts_notify after insert or update on github_read_attempts
  for each row execute function github_read_attempts_notify();
