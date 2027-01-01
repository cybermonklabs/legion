package store

// ProjectThreadPartSQL is true of a row of user_threads that gives its person a part in a thread of a project. A row
// without a read_through belongs to a person who neither wrote there nor was named there, and a row without a project is a
// conversation with an agent, whose marks the tables of the agents hold.
func ProjectThreadPartSQL(row string) string {
	return "(" + row + ".read_through is not null and " + row + ".project_key is not null)"
}
