-- pgmigrate:statement-timeout 1s
set local lock_timeout = '500ms';

alter table public.server_processes
    -- squawk-ignore prefer-bigint-over-int
    add column build_floor integer not null default 0;
