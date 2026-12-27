package omitted // want "itemwriters: itemwriters_exemptions.go is outside the typed Go build"

func unlisted() string {
	return "insert into messages (id) values ($1)" // want "itemwriters: internal/dispatch/omitted/writes.go unlisted writes an item row"
}
