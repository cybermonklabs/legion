-- 20261208100000 adds nullable ancestors with no default and replaces issue_resolved_recompute
-- with the same signature: no existing row is read, refused or rewritten. Rows stored before it
-- keep ancestors null until the dedicated boot fill writes them, outside migration transactions.
select 0;
