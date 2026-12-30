-- A permit bound by the operator records its quarantine separately from a candidate listener's ACK.
set local lock_timeout = '3s';
alter table public.historical_dispatch_mail add column operator_quarantined_at timestamptz;
