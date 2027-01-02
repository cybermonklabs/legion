-- Run by hand after the down file of 20270101000020. The facts that the file corrected stay, because they
-- are right for every server. So this only makes the next deploy look again.
delete from public.schema_migrations where version = 20270101000000;
