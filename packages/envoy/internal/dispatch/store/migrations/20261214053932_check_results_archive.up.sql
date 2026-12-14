-- Inheritance keeps the deployed readers' parent SELECTs lossless without a reader cutover.
-- The existing parents take SHARE UPDATE EXCLUSIVE for inheritance and SHARE ROW EXCLUSIVE
-- for triggers, never ACCESS EXCLUSIVE. No existing result or held row is rewritten.
create table public.check_results_cold (
    primary key (id),
    foreign key (issue_key) references public.issues (key) on delete cascade,
    foreign key (check_issue_key) references public.issues (key) on delete cascade,
    foreign key (check_artifact_id) references public.artifacts (id) on delete cascade
) inherits (public.check_results);

create index check_results_cold_check on public.check_results_cold (check_artifact_id, check_block_id, created_at desc);
create index check_results_cold_issue on public.check_results_cold (issue_key);
create index check_results_cold_id_text on public.check_results_cold ((id::text));
create index check_results_cold_live on public.check_results_cold (check_subject) where check_subject <> '';

create table public.check_result_retractions_cold (
    primary key (result_id),
    foreign key (result_id) references public.check_results_cold (id) on delete cascade
) inherits (public.check_result_retractions);

-- A NOT VALID parent CHECK still rejects new child inserts. Grandfathered exceptions remain
-- hot, unchanged; deriving every CHECK here avoids treating the role check as the only one.
do $$
declare predicate text;
begin
    select string_agg('(' || pg_get_expr(conbin, conrelid) || ')', ' and ' order by conname)
      into predicate
      from pg_constraint
     where conrelid = 'public.check_results'::regclass and contype = 'c' and not connoinherit;
    execute 'create function public.check_result_archivable(public.check_results) returns boolean language sql stable as '
         || quote_literal('select coalesce(' || coalesce(predicate, 'true') || ', true) from (select ($1).*) r');
end $$;

-- Table-local primary keys do not prevent a hot/cold duplicate. The ID lock also serializes
-- direct old-writer inserts with a transfer before either checks the other physical table.
create function public.check_result_disjoint_id() returns trigger language plpgsql as $$
declare logical_id uuid; duplicate boolean;
begin
    if tg_argv[0] = 'id' then logical_id := new.id;
    else logical_id := new.result_id;
    end if;
    perform pg_advisory_xact_lock(hashtextextended(logical_id::text, 7337));
    execute format('select exists (select 1 from only public.%I where %I = $1)', tg_argv[1], tg_argv[0])
       into duplicate using logical_id;
    if duplicate then
        raise unique_violation using message = 'result ID already exists in the other storage tier';
    end if;
    return new;
end $$;

create trigger check_results_disjoint before insert or update of id on public.check_results
    for each row execute function public.check_result_disjoint_id('id', 'check_results_cold');
create trigger check_results_cold_disjoint before insert or update of id on public.check_results_cold
    for each row execute function public.check_result_disjoint_id('id', 'check_results');
create trigger check_result_retractions_disjoint before insert or update of result_id on public.check_result_retractions
    for each row execute function public.check_result_disjoint_id('result_id', 'check_result_retractions_cold');
create trigger check_result_retractions_cold_disjoint before insert or update of result_id on public.check_result_retractions_cold
    for each row execute function public.check_result_disjoint_id('result_id', 'check_result_retractions');

-- An older retention writer's unqualified parent DELETE must not erase archived evidence.
-- Foreign-key cascades remain authoritative, and transfers name the one ID they may move.
create function public.check_result_protect_cold() returns trigger language plpgsql as $$
declare logical_id uuid;
begin
    if tg_argv[0] = 'id' then logical_id := old.id;
    else logical_id := old.result_id;
    end if;
    if pg_trigger_depth() > 1 or current_setting('dispatch.result_transfer', true) = logical_id::text then
        return old;
    end if;
    return null;
end $$;
create trigger check_results_cold_protected before delete on public.check_results_cold
    for each row execute function public.check_result_protect_cold('id');
create trigger check_result_retractions_cold_protected before delete on public.check_result_retractions_cold
    for each row execute function public.check_result_protect_cold('result_id');

-- Child statements do not fire their parent's statement triggers. Equal and opposite deltas
-- make archival and promotion invisible to logical search/graph coverage counts.
create trigger search_coverage_check_results_cold_insert after insert on public.check_results_cold
    referencing new table as new_rows
    for each statement execute function public.search_coverage_count_rows('result');
create trigger search_coverage_check_results_cold_delete after delete on public.check_results_cold
    referencing old table as old_rows
    for each statement execute function public.search_coverage_count_rows('result');

create function public.archive_check_results(ids uuid[]) returns bigint language plpgsql as $$
declare
    result public.check_results%rowtype;
    retraction public.check_result_retractions%rowtype;
    moved bigint := 0;
begin
    for result in select r.* from only public.check_results r where r.id = any(ids) order by r.id for update loop
        if not public.check_result_archivable(result) then continue; end if;
        perform pg_advisory_xact_lock(hashtextextended(result.id::text, 7337));
        retraction := null;
        delete from only public.check_result_retractions where result_id = result.id returning * into retraction;
        delete from only public.check_results where id = result.id;
        insert into public.check_results_cold select result.*;
        if retraction.result_id is not null then
            insert into public.check_result_retractions_cold select retraction.*;
        end if;
        moved := moved + 1;
    end loop;
    return moved;
end $$;

-- A BEFORE bridge returns NEW so the unmodified INSERT RETURNING still returns its row.
-- The referenced hot PK must exist before PostgreSQL checks the old retraction's FK.
create function public.check_result_promote_for_retraction() returns trigger language plpgsql as $$
declare
    result public.check_results%rowtype;
    retraction public.check_result_retractions%rowtype;
    previous_transfer text;
begin
    perform pg_advisory_xact_lock(hashtextextended(new.result_id::text, 7337));
    select r.* into result from only public.check_results_cold r where r.id = new.result_id for update;
    if not found then return new; end if;
    previous_transfer := current_setting('dispatch.result_transfer', true);
    perform set_config('dispatch.result_transfer', new.result_id::text, true);
    delete from only public.check_result_retractions_cold where result_id = new.result_id returning * into retraction;
    delete from only public.check_results_cold where id = new.result_id;
    insert into public.check_results select result.*;
    if retraction.result_id is not null then
        insert into public.check_result_retractions select retraction.*;
    end if;
    perform set_config('dispatch.result_transfer', coalesce(previous_transfer, ''), true);
    return new;
end $$;
create trigger check_result_retractions_00_promote before insert on public.check_result_retractions
    for each row execute function public.check_result_promote_for_retraction();

-- A new cursor cannot mistake a completed destructive run for a completed archive run.
create table public.check_results_archive (
    id boolean primary key default true check (id),
    cursor_closed_at timestamptz,
    cursor_issue_key text,
    run_started_at timestamptz,
    run_ended_at timestamptz,
    first_run_ended_at timestamptz,
    issues_judged bigint not null default 0,
    results_archived bigint not null default 0,
    check ((cursor_closed_at is null) = (cursor_issue_key is null))
);
insert into public.check_results_archive default values;
