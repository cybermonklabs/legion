// Package lockrule stands in for a code-rule analyzer, whose data holds the statements its rule is
// about as text.
package lockrule

// Exemptions holds row locks of owner tables as a rule's data, which no statement sends.
var Exemptions = map[string]string{
	"createIssueFrom": "select title, status from issues where key = $1 for share", // allowed: a package under internal/lint is excluded
	"lockEventOwner":  "from projects where key = $1 for update",                   // allowed: excluded, at the update level too
}
