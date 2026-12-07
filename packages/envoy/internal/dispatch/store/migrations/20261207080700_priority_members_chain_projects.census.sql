-- 20261207080700 adds the nullable column chain_projects to priority_members with no default and
-- no check, replaces priority_members_recompute, creates the function of the trigger
-- 20261207080701 creates, and gives the table's other keeping functions their owner's rights: it
-- reads no existing row, refuses none and rewrites none. Every row stored before it holds its chain
-- null until the fill whose progress row 20261207080702 creates recomputes it.
select 0;
