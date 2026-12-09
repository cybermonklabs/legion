package store

// The advisory keys a hold can take besides the owner locks (HoldKeys), one constructor per lock,
// each spelling the lock as its helper inside a transaction spells it: that helper runs the key's
// Xact, so a hold and the transaction it precedes take one lock. TestEveryHoldKeyIsTheLockItsTransactionTakes
// (hold_test.go) holds each key at session level and takes its Xact in a transaction of the same
// session behind a queued waiter, which only the same lock grants at once.

// PersonMarksLockNamespace is the first key of a person's marks lock ("MARK"), its second the
// hashtext of the person's canonical login (api's lockPersonMarks). It is one of the two-key
// namespaces OwnerLockNamespace lists.
const PersonMarksLockNamespace int32 = 0x4D41524B

// RoomKey is a document room's lock, the hashtext of the room's name, which is the document's id:
// the lock every writer of the document's stored history takes (docs' lockDocumentRoom, and its
// durable writers' session-level lockRoom).
func RoomKey(room string) AdvisoryKey {
	return AdvisoryKey{
		What:    "document room " + room,
		Session: `select pg_advisory_lock(hashtext($1))`,
		Xact:    `select pg_advisory_xact_lock(hashtext($1))`,
		Unlock:  `select pg_advisory_unlock(hashtext($1))`,
		Args:    []any{room},
	}
}

// ProjectArtifactsKey is the lock that serialises the creation of one project's own documents
// (docs.LockProjectArtifacts).
func ProjectArtifactsKey(project string) AdvisoryKey {
	return AdvisoryKey{
		What:    "project documents " + project,
		Session: `select pg_advisory_lock(hashtext('project-artifacts:' || $1))`,
		Xact:    `select pg_advisory_xact_lock(hashtext('project-artifacts:' || $1))`,
		Unlock:  `select pg_advisory_unlock(hashtext('project-artifacts:' || $1))`,
		Args:    []any{project},
	}
}

// AgentArtifactsKey is the lock that serialises one conversation's uploads (api's
// lockAgentArtifacts).
func AgentArtifactsKey(session string) AdvisoryKey {
	return AdvisoryKey{
		What:    "agent documents " + session,
		Session: `select pg_advisory_lock(hashtext('agent-artifacts:' || $1))`,
		Xact:    `select pg_advisory_xact_lock(hashtext('agent-artifacts:' || $1))`,
		Unlock:  `select pg_advisory_unlock(hashtext('agent-artifacts:' || $1))`,
		Args:    []any{session},
	}
}

// IssueRankKey is a project's rank allocation lock (api's lockProjectRankAllocation).
func IssueRankKey(project string) AdvisoryKey {
	return AdvisoryKey{
		What:    "rank allocation of project " + project,
		Session: `select pg_advisory_lock(hashtext('issue-rank:' || $1))`,
		Xact:    `select pg_advisory_xact_lock(hashtext('issue-rank:' || $1))`,
		Unlock:  `select pg_advisory_unlock(hashtext('issue-rank:' || $1))`,
		Args:    []any{project},
	}
}

// ProjectDependenciesKey is a project's issue dependency lock (api's
// lockProjectIssueDependencies).
func ProjectDependenciesKey(project string) AdvisoryKey {
	return AdvisoryKey{
		What:    "issue dependencies of project " + project,
		Session: `select pg_advisory_lock(hashtext('dispatch-issue-dependencies'), hashtext($1))`,
		Xact:    `select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies'), hashtext($1))`,
		Unlock:  `select pg_advisory_unlock(hashtext('dispatch-issue-dependencies'), hashtext($1))`,
		Args:    []any{project},
	}
}

// DeploymentDependenciesKey is the deployment-wide issue dependency lock (api's
// lockDeploymentIssueDependencies).
func DeploymentDependenciesKey() AdvisoryKey {
	return AdvisoryKey{
		What:    "issue dependencies of the deployment",
		Session: `select pg_advisory_lock(hashtext('dispatch-issue-dependencies-deployment'), 0)`,
		Xact:    `select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies-deployment'), 0)`,
		Unlock:  `select pg_advisory_unlock(hashtext('dispatch-issue-dependencies-deployment'), 0)`,
	}
}

// PersonMarksKey is the marks lock of the person login names (api's lockPersonMarks), shared for
// the writers beside the Inbox and exclusive for the rest.
func PersonMarksKey(login string, shared bool) AdvisoryKey {
	if shared {
		return AdvisoryKey{
			What:    "marks of " + login + " for share",
			Session: `select pg_advisory_lock_shared($1, hashtext($2::text))`,
			Xact:    `select pg_advisory_xact_lock_shared($1, hashtext($2::text))`,
			Unlock:  `select pg_advisory_unlock_shared($1, hashtext($2::text))`,
			Args:    []any{PersonMarksLockNamespace, login},
		}
	}
	return AdvisoryKey{
		What:    "marks of " + login,
		Session: `select pg_advisory_lock($1, hashtext($2::text))`,
		Xact:    `select pg_advisory_xact_lock($1, hashtext($2::text))`,
		Unlock:  `select pg_advisory_unlock($1, hashtext($2::text))`,
		Args:    []any{PersonMarksLockNamespace, login},
	}
}
