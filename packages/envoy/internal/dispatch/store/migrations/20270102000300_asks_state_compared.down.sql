-- Run by hand before the down file of 20270102000200. The comparison changed nothing, so this only
-- makes the next deploy compare the questions again.
delete from public.schema_migrations where version = 20270102000300;
