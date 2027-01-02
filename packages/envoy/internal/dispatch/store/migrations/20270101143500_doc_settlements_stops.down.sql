alter table doc_settlements_pending
    drop column retry_at,
    drop column stops;
delete from schema_migrations where version = 20270101143500;
