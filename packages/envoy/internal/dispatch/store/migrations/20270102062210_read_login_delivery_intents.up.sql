-- The read login reads the public rows of delivery_intents alone while its rules are on.
-- Another change can have dropped the table.
set local lock_timeout = '500ms';
do $$
begin
  if to_regclass('public.delivery_intents') is null then
    return;
  end if;
  create policy dispatch_read_login on public.delivery_intents as restrictive for select to dispatch_reader, dispatch_row_limited
    using ((select public.dispatch_reads_every_row()) or (public.dispatch_read_rules_planned() and ("delivery_intents"."project_key" in (select unnest(((select public.dispatch_read_public_projects()))::text[])) or ("delivery_intents"."project_key" is null and ((false) or ("delivery_intents"."owner" is not null and "delivery_intents"."parties" && (array[]::text[])::text[])))) and ((((select coalesce(jsonb_object_agg(k, 1), '{}') from unnest(((select public.dispatch_read_public_projects()))::text[]) k) ?& "delivery_intents"."target_project_keys" and array_position("delivery_intents"."target_project_keys", null) is null)) or ("delivery_intents"."target_project_keys" is null and (false))) and ((not "delivery_intents"."target_owner_required" or (false) or "delivery_intents"."target_parties" && (array[]::text[])::text[]) or ("delivery_intents"."target_owner_required" is null and (false)))));
end
$$;
