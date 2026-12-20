package deliveryseed // want `^issuecolumns: the rule finds no write of an issue's status, labels or parent in internal/dispatch/delivery/deliveryseed/deliveryseed\.go`

// seed seeds deliveries alone now.
func seed(exec func(string, ...any)) {
	exec("insert into comment_deliveries (id) values ($1)")
}
