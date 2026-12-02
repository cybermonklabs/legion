// Package legiontest seeds synthetic Legion issues, the fixture writer issuecolumns.Writers names
// by its exact file.
package legiontest

func Seed(exec func(string, ...any)) {
	exec("insert into issues (key, project_key, status, parent_key) values ($1, $2, $3, $4)") // allowed: the fixture's own file, which issuecolumns.Writers names
}
