set lock_timeout = '1s';

alter table ci_receipt_debts
    add column copy_seq bigint,
    add column answered_status_created_at timestamptz,
    add column answered_status_id bigint,
    add column copy_wait_through bigint not null default 0;

-- copy_wait_through is the copy stream's last sequence when the first loss pass would have read the
-- row, or 0 before any pass has: the repair leaves the row to the copy intake until the committed
-- copy position (ci_event_positions.last_applied_seq of dispatch-ci-copies at the row's stream
-- epoch) reaches it or the copy stream's first sequence passes it. A constant default adds the
-- column without a rewrite.

-- ci_receipt_exact_copy_seq is the sequence of a ci_receipt_debts row's copy in its stream, or null
-- where the row holds only a lower bound of it: raw_seq where copy_seq is null (a receipt that names
-- its copy's own sequence), copy_seq where it is above 0 (the copy the stream accepted), and null
-- where it is 0 (a receipt stored before its copy, with no copy accepted).
create function ci_receipt_exact_copy_seq(copy_seq bigint, raw_seq bigint) returns bigint
language sql immutable parallel safe as $$
    select case when copy_seq is null then raw_seq else nullif(copy_seq, 0) end
$$;

-- The read role dispatch_reader reads these columns, as it reads the rest of ci_receipt_debts
-- (20261224052013, 20261228151437); none holds a credential, a key or a token. A grant takes no lock
-- that a read or a write of the table waits on.
do $$
begin
    if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        return;
    end if;
    grant select (answered_status_created_at, answered_status_id, copy_seq, copy_wait_through) on public.ci_receipt_debts to dispatch_reader;
end
$$;
