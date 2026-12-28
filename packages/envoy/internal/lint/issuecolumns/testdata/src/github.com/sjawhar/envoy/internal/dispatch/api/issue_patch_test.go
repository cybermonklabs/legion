package api

// closeDirectly writes the status directly, as a fixture does on purpose.
func closeDirectly(exec func(string, ...any)) {
	exec("update issues set status = 'done' where key = $1", "A-1") // allowed: a test file is outside the rule
}
