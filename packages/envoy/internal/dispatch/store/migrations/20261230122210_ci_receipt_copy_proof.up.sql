set lock_timeout = '1s';

alter table ci_receipt_debts
    add column copy_seq bigint,
    add column answered_status_created_at timestamptz,
    add column answered_status_id bigint;
