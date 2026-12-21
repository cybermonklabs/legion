package api

type server struct{}

// createIssueInTry takes its parent's row at the share level, which OwnerRowLockSites allows.
func (s *server) createIssueInTry(query func(string, ...any)) {
	query("select status from issues where key = $1 for share") // allowed: an owner-row lock site of OwnerRowLockSites
	func() {
		query("select status from issues where key = $1 for share") // allowed: a function literal is in the function that holds it
	}()
	query("select key from issues where key = $1 for update") // want `^ownerlocks: the statement in server\.createIssueInTry locks a row of`
}

// createChild is beside the allowed site in its file, and not one.
func (s *server) createChild(query func(string, ...any)) {
	query("select status from issues where key = $1 for share") // want `^ownerlocks: the statement in server\.createChild takes a row lock on`
}
