package store

import (
	"slices"
	"strings"
)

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
	gitHubSnippetCacheLock     = statementsOf(`hashtext('dispatch-github-snippet-cache'), 0`, false)
	personMarksLock            = statementsOf(`$1, hashtext($2::text)`, false)
	personMarksSharedLock      = statementsOf(`$1, hashtext($2::text)`, true)
	meaningVectorOwnerLock     = statementsOf(meaningVectorOwnerHash(`$1::text`, `$2::text`), true)
)

// meaningVectorOwnerHash is the key of the meaning vector owner of a source of kind kind and id
// id, each a SQL expression of type text: the expression migration 20261212052520's sync and
// statement triggers take in shared mode before they read a source, and that the fill and the
// owner repair try exclusively (20261215120225).
func meaningVectorOwnerHash(kind, id string) string {
	return `hashtextextended('meaning_vectors:' || ` + kind + ` || '/' || split_part(` + id + `, '#', 1), 0)`
}

// MeaningVectorKinds are the kinds of embeddings whose vectors meaning_vectors copies.
var MeaningVectorKinds = []string{"issue", "document_block", "comment_block", "message_block", "ask_part"}

// MeaningVectorKindList is MeaningVectorKinds as a SQL list of literals.
const MeaningVectorKindList = `('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')`

// MeaningVectorOwnerKey is the key, in shared mode, of the meaning vector owner of the source of
// kind and id: the issue, or the document, comment, message or ask whose window it is (id up to
// its first '#'). A request transaction whose write runs a vector trigger holds it last
// (HoldKeys), so the trigger's own request of it is granted at once.
func MeaningVectorOwnerKey(kind, id string) AdvisoryKey {
	return meaningVectorOwnerLock.key("meaning vector owner "+kind+"/"+strings.SplitN(id, "#", 2)[0], kind, id)
}

// MeaningVectorOwnerTry is the try, in shared mode and without waiting, of MeaningVectorOwnerKey
// over the SQL expressions kind and id: true once the statement holds the key to its
// transaction's end. A statement that writes sources of many owners tries each owner's key beside
// its row lock, and leaves an owner whose key the fill or an owner repair holds as it leaves a
// held row.
func MeaningVectorOwnerTry(kind, id string) string {
	return `pg_try_advisory_xact_lock_shared(` + meaningVectorOwnerHash(kind, id) + `)`
}

// MeaningVectorOwnerBusy is the message of the line each site that tries a meaning vector owner's
// key, or a lock it takes in its place, writes at INFO when the try is refused, with the site and
// the owner (kind/owner, or the project of a partition attach): the write is left for the site's
// next pass.
const MeaningVectorOwnerBusy = "dispatch: meaning vectors: a try was refused; the write is left for the next pass"

// RoomKey is a document room's lock, the hashtext of the room's name, which is the document's id:
// the lock every writer of the document's stored history takes (docs' lockDocumentRoom, and its
// durable writers' session-level lockRoom).
func RoomKey(room string) AdvisoryKey {
	return roomLock.key("document room "+room, room)
}

// HoldRooms holds the room locks of rooms (RoomKey) as one step whose every try takes them all in
// one round trip, sorted by name, each named once (waitForSessionLocksUntil). Within a try a room
// is waited for holding the rooms before it in the sort, for at most the try's lock_timeout; a try
// that a room refuses gives back every room of the step, and the hold then waits for that room
// alone. The sort is the order every hold of several rooms takes them in, so two holds whose rooms
// overlap take the rooms they share in one order, and neither's try waits for a room the other's
// holds while it holds one the other's waits for. A document's id is its room's name, so an issue's
// documents in IssueDocuments' order (docs) are in this order.
func HoldRooms(rooms ...string) HoldStep {
	names := slices.Compact(slices.Sorted(slices.Values(rooms)))
	keys := make([]AdvisoryKey, len(names))
	for index, room := range names {
		keys[index] = RoomKey(room)
	}
	return HoldStep{keys: keys, together: true}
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

// IssueRankKey is a project's board rank lock (boardrank.Lock), which a create tries too.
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

// GitHubSnippetCacheKey is the lock of the GitHub snippets' shared cache of files, which a
// publication that writes files holds while it writes them and prunes the cache
// (GitHubSnippets.Publish).
func GitHubSnippetCacheKey() AdvisoryKey {
	return gitHubSnippetCacheLock.key("the GitHub snippet cache")
}

// PersonMarksKey is the marks lock of the person login names (api's lockPersonMarks), shared for
// the writers beside the Inbox and exclusive for the rest.
func PersonMarksKey(login string, shared bool) AdvisoryKey {
	if shared {
		return personMarksSharedLock.key("marks of "+login+" for share", PersonMarksLockNamespace, login)
	}
	return personMarksLock.key("marks of "+login, PersonMarksLockNamespace, login)
}

// A comment list's watermark row (comment_watermarks) is held from its upsert to the commit of
// every write that marks the list (comment_list_mark), and a write marks a list only under that
// row. A hold of lists takes them all without waiting in the transaction's first round trip, and
// waits for each row outside any transaction where one is held (AwaitingCommentWatermarks).
// CommentWatermarkMade makes a list's row at 0, the watermark a missing row reads as, before the
// wait: with no row the wait finds nothing to wait for, and the transaction's own upsert would wait
// inside it for another writer's uncommitted insert of the row. CommentWatermarkWait waits for one
// list's row, and CommentWatermarkRows takes the rows of every list named, by issue and by
// artifact.
const (
	CommentWatermarkMade = `insert into comment_watermarks (issue_key, artifact_id, seq) values ($1, $2, 0) on conflict do nothing`
	CommentWatermarkWait = `select 1 from comment_watermarks where issue_key = $1 or artifact_id = $2 for update`
	CommentWatermarkRows = `select 1 from comment_watermarks
		where issue_key = any($1::text[]) or artifact_id = any($2::uuid[])
		for update nowait`
)

// AwaitingCommentWatermarks is s holding the watermark rows of the comment lists of lists, each an
// issue's or an artifact's (OwnerIssue, OwnerArtifact): every row taken without waiting in the
// transaction's first round trip, and each row made where it is missing and waited for outside the
// transaction, one row a wait (AwaitingEachRow). A RunHolding attempt that waited for nothing first
// makes and waits only where its take locks fewer rows than lists (rowWait.want). A list of any
// other kind holds nothing.
func (s HoldStep) AwaitingCommentWatermarks(lists ...Owner) HoldStep {
	var issues, artifacts []string
	var rows [][]any
	for _, list := range lists {
		switch list.Kind {
		case OwnerIssue:
			issues = append(issues, list.Key)
			rows = append(rows, []any{list.Key, nil})
		case OwnerArtifact:
			artifacts = append(artifacts, list.Key)
			rows = append(rows, []any{nil, list.Key})
		}
	}
	if len(rows) == 0 {
		return s
	}
	s = s.AwaitingEachRow(CommentWatermarkMade, rows, "").
		AwaitingEachRow(CommentWatermarkWait, rows, CommentWatermarkRows, issues, artifacts)
	s.rows[len(s.rows)-1].want = len(slices.Compact(slices.Sorted(slices.Values(issues)))) +
		len(slices.Compact(slices.Sorted(slices.Values(artifacts))))
	return s
}
