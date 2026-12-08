package advisorystore

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type Execer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

type RowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

type Querier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// Take is one fully bound statement. Its constructors supply the row identity independently of
// SQL text, so the tracer can distinguish two uses of the same text without inspecting it.
// A transaction-scoped take may use a transaction, savepoint, connection or pool. For a session
// scope, pass a dedicated or checked-out connection and keep it until unlocking or closing.
type Take struct {
	row       *Row
	statement Statement
	args      []any
	key       string
	keys      []string
	owners    bool
}

func take(row *Row, mode Mode, scope Scope, key string, args ...any) Take {
	for _, statement := range row.Statements {
		if statement.Mode == mode && statement.Scope == scope {
			return Take{row: row, statement: statement, key: key, args: args}
		}
	}
	panic("advisorystore: unsupported take of " + row.Name)
}

// Embed times a statement that uses the take's SQL as a fragment. Bind the full statement's args
// in their original order. The fragment's keys, mode and scope must be unchanged.
func (t Take) Embed(sql string, args ...any) Take {
	t.statement.sql, t.args = sql, args
	return t
}

// SQL returns the bound statement and its args, for embedding or for a batch that tracks the
// corresponding queued query through Batch.Track.
func (t Take) SQL() (string, []any) { return t.statement.sql, t.args }

// triesEachKey reports whether t is a try that answers a row per key: an owner try names each
// key it was granted, and a rank try names each key with its grant.
func (t *Take) triesEachKey() bool {
	return t.statement.Mode == Tried && (t.owners || t.row == &IssueRank)
}

// ExecMode returns a copy of the take whose args lead with pgx.QueryExecModeExec. pgx reads that
// leading argument as the statement's mode and sends the take's own args after it, so the statement
// goes unnamed, in one round trip, and is cached in no statement cache of its connection. A caller
// uses it on a connection whose statement cache a reset empties, where a cached statement would be
// prepared again at each run. Run the copy with Try, PollTry, Scan, Exec or Query, or with its
// Unlock's Try, which carries the same args and so sends the unlock in exec mode too. Never read it
// with SQL, rebind it with Embed or queue it in a batch: the mode is no argument of the SQL.
func (t Take) ExecMode() Take {
	t.args = append([]any{pgx.QueryExecModeExec}, t.args...)
	return t
}

// HasAdvisoryBuiltin reports whether normalized SQL mentions a PostgreSQL advisory
// lock or unlock builtin. A statement classifier strips comments and string literals first.
func HasAdvisoryBuiltin(sql string) bool {
	return strings.Contains(sql, "pg_advisory_") || strings.Contains(sql, "pg_try_advisory_")
}

func OwnerLocks(mode Mode, keys []string) Take {
	t := take(&OwnerIssue, mode, Transaction, "", OwnerLockNamespace, keys)
	t.keys, t.owners = keys, true
	return t
}

func OwnerWrite(key string) Take {
	return Take{row: ownerOf(key), key: key, statement: Statement{Exclusive, Transaction, ownerWriteLock}, args: []any{OwnerLockNamespace, key}}
}

func ownerOf(key string) *Row {
	kind, _, _ := strings.Cut(key, ":")
	switch kind {
	case "issue":
		return &OwnerIssue
	case "artifact":
		return &OwnerArtifact
	case "project":
		return &OwnerProject
	default:
		panic("advisorystore: unknown owner kind: " + kind)
	}
}

func LockSessionOwners(logins []string) Take {
	t := take(&SessionOwner, Exclusive, Transaction, "", logins)
	t.keys = logins
	if t.keys == nil {
		t.keys = []string{}
	}
	return t
}

// TieSession binds the keys of sessionOwnerSharedFragment. Embed the fragment in the existing
// session write with args (session, login, SessionOwnerName) before scanning that write's result.
func TieSession(session, login string) Take {
	return take(&SessionOwner, Shared, Transaction, login, session, login, SessionOwnerName)
}

