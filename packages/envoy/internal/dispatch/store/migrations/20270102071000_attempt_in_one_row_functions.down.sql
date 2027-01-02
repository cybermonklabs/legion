-- 20270102071000_attempt_in_one_row_functions.down.sql
--
-- Rolling back past this release is an image rollback alone. Run this only after
-- 20270102071010_attempt_in_one_row.down.sql, which takes the triggers that run these functions.
drop function public.delivery_attempt_notify();
drop function public.attempt_to_kept_delivery_expiries();
drop function public.kept_delivery_expiry_to_attempts();
drop function public.attempt_to_delivery_intents();
drop function public.delivery_intents_to_attempt();
drop function public.delivery_attempt_wait_key(uuid, text, bigint);
