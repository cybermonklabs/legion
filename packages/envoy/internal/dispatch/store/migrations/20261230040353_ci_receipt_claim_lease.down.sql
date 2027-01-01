alter table ci_receipt_debts drop column answer_after, drop column lease_through, drop column claimed_at;
delete from schema_migrations where version = 20261230040353;
