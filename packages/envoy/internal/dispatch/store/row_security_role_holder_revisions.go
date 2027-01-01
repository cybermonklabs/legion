//go:build testhooks

package store

// RowSecurityRoleHolderRevisionsSQL renders the stamp of issue_role_holder_revisions.
func RowSecurityRoleHolderRevisionsSQL() (string, error) {
	return contentFinalRegistry().stampSQL(roleHolderRevisions)
}
