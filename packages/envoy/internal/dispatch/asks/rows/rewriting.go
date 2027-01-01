package rows

import (
	"fmt"
	"time"
)

// RewriteHeartbeatLapse is how long a running Rewrite can go without a heartbeat.
const RewriteHeartbeatLapse = 15 * time.Second

// StoppedRewrite reports whether the unfinished run's heartbeat has lapsed. A
// heartbeat older than the run belongs to its predecessor; use the run's bound
// for that row and for a row with no heartbeat. bound is a trusted SQL interval expression.
func StoppedRewrite(alias, bound string) string {
	return fmt.Sprintf("(%[1]s.finished_at is null and coalesce(case when %[1]s.heartbeat_at >= %[1]s.started_at "+
		"then %[1]s.heartbeat_at < now() - interval '%[2]d seconds' end, %[1]s.started_at <= now() - %[3]s))",
		alias, RewriteHeartbeatLapse/time.Second, bound)
}

// Interval is d as a SQL interval expression.
func Interval(d time.Duration) string {
	return fmt.Sprintf("interval '%d milliseconds'", d.Milliseconds())
}

// RewordingsUnchecked selects the newest rewording of each ask whose id $1 holds (text[]), with the run that
// reworded it or tried to, $2 being how long a run without a heartbeat counts as running. The edits
// are read by the ids in a step of their own, so the read seeks events_ask_payload_id rather than
// scan the events in the order of their ids for each ask.
var RewordingsUnchecked = `
	with edits as materialized (
		select e.id, e.created_at, e.payload
		from events e
		where e.type = 'ask.edited' and e.payload->>'id' = any($1::uuid[]::text[])
	),
	newest as (
		select distinct on (payload->>'id') payload->>'id' as ask_id, created_at, payload
		from edits
		order by payload->>'id', id desc
	)
	select k.id::text, e.created_at, e.payload->'previous', e.payload->'rewrite',
		r.state, r.started_at, r.finished_at, r.heartbeat_at, r.original, coalesce(r.reason, ''), coalesce(r.instructions, ''),
		coalesce(r.state = 'rewriting' and not ` + StoppedRewrite("r", "$2::interval") + `, false)
	from unnest($1::uuid[]) as k(id)
	left join newest e on e.ask_id = k.id::text
	left join ask_rewrites r on r.ask_id = k.id
	where e.payload ? 'rewrite' or r.ask_id is not null`
