// Package storetest is test support of the server in non-test files, which the rule reads.
package storetest

type conn struct{}

func (conn) Exec(sql string, args ...any) error { return nil }

// holdTemplate holds a template's lock by hand.
func holdTemplate(c conn, template string) error {
	return c.Exec("select pg_advisory_lock(hashtext($1))", template) // want `^advisorylocks: holdTemplate spells an advisory lock outside the registry`
}
