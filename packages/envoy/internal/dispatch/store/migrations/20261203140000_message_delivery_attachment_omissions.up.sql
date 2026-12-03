-- Only a confirmed private delivery records its omissions; nothing backfills earlier attempts.
alter table message_deliveries add column attachment_omissions jsonb;
