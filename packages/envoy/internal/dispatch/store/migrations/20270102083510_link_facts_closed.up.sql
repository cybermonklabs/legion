-- 20270102065010_link_facts_closed.up.sql: graph_tuples takes no new fact that repeats a link of a text.
--
-- repeats_text_link says which facts those are: the links that a block of a document states, without decided_by, which no
-- text states, and the links that shaped a question. Nothing adds or changes one from here on. A change of the access
-- columns passes, and the removal of a text still takes its facts away. Every other fact is written as before.
--
-- A fact that says who decided is written to block_refs no more, so the trigger for that goes too.
set local lock_timeout = '500ms';

drop trigger text_links_back_decided on public.graph_tuples;
drop function public.text_links_back_decided();

create trigger link_facts_closed before insert or update of
    from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted
  on public.graph_tuples for each row
  when (public.repeats_text_link(new.from_kind, new.from_id, new.kind, new.to_kind))
  execute function public.old_links_closed();
alter table public.graph_tuples enable always trigger link_facts_closed;
