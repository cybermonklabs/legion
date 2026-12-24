package api

func stopWorkDescendants(exec func(string, ...any)) {
	exec("update issues set status = 'backlog', run_epoch = run_epoch + 1 where key = $1") // allowed: the stop of a PATCH's open descendants, which issuecolumns.Writers names
}
