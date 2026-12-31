// Package goingtools names the classes of change a command bar plan row makes.
package goingtools

// WriteClass identifies what a plan row changes. Field, Claim and CreatePlain are issue changes
// the bar keeps itself. Call is a call of the dispatch tool, which the server's catalogue
// describes. Link and DocumentEdit are the classes of the bound tools that came before the
// dispatch tool, which stored plans still name.
type WriteClass string

const (
	Field        WriteClass = "field"
	Link         WriteClass = "link"
	Claim        WriteClass = "claim"
	CreatePlain  WriteClass = "create_plain"
	DocumentEdit WriteClass = "document"
	Call         WriteClass = "call"
)
