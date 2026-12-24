package api // want `internal/dispatch/api/close_requests.go does not call engineOpenChildren`

func tryEngineClose(exec func(string, ...any)) {
	applyEngineIssueClose(exec)
}
