package api

func applyEngineIssueClose(exec func(string, ...any)) {
	exec("update issues set status = 'done' where key = $1")
}
