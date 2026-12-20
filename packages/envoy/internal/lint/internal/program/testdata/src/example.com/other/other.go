// Package other is of another module: it holds an effect and an interface call, and its
// summary is empty, so it exports no fact.
package other

// Writer is called through.
type Writer interface{ Write() }

// Append appends an event through w.
func Append(w Writer) {
	_ = "insert into events (id) values ($1)"
	w.Write()
}
