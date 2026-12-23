create trigger artifacts_before_stamp before insert on public.artifacts
  for each row execute function public.dispatch_stamp_writer('created_by');
create trigger asks_before_stamp before insert on public.asks
  for each row execute function public.dispatch_stamp_writer('author');
create trigger comments_before_stamp before insert on public.comments
  for each row execute function public.dispatch_stamp_writer('author');
create trigger events_before_stamp before insert on public.events
  for each row execute function public.dispatch_stamp_writer('actor');

-- A copy uses the source's evidence even when the source predates any writer stamp.
create function public.dispatch_stamp_event_source() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  message uuid := public.dispatch_message_event_id(new.type, new.payload);
  named_item text;
  document uuid;
  stamp record;
begin
  if message is not null then
    select m.writer_session, m.writer_generation, m.writer_person into stamp from public.messages m where m.id = message;
    if found then
      new.writer_session := stamp.writer_session;
      new.writer_generation := stamp.writer_generation;
      new.writer_person := stamp.writer_person;
      return new;
    end if;
  end if;
  if new.type like 'comment.%' then
    named_item := coalesce(new.payload->>'comment_id', new.payload->>'id');
    if named_item ~* '^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$' then
      select c.writer_session, c.writer_generation, c.writer_person into stamp from public.comments c where c.id = named_item::uuid;
      if found then
        new.writer_session := stamp.writer_session;
        new.writer_generation := stamp.writer_generation;
        new.writer_person := stamp.writer_person;
        return new;
      end if;
    end if;
  elsif new.type like 'ask.%' then
    named_item := coalesce(new.payload->>'ask_id', new.payload->>'id');
    if named_item ~* '^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$' then
      select a.writer_session, a.writer_generation, a.writer_person into stamp from public.asks a where a.id = named_item::uuid;
      if found then
        new.writer_session := stamp.writer_session;
        new.writer_generation := stamp.writer_generation;
        new.writer_person := stamp.writer_person;
        return new;
      end if;
    end if;
  end if;
  document := coalesce(new.artifact_id, public.dispatch_document_reference_of_event(
    new.project_key, new.issue_key, new.artifact_id, new.type, new.payload));
  if document is not null then
    select a.writer_session, a.writer_generation, a.writer_person into stamp from public.artifacts a where a.id = document;
    if found then
      new.writer_session := stamp.writer_session;
      new.writer_generation := stamp.writer_generation;
      new.writer_person := stamp.writer_person;
    end if;
  end if;
  return new;
end $$;
revoke execute on function public.dispatch_stamp_event_source() from public;
grant execute on function public.dispatch_stamp_event_source() to dispatch_app;
create trigger events_copy_writer_stamp before insert on public.events
  for each row execute function public.dispatch_stamp_event_source();

-- Append a proved person only to an owner-form key, never to a project key or an unstamped row.
create function public.dispatch_apply_writer_party() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
begin
  if new.writer_generation is not null and new.writer_person is not null then
    if tg_table_name = 'events' then
      new.subject_parties := public.dispatch_author_parties(new.subject_parties, new.writer_person);
    elsif new.parties is not null and not ('person:' || new.writer_person = any(new.parties)) then
      new.parties := new.parties || array['person:' || new.writer_person];
    end if;
  end if;
  return new;
end $$;
create trigger events_writer_party before insert on public.events
  for each row execute function public.dispatch_apply_writer_party();
create trigger artifacts_writer_party before insert on public.artifacts
  for each row execute function public.dispatch_apply_writer_party();
create trigger asks_writer_party before insert on public.asks
  for each row execute function public.dispatch_apply_writer_party();
create trigger comments_writer_party before insert on public.comments
  for each row execute function public.dispatch_apply_writer_party();

create function public.dispatch_expiry_writer_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  select e.writer_session, e.writer_generation, e.writer_person
  into new.writer_session, new.writer_generation, new.writer_person from public.events e where e.id = new.event_id;
  if new.writer_generation is not null and new.writer_person is not null then
    new.parties := public.dispatch_author_parties(new.parties, new.writer_person);
  end if;
  return new;
end $$;
revoke execute on function public.dispatch_expiry_writer_stamp() from public;
grant execute on function public.dispatch_expiry_writer_stamp() to dispatch_app;
create trigger outbox_role_copy_expiries_writer_stamp before insert or update of event_id on public.outbox_role_copy_expiries
  for each row execute function public.dispatch_expiry_writer_stamp();

create or replace function public.dispatch_comment_owner(comment uuid, out project_key text, out owner text, out parties text[])
language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$
  select k.project_key, k.owner, case when c.writer_generation is not null and c.writer_person is not null
    then public.dispatch_author_parties(k.parties, c.writer_person) else k.parties end
  from public.comments c cross join lateral public.dispatch_item_owner(c.issue_key, c.artifact_id) k where c.id = $1
$$;

create or replace function public.dispatch_ask_owner(ask uuid, out project_key text, out owner text, out parties text[])
language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$
  select k.project_key, k.owner, case when a.writer_generation is not null and a.writer_person is not null
    then public.dispatch_author_parties(k.parties, a.writer_person) else k.parties end
  from public.asks a cross join lateral public.dispatch_item_owner(a.issue_key, a.artifact_id) k where a.id = $1
$$;
