CREATE OR REPLACE FUNCTION public.delivery_change_log(p_kind text, p_run_kind text, p_repo text, p_ref text, p_old timestamp with time zone, p_new timestamp with time zone)
 RETURNS void
 LANGUAGE plpgsql
AS $function$
begin
  perform pg_advisory_xact_lock(6900, 0);
  insert into delivery_changes (kind, run_kind, repo, ref, t_old, t_new)
    values (p_kind, p_run_kind, p_repo, p_ref, p_old, p_new);
  perform pg_notify('delivery_changes', '');
end $function$
