package eval

type seedWriter struct{}

func (*seedWriter) writeIssues(exec func(string)) {
	exec(`insert into issues (key, route) values ($1, $2) on conflict (key) do update set route = excluded.route`) // want `^issueroute: a write of an issue's route:`
	exec(`insert into issues (key, route) values ($1, $2)`)
	exec(`insert into issues (key, route) values ($3, $4)`) // want `^issueroute: a write of an issue's route:`
	exec(`update issues set route = $1`)                    // want `^issueroute: a write of an issue's route:`
}

func (*seedWriter) extra(exec func(string)) {
	exec(`insert into issues (key, route) values ($1, $2)`) // want `^issueroute: a write of an issue's route:`
}
