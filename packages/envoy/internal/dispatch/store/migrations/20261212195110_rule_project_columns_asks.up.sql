set local lock_timeout = '16s';

alter table public.asks add column rule_project text;
