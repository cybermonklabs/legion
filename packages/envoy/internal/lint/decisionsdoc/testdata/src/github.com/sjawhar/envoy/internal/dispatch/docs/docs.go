// Package docs is a package other than api.
package docs

// issueDecisionsDocument is declared in another package than api.
func issueDecisionsDocument(key string) string { return key } // allowed: the rule reads api alone
