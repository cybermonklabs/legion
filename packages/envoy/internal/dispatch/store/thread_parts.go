package store

// ProjectThreadPartSQL is true of a row of user_threads that gives its person a part in a thread of a project. A row
// without a read_through is a snooze alone: no post of the person's own, and no mention of them in a new post of a project
// that they can read, has given them a part. A row without a project is a conversation with an agent, whose marks the
// tables of the agents hold.
func ProjectThreadPartSQL(row string) string {
	return "(" + row + ".read_through is not null and " + row + ".project_key is not null)"
}
