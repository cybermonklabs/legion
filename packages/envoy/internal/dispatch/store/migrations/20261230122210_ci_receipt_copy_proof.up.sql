set lock_timeout = '1s';

alter table ci_receipt_debts
    add column copy_seq bigint,
    add column answered_status_created_at timestamptz,
    add column answered_status_id bigint;

-- The read role dispatch_reader reads these columns, as it reads the rest of ci_receipt_debts
-- (20261224052013, 20261228151437); none holds a credential, a key or a token. A grant takes no lock
-- that a read or a write of the table waits on.
do $$
begin
    if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        return;
    end if;
    grant select (answered_status_created_at, answered_status_id, copy_seq) on public.ci_receipt_debts to dispatch_reader;
end
$$;
