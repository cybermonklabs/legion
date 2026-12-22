package api

func handBackApprovalAsk(exec func(string, ...any)) {
	exec(`update asks set state = 'open' where id = $1`)
}

func openApprovalAsk(exec func(string, ...any)) {
	exec(`insert into asks (id, kind) values ($1, 'approval')`)
}
