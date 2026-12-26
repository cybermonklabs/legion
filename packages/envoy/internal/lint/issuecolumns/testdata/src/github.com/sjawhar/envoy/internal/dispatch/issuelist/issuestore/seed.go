package issuestore

func seed(exec func(string, ...any)) {
	exec("insert into issues (key, project_key, status) values ($1, $2, $3)")
}
