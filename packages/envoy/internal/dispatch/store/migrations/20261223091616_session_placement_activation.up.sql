-- Boot creates an empty receipt table and read-only catalog checks. Only the
-- explicit owner command attaches the placement triggers and writes a receipt.
create table public.session_placement_activation (
  singleton boolean primary key default true constraint placement_singleton check (singleton),
  activated_at timestamptz not null default clock_timestamp(),
  registered_commits text[] not null constraint placement_registered_commits check (cardinality(registered_commits) > 0)
);
-- Public schema default grants include the request role. With row security on
-- and no policies, that role cannot read or forge the owner's receipt.
alter table public.session_placement_activation enable row level security;

create function public.dispatch_placement_trigger_definitions()
returns table (name text, definition text)
language sql immutable set search_path = pg_catalog as $$
  select t.name, format('CREATE TRIGGER %s AFTER %s ON public.agent_sessions FOR EACH ROW WHEN ((%s)) EXECUTE FUNCTION public.%s()',
    t.name, e.event, e.predicate, f.name)
  from (values ('agent_sessions_rekey_messages', 'dispatch_rekey_session_messages'),
               ('agent_sessions_reread_message_document_targets', 'dispatch_reread_message_block_targets')) f(prefix, name)
  cross join (values ('placed', 'INSERT', 'new.project_key IS NOT NULL'),
                     ('moved', 'UPDATE OF project_key', 'old.project_key IS DISTINCT FROM new.project_key')) e(suffix, event, predicate)
  cross join lateral (select f.prefix || '_' || e.suffix as name) t
$$;

create function public.dispatch_placement_trigger_state()
returns table (name text, expected text, actual text, enabled "char")
language sql stable set search_path = pg_catalog as $$
  select d.name, d.definition, pg_get_triggerdef(t.oid), t.tgenabled
  from public.dispatch_placement_trigger_definitions() d
  left join pg_trigger t on t.tgrelid = 'public.agent_sessions'::regclass
    and t.tgname::text = d.name and not t.tgisinternal
$$;

-- The slice 6 migration calls this before changing any policies. This guard
-- does not attach triggers, repair keys or stand in for the fresh key census.
create function public.dispatch_require_session_placement_activation() returns void
language plpgsql stable set search_path = pg_catalog as $$
declare bad text;
begin
  if not exists (select from public.session_placement_activation where singleton) then
    raise exception 'session placement has no activation record';
  end if;
  select string_agg(name, ', ' order by name) into bad
  from public.dispatch_placement_trigger_state()
  where actual is distinct from expected or enabled is distinct from 'O'::"char";
  if bad is not null then
    raise exception 'session placement triggers missing, disabled or different: %', bad;
  end if;
end $$;
