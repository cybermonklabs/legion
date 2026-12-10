-- 20261206095642 adds two nullable columns to priority_members with no default and no check, and
-- replaces priority_members_recompute and creates the function of the trigger 20261206095643
-- creates: it reads no existing row, refuses none and rewrites none. Every row stored before it
-- holds the two null until the fill whose progress row 20261206095644 creates writes them.
select 0;
