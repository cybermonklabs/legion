// Package linter is outside internal/lint, though its path starts with the same letters.
package linter

// Exemptions holds a row lock of an owner table, which the rule reads here.
var Exemptions = map[string]string{
	"createIssueFrom": "select title, status from issues where key = $1 for share", // want `^ownerlocks: the statement in Exemptions takes a row lock on issues, artifacts, projects outside the owner lock's own owner-row locks`
}
