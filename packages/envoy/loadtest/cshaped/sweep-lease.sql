-- A day the sweep's lease has not served makes a starting server sweep every issue at once
-- (refs.RunBacklinkSweep); the lease's day starts at UTC midnight.
select coalesce(string_agg(p.lease || '@' || to_char(p.boundary at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"') || '/' || p.period_ns, ','
    order by p.lease), 'absent')
  || ' served_today=' || coalesce(bool_or(p.boundary >= date_trunc('day', now() at time zone 'UTC') at time zone 'UTC'), false)
from public.duty_passes p
where p.lease = 'backlink-count-sweep' or p.lease like 'backlink-count-sweep/%';
