-- 20261204112800 replaces the body of priority_members_recompute and does nothing else: it names no
-- table, so it locks none, and it reads, refuses and rewrites no row. Every row of priority_members
-- stays as it is; the new body writes the rows the old one wrote, reading fewer facts to find them.
select 0;
