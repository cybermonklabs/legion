package advisorystore

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Execer, RowSender and Querier are what a take's Exec, Scan and Query run on: a transaction, a
// savepoint of one, a connection or a pool. Each also sends a batch (BatchSender), since a take
// that waits goes out in one, between the statements around its wait (lockwait.go).
type Execer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	BatchSender
}

// RowQuerier is what a try and an unlock run on: neither waits, so each goes out alone.
type RowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

type RowSender interface {
	RowQuerier
	BatchSender
}

type Querier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	BatchSender
}

// Take is one fully bound statement. Its constructors supply the row identity independently of
// SQL text, so the tracer can distinguish two uses of the same text without inspecting it.
// A transaction-scoped take may use a transaction, savepoint, connection or pool. For a session
// scope, pass a dedicated or checked-out connection and keep it until unlocking or closing.
//
// Each Go call takes its lock through its row's take: alone (Exec, Scan, Query, Try), in a Batch
// beside other takes and the read they guard, or tracked on a write phase's batch
// (store.WriteBatch). A take carries its row's statement text and keys, which are those the build
// before the registry took (TestEveryRowTakesItsKeyAtTheBase), so a build with the registry and a
// build without it share every lock. The registry keeps each statement's text unexported, so
// outside it a lock is taken only through a take; code that needs the text, such as an embed, a
// tracked batch or a test's wait in pg_stat_activity, reads it from the take (SQL).
type Take struct {
	row       *Row
	statement Statement
	args      []any
	key       string
	keys      []string
	owners    bool
	embedded  bool // Embed gave it a statement of the caller's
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
// in their original order. The fragment's keys, mode and scope must be unchanged. The statement
// goes out alone, as the caller wrote it, under the statement_timeout in force: it does work of
// its own beside the lock, or sets the bound its lock waits under, so its bound is the caller's,
// and no statement of the registry's goes around it (Take.waits).
func (t Take) Embed(sql string, args ...any) Take {
	t.statement.sql, t.args, t.embedded = sql, args, true
	return t
}

// SQL returns the bound statement and its args, for embedding or for a batch that tracks the
// corresponding queued query through Batch.Track.
func (t Take) SQL() (string, []any) { return t.statement.sql, t.args }

func OwnerLocks(mode Mode, keys []string, legacySeconds, markSeconds float64) Take {
	t := take(&OwnerIssue, mode, Transaction, "", OwnerLockNamespace, keys, legacySeconds, markSeconds)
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

func TryDependencyLockGate() Take {
	return take(&DependencyLockGate, Tried, Transaction, "", DependencyLockGateNamespace, DependencyLockGateKey)
}

func LockProjectIssueDependencies(project string) Take {
	return take(&ProjectIssueDependencies, Exclusive, Transaction, project, project)
}

func LockDeploymentIssueDependencies() Take {
	return take(&DeploymentIssueDependencies, Exclusive, Transaction, "")
}

func LockDependencyTree(root string, mode Mode) Take {
	return take(&DependencyTree, mode, Transaction, root, DependencyTreeLockNamespace, root)
}

func LockIssueRank(project string) Take {
	return take(&IssueRank, Exclusive, Transaction, project, project)
}

func LockSpecTerms(root string) Take { return take(&SpecTerms, Exclusive, Transaction, root, root) }

// LockLensKind takes the lock of lens kind id, as the catalogue's add does before it reads
// whether it holds that id (graphstore.AddLensKind).
func LockLensKind(id string) Take { return take(&LensKind, Exclusive, Transaction, id, id) }

func LockPersonMarks(login string, mode Mode) Take {
	return take(&PersonMarks, mode, Transaction, login, PersonMarksNamespace, login)
}

func LockTestHook(conn *pgx.Conn) Take {
	return take(&TestHook, Tried, Session, "", TestHookNamespace, int32(conn.PgConn().PID()))
}

// LockStoretestTemplateBuild takes the build lock of class, a storetest template scheme's, on a
// connection to the server's postgres database.
func LockStoretestTemplateBuild(class string) Take {
	return take(&StoretestTemplateBuild, Exclusive, Session, class, class)
}

// LockStoretestTemplateHold takes the hold key of template under class, shared (a test process's
// hold) or tried (a sweep's), on a connection to the server's postgres database.
func LockStoretestTemplateHold(class, template string, mode Mode) Take {
	return take(&StoretestTemplateHold, mode, Session, class+":"+template, class, template)
}

func LockDashboardAssets(mode Mode) Take {
	return take(&DashboardAssets, mode, Transaction, "", DashboardAssetsName)
}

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

// DeliveryChangeLogCall is a call of delivery_change_log, which takes the change log's lock in SQL,
// untimed, as DrainDeliveryChanges' call does, and logs one delivery change. Each argument is an SQL
// expression for the function's parameter in that position. A statement embeds the call to log a change
// as a write of the changed row would log it.
func DeliveryChangeLogCall(kind, runKind, repo, ref, before, after string) string {
	return "delivery_change_log(" + strings.Join([]string{kind, runKind, repo, ref, before, after}, ", ") + ")"
}

func LockLegionObservations() Take {
	return take(&LegionObservations, Exclusive, Transaction, "", ObservationsLockKey)
}

func LockSearchItems() Take { return take(&SearchItems, Exclusive, Transaction, "") }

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

// LockPullRequestLinkRead takes the link-read lock of pull request number of repo, as its head
// write does before it reads the head's row.
func LockPullRequestLinkRead(repo string, number int) Take {
	return take(&PullRequestLinkRead, Exclusive, Transaction, repo+"#"+strconv.Itoa(number), repo, number)
}

// LockPullRequestLinkReads takes the link-read locks of numbers of repo in one statement, each key
// once and in the order of the keys, as the park of owed link reads does before it locks any of
// their rows.
func LockPullRequestLinkReads(repo string, numbers []int64) Take {
	t := Take{row: &PullRequestLinkRead, statement: PullRequestLinkRead.Statements[1], args: []any{repo, numbers}}
	t.keys = make([]string, 0, len(numbers))
	for _, number := range numbers {
		t.keys = append(t.keys, repo+"#"+strconv.FormatInt(number, 10))
	}
	return t
}

// LockPriorityMembers takes the lock every writer of priority_members and issue_resolved takes
// before it reads a source row, through the function that spells its key.
func LockPriorityMembers() Take { return take(&PriorityMembers, Exclusive, Transaction, "") }

// LockMergeWindowPostBudget takes the lock of installation's rolling post budget.
func LockMergeWindowPostBudget(installation string) Take {
	return take(&MergeWindowPostBudget, Exclusive, Transaction, installation, MergeWindowPostBudgetNamespace, installation)
}

// Exec runs the take. One that waits goes out in a batch of its own, between the statements
// around its wait (lockwait.go), all in one round trip; a try, or a statement of the caller's
// that embeds the take (Embed), goes out alone.
func (t Take) Exec(ctx context.Context, q Execer) (pgconn.CommandTag, error) {
	if t.waits() {
		item, results := t.sendWaiting(ctx, q)
		tag, err := item.Exec(results)
		if err := closeResults(results, err); err != nil {
			return pgconn.CommandTag{}, err
		}
		return tag, nil
	}
	a := newAttempt(t)
	tag, err := q.Exec(a.context(ctx), t.statement.sql, t.args...)
	a.untraced()
	return tag, err
}

// Scan consumes a blocking take's one-row result, or the other fields of a statement that embeds
// a take. For a conditional take returning a boolean, call Try instead. A take that waits goes out
// as Exec sends it.
func (t Take) Scan(ctx context.Context, q RowSender, dest ...any) error {
	if t.waits() {
		item, results := t.sendWaiting(ctx, q)
		return closeResults(results, item.scan(results, dest...))
	}
	a := newAttempt(t)
	err := q.QueryRow(a.context(ctx), t.statement.sql, t.args...).Scan(dest...)
	a.untraced()
	return err
}

// sendWaiting sends t, a take that waits, in a batch of its own on q, and answers its item and the
// batch's results, which the caller reads through the item and closes.
func (t Take) sendWaiting(ctx context.Context, q BatchSender) (QueuedTake, pgx.BatchResults) {
	var locks Batch
	batch := &pgx.Batch{}
	item := locks.Queue(batch, t)
	return item, locks.Send(ctx, q, batch)
}

// closeResults closes results and answers err, or else Close's failure.
func closeResults(results pgx.BatchResults, err error) error {
	if closeErr := results.Close(); err == nil {
		err = closeErr
	}
	return err
}

func (t Take) Try(ctx context.Context, q RowQuerier) (bool, error) {
	return t.try(ctx, q, time.Time{})
}

// PollTry tries once in a caller's polling loop, which owns its schedule and logs, on conn with
// pgx.QueryExecModeExec: one round trip that names no prepared statement, for a connection whose
// statement cache a reset empties. False answers do not emit separate waits: the grant is timed
// from started (before the first try).
func (t Take) PollTry(ctx context.Context, conn *pgx.Conn, started time.Time) (bool, error) {
	return t.try(ctx, conn, started, pgx.QueryExecModeExec)
}

func (t Take) try(ctx context.Context, q RowQuerier, started time.Time, options ...any) (bool, error) {
	a := newAttempt(t)
	a.pollStarted = started
	err := q.QueryRow(a.context(ctx), t.statement.sql, withOptions(options, t.args)...).Scan(&a.granted)
	a.untraced()
	return a.granted, err
}

// withOptions is args after pgx's query options, such as a query exec mode, which pgx reads off
// the front of a statement's arguments: args itself where there are none.
func withOptions(options, args []any) []any {
	if len(options) == 0 {
		return args
	}
	return append(options, args...)
}

// Query returns the owner statement's rows. Consume or close them as with pgx.Query. For a try,
// the returned locked_key column tells the tracker which keys were granted. A take that waits goes
// out as Exec sends it: its rows read the answer of the statement after it, and free the batch's
// connection, once they end (Next or Close).
func (t Take) Query(ctx context.Context, q Querier) (pgx.Rows, error) {
	if t.waits() {
		item, results := t.sendWaiting(ctx, q)
		return item.query(results, true)
	}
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

func (t Take) unlocks() bool {
	return t.statement.Scope == Session && t.statement.Mode != Shared && t.row.unlockSQL != ""
}

// Unlock answers the unlock of a session take. A shared session take has none: a row's unlock
// statement frees an exclusive hold, which a shared hold is not, so a shared hold ends at the close
// of its connection.
func (t Take) Unlock() Unlock {
	if !t.unlocks() {
		panic("advisorystore: no session unlock for " + t.row.Name)
	}
	return Unlock{row: t.row, key: t.key, args: t.args}
}

func (u Unlock) SQL() (string, []any) { return u.row.unlockSQL, u.args }

// Try executes the existing unlock statement, returns its boolean and stops the hold timer only
// on a true answer. The connection remains owned by the caller.
func (u Unlock) Try(ctx context.Context, q RowQuerier) (bool, error) { return u.try(ctx, q) }

// TryInExecMode is Try sent on conn with pgx.QueryExecModeExec, for a connection its caller closes
// next, where a cached statement would be prepared for one use.
func (u Unlock) TryInExecMode(ctx context.Context, conn *pgx.Conn) (bool, error) {
	return u.try(ctx, conn, pgx.QueryExecModeExec)
}

func (u Unlock) try(ctx context.Context, q RowQuerier, options ...any) (bool, error) {
	var freed bool
	sql, args := u.SQL()
	// Pass the result to the tracer by reference: pgx sets it before the end callback.
	ctx = context.WithValue(ctx, unlockKey{}, unlockResult{unlock: u, freed: &freed})
	err := q.QueryRow(ctx, sql, withOptions(options, args)...).Scan(&freed)
	return freed, err
}

type unlockKey struct{}
type unlockResult struct {
	unlock Unlock
	freed  *bool
}

// watchedRows reads the try's text key before Next or Close lets pgx end the statement.
// The blocking owner statement returns only a fleet flag, so it does not need to decode a key.
type watchedRows struct {
	pgx.Rows
	a *attempt
}

func (r *watchedRows) Next() bool {
	if !r.Rows.Next() {
		r.a.untraced()
		return false
	}
	if r.a.traced && r.a.take.owners && r.a.take.statement.Mode == Tried {
		a := r.a
		key := string(r.RawValues()[0])
		if a.ownerGrant == "" {
			a.ownerGrant = key
		} else {
			if a.ownerGrants == nil {
				a.ownerGrants = map[string]struct{}{a.ownerGrant: {}}
			}
			a.ownerGrants[key] = struct{}{}
		}
	}
	return true
}

func (r *watchedRows) Close() {
	r.Rows.Close()
	r.a.untraced()
}
