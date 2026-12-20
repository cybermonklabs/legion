package store // want package:`\Q") internal/store (declares 2): store.Record {returns 0 (unread call internal/store.Writer.Write error), 0 store.Writer.Write -> nothing arg 0 unread}}\E$`

// Writer is what Record writes through. No type of this package implements it.
type Writer interface {
	Write(id string) error
}

// Record writes id through w.
func Record(w Writer, id string) error {
	return w.Write(id)
}

// Quiet calls nothing a rule reads and holds no effect, so the summary leaves it out.
func Quiet(id string) string {
	return id + "!"
}
