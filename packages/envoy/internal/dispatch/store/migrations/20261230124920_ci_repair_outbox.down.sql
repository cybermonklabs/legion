-- Drain the outbox with a worker that can publish its answers, then stop those workers before
-- running this file by hand as described in store/README.md, "A rollback run by hand is one transaction".
do $$
begin
    lock table public.ci_repair_outbox in access exclusive mode;
    if exists (select from public.ci_repair_outbox) then
        raise exception 'ci_repair_outbox still holds pending answers; drain it before removing the table';
    end if;
    drop table public.ci_repair_outbox;
    delete from public.schema_migrations where version = 20261230124920;
end $$;
