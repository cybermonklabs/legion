package api

func lockInATest(query func(string, ...any)) {
	query("select key from issues where key = $1 for update") // allowed: a test file is outside the rule
}
