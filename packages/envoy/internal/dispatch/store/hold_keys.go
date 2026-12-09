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

// lockStatements is how one advisory lock is taken at session level, taken in a transaction and
// given back.
type lockStatements struct{ session, xact, unlock string }

// statementsOf spells lock, the arguments a pg_advisory_lock call takes (one bigint or two int4),
// as each of the three statements of lockStatements, in shared mode where shared is set. Each
// key's are spelled once, when the package loads.
func statementsOf(lock string, shared bool) lockStatements {
	mode := ""
	if shared {
		mode = "_shared"
	}
	call := func(function string) string { return `select ` + function + mode + `(` + lock + `)` }
	return lockStatements{call("pg_advisory_lock"), call("pg_advisory_xact_lock"), call("pg_advisory_unlock")}
}

// key is the AdvisoryKey these statements take, named what, with args.
func (l lockStatements) key(what string, args ...any) AdvisoryKey {
	return AdvisoryKey{What: what, Session: l.session, Xact: l.xact, Unlock: l.unlock, Args: args}
}

var (
	roomLock                   = statementsOf(`hashtext($1)`, false)
	projectArtifactsLock       = statementsOf(`hashtext('project-artifacts:' || $1)`, false)
	agentArtifactsLock         = statementsOf(`hashtext('agent-artifacts:' || $1)`, false)
	issueRankLock              = statementsOf(`hashtext('issue-rank:' || $1)`, false)
	projectDependenciesLock    = statementsOf(`hashtext('dispatch-issue-dependencies'), hashtext($1)`, false)
	deploymentDependenciesLock = statementsOf(`hashtext('dispatch-issue-dependencies-deployment'), 0`, false)
	personMarksLock            = statementsOf(`$1, hashtext($2::text)`, false)
	personMarksSharedLock      = statementsOf(`$1, hashtext($2::text)`, true)
)

// RoomKey is a document room's lock, the hashtext of the room's name, which is the document's id:
// the lock every writer of the document's stored history takes (docs' lockDocumentRoom, and its
// durable writers' session-level lockRoom).
func RoomKey(room string) AdvisoryKey {
	return roomLock.key("document room "+room, room)
}

// ProjectArtifactsKey is the lock that serialises the creation of one project's own documents
// (docs.LockProjectArtifacts).
func ProjectArtifactsKey(project string) AdvisoryKey {
	return projectArtifactsLock.key("project documents "+project, project)
}

// AgentArtifactsKey is the lock that serialises one conversation's uploads (api's
// lockAgentArtifacts).
func AgentArtifactsKey(session string) AdvisoryKey {
	return agentArtifactsLock.key("agent documents "+session, session)
}

// IssueRankKey is a project's rank allocation lock (api's lockProjectRankAllocation).
func IssueRankKey(project string) AdvisoryKey {
	return issueRankLock.key("rank allocation of project "+project, project)
}

// ProjectDependenciesKey is a project's issue dependency lock (api's
// lockProjectIssueDependencies).
func ProjectDependenciesKey(project string) AdvisoryKey {
	return projectDependenciesLock.key("issue dependencies of project "+project, project)
}

// DeploymentDependenciesKey is the deployment-wide issue dependency lock (api's
// lockDeploymentIssueDependencies).
func DeploymentDependenciesKey() AdvisoryKey {
	return deploymentDependenciesLock.key("issue dependencies of the deployment")
}

// PersonMarksKey is the marks lock of the person login names (api's lockPersonMarks), shared for
// the writers beside the Inbox and exclusive for the rest.
func PersonMarksKey(login string, shared bool) AdvisoryKey {
	if shared {
		return personMarksSharedLock.key("marks of "+login+" for share", PersonMarksLockNamespace, login)
	}
	return personMarksLock.key("marks of "+login, PersonMarksLockNamespace, login)
}
