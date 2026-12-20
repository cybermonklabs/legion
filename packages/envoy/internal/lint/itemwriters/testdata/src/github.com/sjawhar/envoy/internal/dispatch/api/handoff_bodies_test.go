package api

// seedComments writes comments directly, as a fixture does on purpose.
func seedComments(exec func(string, ...any)) {
	exec("insert into comments (id, body) values ($1, $2)") // allowed: a test file is outside the rule
}
