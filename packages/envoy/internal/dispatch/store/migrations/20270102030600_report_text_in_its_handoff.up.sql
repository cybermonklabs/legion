-- Empties the text of each report whose handoff holds the same text. Every reader takes the text of the handoff first,
-- so no report reads otherwise. A text that differs, or that has no handoff, stays.
--
-- No .down.sql: nothing reads the emptied copies.
update public.workflow_run_reports r set historical_body = null
  from public.handoffs h
 where h.id = r.handoff_id and r.historical_body = h.body;
