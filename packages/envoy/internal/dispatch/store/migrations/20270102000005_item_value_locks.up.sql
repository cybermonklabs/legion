-- A row that names an item, a commit, a document, a component or a project that is not stored takes a shared lock on that name.
-- The insert of it takes the lock alone, so it waits for such a row and then gives it its keys. The table lock lets every open
-- insert end first: one from before these triggers would take no lock.
set local lock_timeout = '500ms';
lock table public.pull_request_item_heads, public.pull_request_items, public.artifacts, public.components, public.projects in share row exclusive mode nowait;
create or replace function public.pull_request_items_value_lock() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if not exists (select from public.pull_request_items held where held.repo = new.repo and held.number = new.number) then
        declare
            v_limit constant integer := nullif(current_setting('dispatch.value_lock_limit', true), '');
            v_before constant text := current_setting('lock_timeout');
            v_key integer;
        begin
            for v_key in select distinct ((hashtext('pull_request_items') & -1024) | (hashtext(nullif(value, '')) & 1023)) as key from unnest(array[new.repo || '#' || new.number]) value order by key loop
                if v_limit is not null then
                    perform set_config('lock_timeout', greatest(1, v_limit - 1000 * extract(epoch from clock_timestamp() - statement_timestamp()))::integer::text, true);
                end if;
                perform pg_advisory_xact_lock(1397052244, v_key);
            end loop;
            if v_limit is not null then
                perform set_config('lock_timeout', v_before, true);
            end if;
        end;
    end if;
    return new;
end $$;
revoke all on function public.pull_request_items_value_lock() from public, dispatch_app, dispatch_row_limited;
create trigger pull_request_items_value_lock before insert on public.pull_request_items for each row execute function public.pull_request_items_value_lock();
create or replace function public.pull_request_item_heads_value_lock() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if not exists (select from public.pull_request_item_heads held where held.repo = new.repo and held.number = new.number and held.head_sha = new.head_sha and held.head_ref = new.head_ref and held.read_via = new.read_via) then
        declare
            v_limit constant integer := nullif(current_setting('dispatch.value_lock_limit', true), '');
            v_before constant text := current_setting('lock_timeout');
            v_key integer;
        begin
            for v_key in select distinct ((hashtext('pull_request_item_heads') & -1024) | (hashtext(nullif(value, '')) & 1023)) as key from unnest(array[new.head_sha]) value order by key loop
                if v_limit is not null then
                    perform set_config('lock_timeout', greatest(1, v_limit - 1000 * extract(epoch from clock_timestamp() - statement_timestamp()))::integer::text, true);
                end if;
                perform pg_advisory_xact_lock(1397052244, v_key);
            end loop;
            if v_limit is not null then
                perform set_config('lock_timeout', v_before, true);
            end if;
        end;
    end if;
    return new;
end $$;
revoke all on function public.pull_request_item_heads_value_lock() from public, dispatch_app, dispatch_row_limited;
create trigger pull_request_item_heads_value_lock before insert on public.pull_request_item_heads for each row execute function public.pull_request_item_heads_value_lock();
create or replace function public.artifacts_value_lock() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if not exists (select from public.artifacts held where held.id = new.id) then
        declare
            v_limit constant integer := nullif(current_setting('dispatch.value_lock_limit', true), '');
            v_before constant text := current_setting('lock_timeout');
            v_key integer;
        begin
            for v_key in select distinct ((hashtext('artifacts') & -1024) | (hashtext(nullif(value, '')) & 1023)) as key from unnest(array[coalesce(new.issue_key, new.project_key) || '/' || new.slug]) value order by key loop
                if v_limit is not null then
                    perform set_config('lock_timeout', greatest(1, v_limit - 1000 * extract(epoch from clock_timestamp() - statement_timestamp()))::integer::text, true);
                end if;
                perform pg_advisory_xact_lock(1397052244, v_key);
            end loop;
            if v_limit is not null then
                perform set_config('lock_timeout', v_before, true);
            end if;
        end;
    end if;
    return new;
end $$;
revoke all on function public.artifacts_value_lock() from public, dispatch_app, dispatch_row_limited;
create trigger artifacts_value_lock before insert on public.artifacts for each row execute function public.artifacts_value_lock();
create or replace function public.components_value_lock() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if not exists (select from public.components held where held.project_key = new.project_key and held.id = new.id) then
        declare
            v_limit constant integer := nullif(current_setting('dispatch.value_lock_limit', true), '');
            v_before constant text := current_setting('lock_timeout');
            v_key integer;
        begin
            for v_key in select distinct ((hashtext('components') & -1024) | (hashtext(nullif(value, '')) & 1023)) as key from unnest(array[new.project_key || '/' || new.id]) value order by key loop
                if v_limit is not null then
                    perform set_config('lock_timeout', greatest(1, v_limit - 1000 * extract(epoch from clock_timestamp() - statement_timestamp()))::integer::text, true);
                end if;
                perform pg_advisory_xact_lock(1397052244, v_key);
            end loop;
            if v_limit is not null then
                perform set_config('lock_timeout', v_before, true);
            end if;
        end;
    end if;
    return new;
end $$;
revoke all on function public.components_value_lock() from public, dispatch_app, dispatch_row_limited;
create trigger components_value_lock before insert on public.components for each row execute function public.components_value_lock();
create or replace function public.projects_value_lock() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if not exists (select from public.projects held where held.key = new.key) then
        declare
            v_limit constant integer := nullif(current_setting('dispatch.value_lock_limit', true), '');
            v_before constant text := current_setting('lock_timeout');
            v_key integer;
        begin
            for v_key in select distinct ((hashtext('projects') & -1024) | (hashtext(nullif(value, '')) & 1023)) as key from unnest(array[new.key]) value order by key loop
                if v_limit is not null then
                    perform set_config('lock_timeout', greatest(1, v_limit - 1000 * extract(epoch from clock_timestamp() - statement_timestamp()))::integer::text, true);
                end if;
                perform pg_advisory_xact_lock(1397052244, v_key);
            end loop;
            if v_limit is not null then
                perform set_config('lock_timeout', v_before, true);
            end if;
        end;
    end if;
    return new;
end $$;
revoke all on function public.projects_value_lock() from public, dispatch_app, dispatch_row_limited;
create trigger projects_value_lock before insert on public.projects for each row execute function public.projects_value_lock();
