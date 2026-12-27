package sqlparse

func Call(name string) bool {
	switch name {
	case "pg_advisory_lock": // want `^advisorylocks: Call spells an advisory lock outside the registry`
		return true
	}
	return false
}
