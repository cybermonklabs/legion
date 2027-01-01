package store

// ProjectThreadPartSQL is true of a row of user_threads that gives its person a part in a thread of a project. It leaves
// out a snooze alone, which has no read_through, and a conversation with an agent, which has no project and whose marks
// the tables of the agents hold.
func ProjectThreadPartSQL(row string) string {
	return "(" + row + ".read_through is not null and " + row + ".project_key is not null)"
}
