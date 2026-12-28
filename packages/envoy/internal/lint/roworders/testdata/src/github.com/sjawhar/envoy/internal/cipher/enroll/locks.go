// Package enroll locks rows of a database that is not Dispatch's.
package enroll

func lockRows(exec func(string, ...any)) {
	exec("select id from messages where id = any($1) order by id for update") // allowed: another server's table
}
