set lock_timeout = '1s';

drop function ci_receipt_exact_copy_seq(bigint, bigint);

alter table ci_receipt_debts
    drop column copy_seq,
    drop column answered_status_created_at,
    drop column answered_status_id,
    drop column copy_wait_through;
