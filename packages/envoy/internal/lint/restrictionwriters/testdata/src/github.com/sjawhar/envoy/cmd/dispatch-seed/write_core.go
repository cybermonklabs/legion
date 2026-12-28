// Package seed holds a file that restrictionwriters.Exempt names.
package seed

func seed(exec func(string, ...any)) {
	exec("update projects set visibility = 'private' where key = any($1)") // allowed: an exempt file
}
