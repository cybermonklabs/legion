// Package sqlclass stands in for the classifier, which compares the functions a statement calls
// with the lock functions' names and sends nothing.
package sqlclass

func exec(statement string) {}

func Call(name string) bool {
	switch name {
	case "pg_advisory_lock", "pg_try_advisory_xact_lock_shared": // allowed: a label is compared, never sent
		exec("select pg_advisory_lock(42)") // want `^advisorylocks: Call spells an advisory lock outside the registry`
		return true
	case "select pg_advisory_unlock(42)": // want `^advisorylocks: Call spells an advisory lock outside the registry`
		return true
	}
	return name == "pg_advisory_unlock" // want `^advisorylocks: Call spells an advisory lock outside the registry`
}
