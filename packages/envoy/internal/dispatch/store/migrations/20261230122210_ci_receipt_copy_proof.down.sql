set lock_timeout = '1s';

alter table ci_receipt_debts
    drop column copy_seq,
    drop column answered_status_created_at,
    drop column answered_status_id;
