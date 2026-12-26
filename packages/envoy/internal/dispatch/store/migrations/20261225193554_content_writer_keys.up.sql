-- Content writers retain the writing credential's project and person without treating a session name as a person.
-- Nullable protection columns and trigger maintenance leave earlier writers compatible; committed fills handle stored rows.
create function public.dispatch_writer_keys(actor jsonb, held_project text, held_person text, recorded boolean, fallback_owner text, recipient text,
    out project_key text, out owner text, out parties text[], out writer_project text,
    out writer_project_known boolean, out writer_origin text, out recipient_project text)
language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    writer_session text;
    recipient_person text;
    writer_person text;
begin
    writer_session := coalesce(case when actor ->> 'kind' = 'session' then actor ->> 'id' else actor -> 'act' ->> 'session' end,
        case when fallback_owner like 'session:%' then substring(fallback_owner from 9) end);
    writer_person := case when recorded then held_person when actor ->> 'kind' = 'user' then actor ->> 'id' end;
    writer_project := case when recorded then held_project else nullif(actor ->> 'project', '') end;
    writer_project_known := recorded or coalesce(jsonb_typeof(actor) = 'object', false);
    writer_origin := case when recorded then 'credential' when writer_project_known then 'legacy-actor' else 'unknown' end;
    project_key := writer_project;
    if project_key is null and writer_session is not null then
        select held.project_key into project_key from public.agent_sessions held
        where held.id = writer_session and held.placed_by_broker;
        if project_key is not null then writer_origin := 'broker-session'; end if;
    end if;
    if recipient like 'session:%' then
        select case when held.placed_by_broker or held.person is not null then held.project_key end, held.person
        into recipient_project, recipient_person from public.agent_sessions held where held.id = substring(recipient from 9);
    elsif recipient like 'person:%' then
        recipient_person := substring(recipient from 8);
    end if;
    if project_key is null and recipient_project is not null then writer_origin := 'recipient'; end if;
    project_key := coalesce(project_key, recipient_project);
    if project_key is null then
        if writer_project_known then writer_origin := 'owner'; end if;
        owner := coalesce(case actor ->> 'kind' when 'user' then 'person:' || nullif(actor ->> 'id', '') when 'session' then 'session:' || nullif(actor ->> 'id', '') end, fallback_owner, 'deployment');
        parties := array(select distinct person from unnest(array[writer_person, recipient_person, case when actor ->> 'kind' = 'user' then actor ->> 'id' end]) person where person is not null and person <> '' order by person);
        parties := array(select 'person:' || person from unnest(parties) person);
    end if;
end
$$;
revoke all on function public.dispatch_writer_keys(jsonb, text, text, boolean, text, text) from public;
grant execute on function public.dispatch_writer_keys(jsonb, text, text, boolean, text, text) to dispatch_app;

create function public.dispatch_title_writer_keys(actor jsonb, held_project text, held_person text, recorded boolean, fallback_owner text, recipient text,
    out project_key text, out owner text, out parties text[], out writer_project text,
    out writer_project_known boolean, out writer_origin text, out recipient_project text)
language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if coalesce(recorded, false) or coalesce(jsonb_typeof(actor) = 'object', false) then
        select * into project_key, owner, parties, writer_project, writer_project_known, writer_origin, recipient_project
        from public.dispatch_writer_keys(actor, held_project, held_person, recorded, fallback_owner, recipient);
    else
        owner := fallback_owner;
        parties := '{}'::text[];
        writer_project_known := false;
        writer_origin := 'unknown';
    end if;
end
$$;
revoke all on function public.dispatch_title_writer_keys(jsonb, text, text, boolean, text, text) from public;
grant execute on function public.dispatch_title_writer_keys(jsonb, text, text, boolean, text, text) to dispatch_app;

alter table public.session_titles add column writer_actor jsonb;
alter table public.message_deliveries add column error_author jsonb;
alter table public.comment_deliveries add column error_author jsonb;
alter table public.write_suggestions add column suggested_project_key text;
alter table public.asks add column previous_project_key text, add column previous_parties text[];
alter table public.comments add column previous_project_key text, add column previous_parties text[];
alter table public.messages add column previous_project_key text, add column previous_parties text[];
alter table public.request_keys add column source_relation text, add column source_id text;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (writer_actor) on public.session_titles to dispatch_reader;
    grant select (error_author) on public.message_deliveries to dispatch_reader;
    grant select (error_author) on public.comment_deliveries to dispatch_reader;
    grant select (suggested_project_key) on public.write_suggestions to dispatch_reader;
    grant select (previous_project_key, previous_parties) on public.asks to dispatch_reader;
    grant select (previous_project_key, previous_parties) on public.comments to dispatch_reader;
    grant select (previous_project_key, previous_parties) on public.messages to dispatch_reader;
    grant select (source_relation, source_id) on public.request_keys to dispatch_reader;
  end if;
end
$$;