func LockMachineLoginApprovals(email string, mode Mode) Take {
	return take(&MachineLoginApprovals, mode, Transaction, strings.ToLower(strings.Trim(email, " ")), email)
}

func LockAccessGroupName(name string) Take {
	return take(&AccessGroupName, Exclusive, Transaction, name, name)
}

func LockSlackChannels() Take { return take(&SlackChannels, Exclusive, Transaction, "") }

func LockGroupOwner(owner string) Take {
	return take(&GroupOwner, Exclusive, Transaction, owner, owner)
}

func LockAgentArtifacts(session string) Take {
	return take(&AgentArtifacts, Exclusive, Transaction, session, session)
}

func LockProjectIssueDependencies(project string) Take {
	return take(&ProjectIssueDependencies, Exclusive, Transaction, project, project)
}

func LockDeploymentIssueDependencies() Take {
	return take(&DeploymentIssueDependencies, Exclusive, Transaction, "")
}

func LockIssueRank(project string) Take {
	return take(&IssueRank, Exclusive, Transaction, project, project)
}

// TryLockIssueRanks tries the distinct issue-rank keys of projects once each, in ascending numeric
// key order, and stops at the first key it does not get. Query answers a row for each key it
// tried, in key order: its representative project, bigint key and grant boolean, a refused key
// being the last row. rankorder.LockPlacement says what its caller does with a refusal.
func TryLockIssueRanks(projects []string) Take {
	keys := projects
	if keys == nil {
		keys = []string{}
	}
	t := take(&IssueRank, Tried, Transaction, "", keys)
	t.keys = keys
	return t
}

func LockSpecTerms(root string) Take { return take(&SpecTerms, Exclusive, Transaction, root, root) }

// LockLensKind orders the adds of the lens kind id to the catalogue (graphstore.AddLensKind), so a
// second add of one id reads the first's lens_kind node.
func LockLensKind(id string) Take { return take(&LensKind, Exclusive, Transaction, id, id) }

func LockPersonMarks(login string, mode Mode) Take {
	return take(&PersonMarks, mode, Transaction, login, PersonMarksNamespace, login)
}

func LockTestHook(conn *pgx.Conn) Take {
	return take(&TestHook, Tried, Session, "", TestHookNamespace, int32(conn.PgConn().PID()))
}

func LockDashboardAssets(mode Mode) Take {
	return take(&DashboardAssets, mode, Transaction, "", DashboardAssetsName)
}

// LockDeployProgram orders the deploy writes of program of repo; two programs of one repository
// take two keys.
func LockDeployProgram(repo, program string) Take {
	return take(&DeployProgram, Exclusive, Transaction, repo+":"+program, repo, program)
}

func LockDeliverySessionGroups() Take {
	return take(&DeliverySessionGroups, Exclusive, Transaction, "")
}

func LockDeliveryChangeLog() Take { return take(&DeliveryChangeLog, Exclusive, Transaction, "") }

// DrainDeliveryChanges calls delivery_changes_drain(limit), which takes the change log's lock in
// SQL, untimed, and answers how many pending delivery changes it moved into the log.
func DrainDeliveryChanges(ctx context.Context, q RowQuerier, limit int64) (int64, error) {
	var moved int64
	err := q.QueryRow(ctx, deliveryChangesDrainSQL, limit).Scan(&moved)
	return moved, err
}

// LogPullRequestChange calls delivery_change_log for the pull request number of repo, which takes
// the change log's lock in SQL, untimed, and logs a change of the pull request's delivery row whose
// time before and after is mergedAt. Pass the transaction of the write the change records.
func LogPullRequestChange(ctx context.Context, q Execer, repo string, number int, mergedAt time.Time) error {
	_, err := q.Exec(ctx, logPullRequestChangeSQL, repo, number, mergedAt)
	return err
}

func LockLegionObservations() Take {
	return take(&LegionObservations, Exclusive, Transaction, "", ObservationsLockKey)
}

