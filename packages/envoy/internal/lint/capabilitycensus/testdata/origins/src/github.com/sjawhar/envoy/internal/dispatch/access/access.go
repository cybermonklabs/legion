// Package access stands in for the access predicate a write answers not found by.
package access

func CredentialCovers(project string) bool { return project != "" }
