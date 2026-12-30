set local lock_timeout = '3s';
alter table public.events drop column "private_at_write";
