-- Run by hand before the down file of 20270101000100. The comparison changed nothing, so this only
-- makes the next deploy compare the rows again.
delete from public.schema_migrations where version = 20270101000200;
