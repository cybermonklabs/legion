package store

const roleHolderRevisions = "issue_role_holder_revisions"

// RowSecurityRoleHolderRevisionsSQL renders the stamp of issue_role_holder_revisions.
func RowSecurityRoleHolderRevisionsSQL() (string, error) {
	return contentFinalRegistry().stampSQL(roleHolderRevisions)
}
