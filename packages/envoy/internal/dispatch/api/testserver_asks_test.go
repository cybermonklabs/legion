package api

import "time"

type asksTestOptions struct {
	inboxStatementBound time.Duration
}

func asksTestServed(options asksTestOptions, served *server) {
	served.inboxStatementBound = options.inboxStatementBound
}
