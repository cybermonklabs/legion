package api

// seedRaised writes a fence directly, as a test does on purpose to seed a state.
func seedRaised(query func(string, ...any)) {
	query(`insert into legion_fences (project_key, epoch) values ($1, $2)`) // allowed: a test file is outside the rule
}
