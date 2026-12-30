set local lock_timeout = '500ms';
alter table public.session_owners drop column token_issued_at;
