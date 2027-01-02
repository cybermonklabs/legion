set local lock_timeout = '1s';
lock table ci_receipt_debts, ci_event_positions, ci_receipt_commits in access exclusive mode nowait;

drop trigger ci_receipt_debts_unsettle on ci_receipt_debts;
drop function ci_receipt_debts_unsettle();
drop trigger ci_receipt_debts_settle on ci_receipt_debts;
drop function ci_receipt_debts_settle();

alter table ci_receipt_debts drop column delivery_settled_at;
alter table ci_event_positions
    drop column ledger_checked_epoch,
    drop column ledger_checked_consumer_created,
    drop column ledger_checked_seq;
alter table ci_receipt_commits drop column verified;
