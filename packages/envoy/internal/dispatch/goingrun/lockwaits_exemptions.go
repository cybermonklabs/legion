package goingrun

//lockwaits:exempt ["lease.go", "ReleaseInstance", "select id::text from going_runs where lease_owner = $1 and state = 'working' order by id for no key update", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["lease.go", "ReserveDecision", "with held as materialized ( select id, lease_ends_at,", "a lock inside a larger statement, ahead of the write or the read it guards"]
//lockwaits:exempt ["lease.go", "lockLease", "with lease as materialized ( select lease_ends_at from going_runs", "a lock inside a larger statement, ahead of the write or the read it guards"]
//lockwaits:exempt ["plan_transition.go", "LockOwned", "select r.state, statement_timestamp() + make_interval(secs =>", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["terminal.go", "Stop", "select r.state from going_runs r where", "a row lock whose answer its caller reads"]
