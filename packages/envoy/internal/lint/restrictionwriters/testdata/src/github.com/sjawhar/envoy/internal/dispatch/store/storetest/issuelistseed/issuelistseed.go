// Package issuelistseed holds a file that restrictionwriters.Exempt names and that writes neither column.
package issuelistseed // want `^restrictionwriters: internal/dispatch/store/storetest/issuelistseed/issuelistseed\.go, which restrictionwriters\.Exempt names, writes neither column`

func seed(exec func(string, ...any)) {
	exec("insert into projects (key) values ($1)")
}
