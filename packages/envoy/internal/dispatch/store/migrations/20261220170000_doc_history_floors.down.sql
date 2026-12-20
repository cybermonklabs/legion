-- 20261220170000_doc_history_floors.down.sql
--
-- Run only after envoy-dispatch history-floor-drain has deleted every row below a floor, with the
-- application stopped: without the floors, every reader reads a rebuilt document's whole history.
drop table doc_history_floors;
