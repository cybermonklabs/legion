package store

var leavingTables []string

func markLeaving(classes RowSecurityList) {
	for _, name := range leavingTables {
		table := classes[name]
		table.Leaving = true
		classes[name] = table
	}
}