func LockSearchItems() Take { return take(&SearchItems, Exclusive, Transaction, "") }

// LockPullRequestLinkRead excludes parking for this pull request before a head write.
func LockPullRequestLinkRead(repo string, number int) Take {
	key := pullRequestLinkReadIdentity(strings.ToLower(repo), int64(number))
	return take(&PullRequestLinkRead, Exclusive, Transaction, key, repo, number)
}

// LockPullRequestLinkReads takes the park's candidate keys in one statement. PostgreSQL
// deduplicates and orders the hashes, not the inputs used by the tracker.
func LockPullRequestLinkReads(repo string, numbers []int64) Take {
	lowerRepo := strings.ToLower(repo)
	keys := make([]string, len(numbers))
	for i, number := range numbers {
		keys[i] = pullRequestLinkReadIdentity(lowerRepo, number)
	}
	return Take{
		row: &PullRequestLinkRead, statement: Statement{Exclusive, Transaction, pullRequestLinkReadsSQL},
		keys: keys, args: []any{repo, numbers},
	}
}

func pullRequestLinkReadIdentity(lowerRepo string, number int64) string {
	var buf [20]byte
	return lowerRepo + "#" + string(strconv.AppendInt(buf[:0], number, 10))
}

func LockMergeWindowPostBudget(installation string) Take {
	return take(&MergeWindowPostBudget, Exclusive, Transaction, installation, MergeWindowPostBudgetNamespace, installation)
}

func LockConditionalEditQueue(artifact string) Take {
	return take(&ConditionalEditQueue, Exclusive, Transaction, artifact, ConditionalEditQueueNamespace, artifact)
}

func LockProjectCopies(project string) Take {
	return take(&ProjectCopies, Exclusive, Transaction, project, ProjectCopiesNamespace, project)
}

func LockDecisionStep(mode Mode) Take {
	return take(&DecisionStep, mode, Session, "", DecisionStepKey)
}

func LockDecisionRestore(mode Mode) Take {
	return take(&DecisionRestore, mode, Session, "", DecisionRestoreKey)
}

func LockProjectArtifacts(project string) Take {
	return take(&ProjectArtifacts, Exclusive, Transaction, project, project)
}

func LockDocumentRoom(room string, mode Mode, scope Scope) Take {
	return take(&DocumentRoom, mode, scope, room, room)
}

func LockDutyLease(lease string) Take {
	return take(&DutyLease, Tried, Session, lease, LeaseNamespace, lease)
}

func LockSearchCoverageCounts() Take { return take(&SearchCoverageCounts, Exclusive, Transaction, "") }

func LockFilesBackfill() Take { return take(&FilesBackfill, Tried, Session, "", FilesBackfillKey) }

func LockPriorityRank() Take { return take(&PriorityRank, Exclusive, Transaction, "") }

func LockProcessRegistry() Take {
	return take(&ProcessRegistry, Exclusive, Transaction, "", ProcessRegistryKey)
}

func TryBuildAnnounce() Take { return take(&BuildAnnounce, Tried, Transaction, "", BuildAnnounceKey) }

func LockRepoRename() Take { return take(&RepoRename, Exclusive, Transaction, "", RepoRenameNamespace) }

func LockMigration() Take { return take(&Migration, Tried, Session, "", MigrationKey) }

// LockPriorityMembers takes, exclusive, the lock every recompute and fill batch of priority_members
// and issue_resolved takes before it reads a source row, through the function that spells its key.
func LockPriorityMembers() Take { return take(&PriorityMembers, Exclusive, Transaction, "") }

func (t Take) Exec(ctx context.Context, q Execer) (pgconn.CommandTag, error) {
	a := newAttempt(t)
	tag, err := q.Exec(a.context(ctx), t.statement.sql, t.args...)
	a.untraced()
	return tag, err
}

