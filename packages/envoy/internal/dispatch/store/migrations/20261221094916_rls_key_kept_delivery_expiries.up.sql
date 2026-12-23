alter table public.kept_delivery_expiries add column project_key text;
alter table public.kept_delivery_expiries add column owner text;
alter table public.kept_delivery_expiries add column parties text[];
create trigger kept_delivery_expiries_keys before insert or update of post_kind, post_id on public.kept_delivery_expiries
  for each row execute function public.dispatch_keys_from_post();
