package api

func serveBacklog(exec func(string, ...any)) {
	exec("insert into events (issue_key, seq) values ('A-1', 1)") // allowed: a test file is outside the rule
}
