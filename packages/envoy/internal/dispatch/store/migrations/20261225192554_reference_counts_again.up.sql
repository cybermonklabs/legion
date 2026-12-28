-- The files before this one add columns to the tables that the kept counts of references read, so the workers count every
-- reference again. The row has a file of its own, since each of those files holds one busy table and locks no other.
insert into public.backlink_pending (kind, key) values ('everything', '');
