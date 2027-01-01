-- Drops stored check-ins. Run only after every process that uses them has stopped.
-- Locks: ACCESS EXCLUSIVE on check_ins and on issues and comments while removing foreign-key triggers.
-- Deleting the fill and version records takes ROW EXCLUSIVE on key_fills and schema_migrations.
drop table public.check_ins;
drop function public.check_ins_row_security_stamp();
delete from public.key_fills where table_name = 'check_ins';
delete from public.schema_migrations where version = 20270101114856;
