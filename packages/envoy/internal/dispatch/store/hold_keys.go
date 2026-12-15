package store

import (
	"context"
	"fmt"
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

// The wait and the take of AwaitingMeaningVectorsDefault: a delete that matches no row, which
// takes the default partition's ROW EXCLUSIVE lock and writes nothing, and the same lock NOWAIT.
// The delete runs in a DO block, so the lock is taken as the batch executes it, under the try's
// bound (RowTryBound): pgx parses a statement new to its connection before it executes the batch,
// and the parse of the delete itself would wait for the lock with no bound.
const (
	meaningVectorsDefaultWait = `do $$ begin delete from only public.meaning_vectors_default where false; end $$`
	meaningVectorsDefaultTake = `lock table only public.meaning_vectors_default in row exclusive mode nowait`
)

// AwaitingMeaningVectorsDefault is s with the meaning vectors' default partition, which the vector
// trigger of a write locks ROW EXCLUSIVE where the source's project has no partition of its own,
// and which a partition attach holds ACCESS EXCLUSIVE while it moves that project's copies out
// (AwaitingRows): the transaction takes it NOWAIT in its first round trip, so its write never waits
// for an attach, and where an attach or a migration holds it the transaction rolls back and waits
// for it outside. The wait's ROW EXCLUSIVE request conflicts with no writer's, so a waiting one
// holds up no other writer; an attach, which asks NOWAIT, is refused while one waits or holds it,
// and tries again at its next pass, so a caller adds it only where MeaningVectorPartitionAttached
// answers false.
func (s HoldStep) AwaitingMeaningVectorsDefault() HoldStep {
	return s.AwaitingRows(meaningVectorsDefaultWait, meaningVectorsDefaultTake)
}

// MeaningVectorPartitionAttached answers whether the project of the meaning vector owner of the
// source of kind and id has a partition of its own attached, from the catalog, taking no lock:
// a write of that source then copies its vector into that partition, never into the default one,
// and a partition once attached is never detached, so the answer read before a transaction still
// holds at its write. An owner with no project answers false.
func MeaningVectorPartitionAttached(ctx context.Context, q Queryer, kind, id string) (bool, error) {
	var attached bool
	err := q.QueryRow(ctx, `select exists (
		select 1 from public.meaning_vectors_owner($1, $2) o
		join pg_class c on c.relname = public.meaning_vectors_partition_name(o.project_key)
		 and c.relnamespace = 'public'::regnamespace
		join pg_inherits h on h.inhrelid = c.oid and h.inhparent = 'public.meaning_vectors'::regclass)`, kind, id).Scan(&attached)
	if err != nil {
		return false, fmt.Errorf("read whether the partition of meaning vector owner %s/%s is attached: %w", kind, id, err)
	}
	return attached, nil
}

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
