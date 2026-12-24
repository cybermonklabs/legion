-- An older process does not understand exact edits, so the database refuses its writes to held choices.
-- During rollback, stop opening offers and keep the fence and a compatible answer path
-- until every open exact offer is answered or explicitly retracted.
create function public.dispatch_permit_exact_ask(operation text, ask_id uuid) returns void
language plpgsql as $$
begin
  perform set_config('dispatch.exact_ask', operation || ':' || ask_id::text, true);
end;
$$;

create function public.dispatch_fence_exact_ask() returns trigger
language plpgsql as $$
declare
  permit text := current_setting('dispatch.exact_ask', true);
begin
  if tg_op = 'INSERT' then
    if permit is not distinct from 'offer:' || new.id::text and new.state = 'open' then
      return new;
    end if;
  elsif tg_op = 'DELETE' then
    if old.state <> 'open' then
      return old;
    end if;
  elsif row(old.id, old.issue_key, old.artifact_id, old.block_artifact_id, old.block_id, old.kind,
            old.options, old.question, old.multiple, old.anchor - array['quote', 'orphaned'], old.asked_of, old.author,
            old.urgency, old.edited_at, old.approval)
        is not distinct from
        row(new.id, new.issue_key, new.artifact_id, new.block_artifact_id, new.block_id, new.kind,
            new.options, new.question, new.multiple, new.anchor - array['quote', 'orphaned'], new.asked_of, new.author,
            new.urgency, new.edited_at, new.approval) then
    if row(old.state, old.answer, old.resolution) is not distinct from row(new.state, new.answer, new.resolution) then
      return new;
    end if;
    if old.state = 'open' and (
        (permit = 'answer:' || old.id::text and new.state = 'answered' and jsonb_typeof(new.answer->'exact_edit') = 'object') or
        (permit = 'retract:' || old.id::text and new.state = 'resolved' and new.resolution->>'kind' = 'retracted')) then
      return new;
    end if;
  end if;
  raise exception 'the exact-edit ask requires a compatible server and an explicit decision' using errcode = '23514';
end;
$$;

create trigger dispatch_exact_ask_insert before insert on public.asks
  for each row when (new.options @> '[{"exact_edit":{}}]') execute function public.dispatch_fence_exact_ask();
create trigger dispatch_exact_ask_update before update on public.asks
  for each row when (old.options @> '[{"exact_edit":{}}]' or new.options @> '[{"exact_edit":{}}]') execute function public.dispatch_fence_exact_ask();
create trigger dispatch_exact_ask_delete before delete on public.asks
  for each row when (old.options @> '[{"exact_edit":{}}]') execute function public.dispatch_fence_exact_ask();
alter table public.asks enable always trigger dispatch_exact_ask_insert;
alter table public.asks enable always trigger dispatch_exact_ask_update;
alter table public.asks enable always trigger dispatch_exact_ask_delete;
