// Package access holds writes that hide rows, with and without the question before them.
package access

import "github.com/sjawhar/envoy/internal/dispatch/store"

func setVisibility(exec func(string, ...any)) {
	if store.RequireRowSecurity() != nil {
		return
	}
	exec("update projects set visibility = $2 where key = $1") // allowed: the function asks first
}

func createPrivate(exec func(string, ...any)) {
	exec("INSERT INTO projects (key, name, visibility)\n\tvalues ($1, $1, 'private')")      // want `^restrictionwriters: a write of a project's visibility or a person's member kind in a function that does not call store\.RequireRowSecurity: "insert into projects \(key, name, visibility\)`
	exec("insert into public.projects select * from kept")                                  // want `^restrictionwriters: a write of a project's visibility`
	exec("update public.projects p set name = $2, visibility = 'private' where p.key = $1") // want `^restrictionwriters: a write of a project's visibility`
	exec("insert into people (email, member_kind) values ($1, 'restricted')")               // want `^restrictionwriters: a write of a project's visibility`
	exec("update people set member_kind = 'restricted' where email = $1")                   // want `^restrictionwriters: a write of a project's visibility`
	exec("insert into projects (key, name) values ($1, $2) returning visibility")           // allowed: a new project is public
	exec("update projects set name = $2 where key = $1 and visibility = 'public'")          // allowed: it reads the column
	exec("insert into people (email) values ($1)")                                          // allowed: a new person is a full member
	exec("select key from projects where visibility = 'private'")                           // allowed: a read
	exec("insert into project_access (project_key, visibility) values ($1, $2)")            // allowed: another table
}
