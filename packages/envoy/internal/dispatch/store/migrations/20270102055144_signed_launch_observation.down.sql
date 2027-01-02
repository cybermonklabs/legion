set local lock_timeout = '3s';

drop trigger record_pull_launch_receipt_order on public.applied_deliveries;
drop function public.record_pull_launch_receipt_order();
alter table public.applied_deliveries drop column pull_launch_receipt_order;

drop trigger invalidate_signed_launch_observation on public.pull_request_heads;
drop function public.invalidate_signed_launch_observation();
alter table public.pull_request_heads
    drop column signed_launch_observation,
    drop column signed_launch_facts_order;
drop sequence public.pull_launch_write_order;
