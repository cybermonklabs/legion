package api

func (s *server) openApprovalAsk(exec func(string, ...any)) {
	exec(`insert into asks (id, kind, state) values ($1, 'approval', 'open')`)
}
