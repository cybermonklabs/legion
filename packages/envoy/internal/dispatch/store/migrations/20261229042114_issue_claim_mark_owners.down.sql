-- Run by hand after stopping builds that write this table. Dropping it discards the recorded owners.
drop table public.issue_claim_mark_owners;
delete from public.schema_migrations where version = 20261229042114;