// Scan consumes a blocking take's one-row result, or the other fields of a statement that embeds
// a take. For a conditional take returning a boolean, call Try instead.
func (t Take) Scan(ctx context.Context, q RowQuerier, dest ...any) error {
	a := newAttempt(t)
	err := q.QueryRow(a.context(ctx), t.statement.sql, t.args...).Scan(dest...)
	a.untraced()
	return err
}

func (t Take) Try(ctx context.Context, q RowQuerier) (bool, error) {
	return t.try(ctx, q, time.Time{})
}

// PollTry tries once in a caller's polling loop, which owns its schedule and logs. False
// answers do not emit separate waits: the grant is timed from started (before the first try).
func (t Take) PollTry(ctx context.Context, q RowQuerier, started time.Time) (bool, error) {
	return t.try(ctx, q, started)
}

func (t Take) try(ctx context.Context, q RowQuerier, started time.Time) (bool, error) {
	a := newAttempt(t)
	a.pollStarted = started
	err := q.QueryRow(a.context(ctx), t.statement.sql, t.args...).Scan(&a.granted)
	a.untraced()
	return a.granted, err
}

// Query returns a multi-key statement's rows. Consume or close them as with pgx.Query.
// Owner tries return locked_key; rank tries return a representative project, key and grant.
func (t Take) Query(ctx context.Context, q Querier) (pgx.Rows, error) {
	a := newAttempt(t)
	rows, err := q.Query(a.context(ctx), t.statement.sql, t.args...)
	if err != nil {
		a.untraced()
		return rows, err
	}
	return a.rows(rows), nil
}

// Unlock is the inverse of a session take. Run it before returning the connection to the pool.
// If the unlock fails, close the connection instead and call ReportClosed after closing it.
type Unlock struct {
	row  *Row
	key  string
	args []any
}

func (t Take) Unlock() Unlock {
	if t.statement.Scope != Session || t.row.unlockSQL == "" {
		panic("advisorystore: no session unlock for " + t.row.Name)
	}
	return Unlock{row: t.row, key: t.key, args: t.args}
}

func (u Unlock) SQL() (string, []any) { return u.row.unlockSQL, u.args }

// Try executes the existing unlock statement, returns its boolean and stops the hold timer only
// on a true answer. The connection remains owned by the caller.
func (u Unlock) Try(ctx context.Context, q RowQuerier) (bool, error) {
	var freed bool
	sql, args := u.SQL()
	// Pass the result to the tracer by reference: pgx sets it before the end callback.
	ctx = context.WithValue(ctx, unlockKey{}, unlockResult{unlock: u, freed: &freed})
	err := q.QueryRow(ctx, sql, args...).Scan(&freed)
	return freed, err
}

type unlockKey struct{}
type unlockResult struct {
	unlock Unlock
	freed  *bool
}

// watchedRows reads the try's text key before Next or Close lets pgx end the statement.
// Blocking owner statements need not decode a key: they grant every key or fail.
type watchedRows struct {
	pgx.Rows
	a *attempt
}

func (r *watchedRows) Next() bool {
	if !r.Rows.Next() {
		r.a.untraced()
		return false
	}
	if r.a.traced && r.a.take.triesEachKey() {
		a := r.a
		if a.take.row == &IssueRank {
			var granted bool
			if err := r.Rows.Scan(nil, nil, &granted); err != nil || !granted {
				return true
			}
		}
		key := string(r.Rows.RawValues()[0])
		if a.keyGrant == "" {
			a.keyGrant = key
		} else {
			if a.keyGrants == nil {
				a.keyGrants = map[string]struct{}{a.keyGrant: {}}
			}
			a.keyGrants[key] = struct{}{}
		}
	}
	return true
}

func (r *watchedRows) Close() {
	if r.a.traced && r.a.take.triesEachKey() {
		// Closing pgx.Rows discards unread keys before TraceQueryEnd. Read those
		// grants first so an early close still tracks every lock the server took.
		for r.Next() {
		}
	}
	r.Rows.Close()
	r.a.untraced()
}
