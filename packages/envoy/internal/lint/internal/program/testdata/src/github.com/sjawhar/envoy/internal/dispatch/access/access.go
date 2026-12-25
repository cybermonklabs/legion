package access // want package:`\Q") internal/dispatch/access (declares 1)}\E$`

// CredentialCovers stands in for the access predicate: a call of it is what the census reads, so
// it is kept where its caller is, and is itself no function the summary keeps.
func CredentialCovers(project string) bool { return project != "" }
