-- 20261206010100 adds seven nullable columns to priority_members with no default and no check, and
-- replaces priority_members_recompute and creates the functions of the triggers 20261206010101
-- creates: it reads no existing row, refuses none and rewrites none. Every row stored before it
-- holds the seven null until the fill whose progress row 20261206010102 creates recomputes it.
select 0;
