-- Privacy preparations change which deployment-wide access mode a receiver may use.
set local lock_timeout = '3s';
create function public.project_privacy_preparations_access_changed() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
begin
    perform pg_notify('dispatch_access_changed', '');
    return null;
end
$$;
revoke all on function public.project_privacy_preparations_access_changed() from public;
create trigger project_privacy_preparations_access_changed
    after insert or update or delete or truncate on public.project_privacy_preparations
    for each statement execute function public.project_privacy_preparations_access_changed();
