-- Contract migration C2 (for the follow-up drop release): catalog-only replacement of the legacy
-- write helper and history view onto document_block_spans alone, followed by dropping the old
-- table and copy bookkeeping tables with RESTRICT. It checks no process: C1's guard ran once, as
-- C1 committed, and C1 dropped it again with its function.

create or replace function write_legacy_block_texts(uuid, integer, text[], text[])
returns void language plpgsql as $$
begin
end;
$$;

create or replace view document_block_history (artifact_id, block_id, version, present, text) as
  select
    s.artifact_id,
    s.block_id,
    s.version,
    s.text is not null or s.held_in is not null,
    coalesce(s.text, (
      select substr(h.text, s.start + 1, s.length)
      from document_block_spans h
      where h.artifact_id = s.artifact_id
        and h.block_id = s.held_in
        and h.version = s.version
    ))
  from document_block_spans s;

drop table document_block_texts;
drop function owe_block_texts_copy();
drop table document_block_spans_owed;
drop table document_block_spans_copy;
