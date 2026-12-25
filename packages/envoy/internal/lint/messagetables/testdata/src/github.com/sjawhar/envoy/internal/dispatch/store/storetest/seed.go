// Package storetest is a helper package of tests, which the rule counts as test code.
package storetest

type tx struct{}

func (tx) Exec(sql string, args ...any) {}

// SeedMessage writes a message as the base writes it.
func SeedMessage(t tx) {
	t.Exec("insert into messages (issue_key, author, body) values ($1, $2, $3)") // allowed: a helper package of tests
}
