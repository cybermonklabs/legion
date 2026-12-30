create view public.search_text_versions_ended as
select v.*, coalesce((select min(l.started_at) from public.search_text_versions l
                       where l.kind = v.kind and l.id = v.id and l.event_seq > v.event_seq), 'infinity'::timestamptz) as ended_at
  from public.search_text_versions v;
