alter table doc_settlements_pending
    drop column retry_at,
    drop column stops;
