package issues

// CountTasks is the update of the task counts of each issue i that rest, the rest of the statement, names.
func CountTasks(done, total, version, rest string) string {
	return `update issues i set tasks_done = ` + done + `, tasks_total = ` + total + `, tasks_version = ` + version + rest + `
		returning i.key, i.tasks_version`
}
