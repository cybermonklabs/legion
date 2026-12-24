package deliveryseed

func reseed(exec func(string, ...any)) {
	exec("update issues set status = $2 where key = $1") // want `^issuecolumns: internal/dispatch/delivery/deliveryseed/other\.go writes an issue's status, labels or parent`
}
