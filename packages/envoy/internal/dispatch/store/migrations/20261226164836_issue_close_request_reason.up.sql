-- Keep the reason that identifies a request even when the reply explains a refusal.
alter table issue_close_requests add column request_reason text not null default '';
