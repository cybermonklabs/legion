-- 20261204124951 adds functions and triggers on events, which run only on later writes: it refuses
-- and rewrites no existing row. The boot fill, whose progress row 20261204124952 creates
-- (store.FillIssueSessions), covers the events already stored.
select 0;
