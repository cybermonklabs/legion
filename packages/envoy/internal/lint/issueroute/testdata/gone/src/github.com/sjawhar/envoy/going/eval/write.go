package eval // want `^issueroute: going/eval/write\.go holds 0 initial route inserts in seedWriter\.writeIssues, want 1`

type seedWriter struct{}

func (*seedWriter) writeIssues(exec func(string)) {
	exec(`insert into issues (key, title) values ($1, $2)`)
}
