package store

func init() {
	table := RowSecurityClasses["issues"]
	table.Activated = true
	RowSecurityClasses["issues"] = table
}
