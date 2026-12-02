package pmdoc // want package:`kept restoresApprovedText\}$`

// Node is a block of a document.
type Node struct{}

// restoresApprovedText is kept, declared in pmdoc, which the deleted test read as docs'.
func restoresApprovedText(markdown string) bool { return markdown != "" } // allowed: a kept function either package may declare
