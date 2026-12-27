package missing

//itemwriters:exempt ["writes.go", "unlisted", "Directives outside the table do not count."]
func unlisted() string {
	return "insert into messages (id) values ($1)" // want "itemwriters: internal/dispatch/missing/writes.go unlisted writes an item row"
}
