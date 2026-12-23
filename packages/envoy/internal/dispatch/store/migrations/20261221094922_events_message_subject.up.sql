-- pgmigrate:non-transactional
create index concurrently if not exists events_message_subject on public.events (public.dispatch_message_event_id(type, payload))
  where public.dispatch_message_event_id(type, payload) is not null;
