package api

func seed(query func(string, ...any)) {
	query("insert into merge_bot_groups (repo) values ($1)") // allowed: a test file is outside the rule
}
