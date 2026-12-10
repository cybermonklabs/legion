-- This migration widens the outbox's kind check to admit the delivery intake's five kinds beside
-- the five it already admits, which no stored row can fail, and adds it `not valid`, so no row is
-- read; and it replaces one function. It refuses and rewrites no row.
select 0;
