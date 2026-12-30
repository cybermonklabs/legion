package store

func keyFillTableSetting(table string) string {
	return "set local " + keyFillTable + " = '" + table + "'"
}
