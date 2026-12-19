// Package access stands in for the access predicate a write answers not found by.
package access

type Credential struct{ Project string }

func CredentialCovers(credential Credential, project string, private bool) bool {
	return credential.Project == project || !private
}
