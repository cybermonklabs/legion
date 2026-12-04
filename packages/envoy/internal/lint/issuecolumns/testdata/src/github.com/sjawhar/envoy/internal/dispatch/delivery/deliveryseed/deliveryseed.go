// Package deliveryseed seeds a synthetic delivery history, the fixture writer issuecolumns.Writers
// names by its exact file.
package deliveryseed

func seed(exec func(string, ...any)) {
	exec("insert into issues (key, project_key, status) values ($1, $2, $3)") // allowed: the fixture's own file, which issuecolumns.Writers names
}
