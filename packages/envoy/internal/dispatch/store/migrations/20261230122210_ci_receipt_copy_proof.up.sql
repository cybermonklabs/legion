set lock_timeout = '1s';

alter table ci_receipt_debts add column copy_seq bigint;
