//go:build testhooks

package advisorystore

// LockExternalLink takes the link lock of one GitHub issue, named by link: its repository in
// lower case and its number, as ExternalLink lists it.
func LockExternalLink(link string) Take {
	return TakeOf(&ExternalLink, Exclusive, Transaction, link)
}
