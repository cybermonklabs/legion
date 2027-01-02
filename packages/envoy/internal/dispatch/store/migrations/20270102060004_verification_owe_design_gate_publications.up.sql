-- 20270102060004_verification_owe_design_gate_publications.up.sql
--
-- A design-gate publication marks its issue owed to the verification writer.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on design_gate_publications alone, which stops
-- its writes and no read. The file asks for it first and waits for it at most 3 s, so a table that
-- stays busy refuses it in seconds and the runner tries again. That is why each input table has a
-- migration of its own.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
-- The update trigger compares the row's own columns alone: a fill or a propagation of its
-- row-security keys (project_key, the target and copied parties) changes no decision and marks nothing.
set local lock_timeout = '3s';

create trigger verification_owe_design_gate_publications_insert after insert on design_gate_publications
  for each row execute function verification_owe_on_design_gate_publications();
create trigger verification_owe_design_gate_publications_update after update on design_gate_publications
  for each row when ((old.issue, old.published_at, old.open, old.open_present, old.published_by)
    is distinct from (new.issue, new.published_at, new.open, new.open_present, new.published_by))
  execute function verification_owe_on_design_gate_publications();
create trigger verification_owe_design_gate_publications_delete after delete on design_gate_publications
  for each row execute function verification_owe_on_design_gate_publications();
