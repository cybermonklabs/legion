alter table public.outbox_role_copy_expiries add column writer_session text;
alter table public.outbox_role_copy_expiries add column writer_generation text;
alter table public.outbox_role_copy_expiries add column writer_person text;
