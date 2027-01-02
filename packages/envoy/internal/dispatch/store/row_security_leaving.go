package store

var leavingTables = []string{"ask_followers", "going_events"}

func markLeaving(classes RowSecurityList) {
	for _, name := range leavingTables {
		table := classes[name]
		table.Leaving = true
		classes[name] = table
	}
}
