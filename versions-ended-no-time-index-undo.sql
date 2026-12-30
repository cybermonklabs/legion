create index search_text_versions_ended_kind_id_started_at_event_seq_idx
  on public.search_text_versions_ended (kind, id, started_at) include (event_seq);
