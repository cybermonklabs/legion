-- A row that names an item, a commit, a document, a component or a project that is not stored takes a shared lock on that name.
-- The insert of it takes the lock alone, so it waits for such a row and then gives it its keys. The table lock lets every open
-- insert end first: one from before these triggers would take no lock.
set local lock_timeout = '500ms';
lock table public.pull_request_item_heads, public.pull_request_items, public.artifacts, public.components, public.projects in share row exclusive mode nowait;
create or replace function public.pull_request_items_value_lock() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if not exists (select from public.pull_request_items held where held.repo = new.repo and held.number = new.number) then
        perform pg_advisory_xact_lock(1397052244, hashtext('pull_request_items ' || nullif(new.repo || '#' || new.number, '')));
    end if;
    return new;
end $$;
revoke all on function public.pull_request_items_value_lock() from public, dispatch_app, dispatch_row_limited;
create trigger pull_request_items_value_lock before insert on public.pull_request_items for each row execute function public.pull_request_items_value_lock();
create or replace function public.pull_request_item_heads_value_lock() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if not exists (select from public.pull_request_item_heads held where held.repo = new.repo and held.number = new.number and held.head_sha = new.head_sha and held.head_ref = new.head_ref and held.read_via = new.read_via) then
        perform pg_advisory_xact_lock(1397052244, hashtext('pull_request_item_heads ' || nullif(new.head_sha, '')));
    end if;
    return new;
end $$;
revoke all on function public.pull_request_item_heads_value_lock() from public, dispatch_app, dispatch_row_limited;
create trigger pull_request_item_heads_value_lock before insert on public.pull_request_item_heads for each row execute function public.pull_request_item_heads_value_lock();
create or replace function public.artifacts_value_lock() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if not exists (select from public.artifacts held where held.id = new.id) then
        perform pg_advisory_xact_lock(1397052244, hashtext('artifacts ' || nullif(coalesce(new.issue_key, new.project_key) || '/' || new.slug, '')));
    end if;
    return new;
end $$;
revoke all on function public.artifacts_value_lock() from public, dispatch_app, dispatch_row_limited;
create trigger artifacts_value_lock before insert on public.artifacts for each row execute function public.artifacts_value_lock();
create or replace function public.components_value_lock() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if not exists (select from public.components held where held.project_key = new.project_key and held.id = new.id) then
        perform pg_advisory_xact_lock(1397052244, hashtext('components ' || nullif(new.project_key || '/' || new.id, '')));
    end if;
    return new;
end $$;
revoke all on function public.components_value_lock() from public, dispatch_app, dispatch_row_limited;
create trigger components_value_lock before insert on public.components for each row execute function public.components_value_lock();
create or replace function public.projects_value_lock() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if not exists (select from public.projects held where held.key = new.key) then
        perform pg_advisory_xact_lock(1397052244, hashtext('projects ' || nullif(new.key, '')));
    end if;
    return new;
end $$;
revoke all on function public.projects_value_lock() from public, dispatch_app, dispatch_row_limited;
create trigger projects_value_lock before insert on public.projects for each row execute function public.projects_value_lock();
