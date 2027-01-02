package advisorystore

import (
	"context"
	"errors"
	"regexp"
	"slices"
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
// A caller on its row takes the row's lock through its take: alone (Exec, Scan, Query, Try), in a
// Batch beside other takes and the read they guard, or tracked on a batch of the caller's own
// (Batch.Track). A take carries its row's statement text and keys, which are those the build
// before the registry took (TestEveryRowTakesItsKeyAtTheBase), so a build with the registry and a
// build without it share every lock. The registry keeps each statement's text unexported; code
// that needs the text, such as a tracked batch or a test's wait in pg_stat_activity, reads the
// statement the take sends from the take (SQL), and an embed reads the row's statement (Fragment).
type Take struct {
	row             *Row
	statement       Statement
	args            []any
	key             string
	keys            []string
	owners          ownerKeys
	firstRefused    bool
	answersGrants   bool
	embedded        bool
	embeddedHold    Mode
	answersIfTaken  bool
	heldAsStatement bool
}

func take(row *Row, mode Mode, scope Scope, key string, args ...any) Take {
	for _, statement := range row.Statements {
		if statement.Mode == mode && statement.Scope == scope {
			return Take{row: row, statement: statement, key: key, args: args}
		}
	}
	panic("advisorystore: unsupported take of " + row.Name)
}

// TakeOf is the take of row's statement of mode and scope for the row's key inputs, given in the
// order of its key form's parts: for a taker outside the registry, such as storetest, and for the
// registry's own constructors whose statements bind their key inputs alone. It builds the key from
// the key form. It panics where the row lists no statement of that mode and scope, where inputs
// are not one for each input part of the key form, where a part folds its input in Postgres, and
// where the statement binds anything but those inputs.
func TakeOf(row *Row, mode Mode, scope Scope, inputs ...string) Take {
	t := take(row, mode, scope, strings.Join(inputs, ":"))
	parts := []KeyPart{row.Key.First, row.Key.Second}
	for _, part := range parts {
		if part.Transform != 0 {
			panic("advisorystore: a take of " + row.Name + " folds its input in Postgres; build it by its own constructor")
		}
		switch part.Form {
		case HashInput, ExtendedHashInput:
			if len(t.args) == len(inputs) {
				panic("advisorystore: a take of " + row.Name + " has more input parts than inputs")
			}
			t.args = append(t.args, inputs[len(t.args)])
		case InputNumber:
			if len(t.args) == len(inputs) {
				panic("advisorystore: a take of " + row.Name + " has more input parts than inputs")
			}
			number, err := strconv.ParseInt(inputs[len(t.args)], 10, 64)
			if err != nil {
				panic("advisorystore: a take of " + row.Name + " has a number input that is no number: " + inputs[len(t.args)])
			}
			t.args = append(t.args, number)
		}
	}
	if len(t.args) != len(inputs) || placeholders(t.statement.sql) != len(inputs) {
		panic("advisorystore: a take of " + row.Name + " binds other arguments than its key inputs; build it by its own constructor")
	}
	return t
}

var placeholder = regexp.MustCompile(`\$([0-9]+)`)

func placeholders(sql string) int {
	highest := 0
	for _, match := range placeholder.FindAllStringSubmatch(sql, -1) {
		n, _ := strconv.Atoi(match[1])
		highest = max(highest, n)
	}
	return highest
}

// Embed times a statement that uses the take's statement (Fragment) as a fragment. Bind the full
// statement's args in their original order. The fragment's keys, mode and scope must be unchanged.
// The statement goes out alone, as the caller wrote it, under the statement_timeout in force: it
// does work of its own beside the lock, or sets the bound its lock waits under, so its bound is the
// caller's, and no statement of the registry's goes around it (Take.waits). It is timed by the
// client, from its send to its answer.
func (t Take) Embed(sql string, args ...any) Take {
	t.embeddedHold = t.holdMode()
	t.statement.sql, t.args, t.embedded = sql, args, true
	return t
}

// EmbedIfAnswered is Embed for a statement that takes the lock only where it answers a row, as one
// that embeds the fragment in a case of its where does. Read it through Scan, which answers
// pgx.ErrNoRows where the statement answered none: such a statement records no wait, no hold and no
// take. One that fails records its wait, as any embed does. Only Scan reads whether such a
// statement answered on a connection without the registry's tracer, so Exec, Query and the tries
// refuse it before they send anything. It panics for a take whose answer already says what it took
// in another form (a try that names its refused key, one whose rows name their grants, or
// TryMeaningVectorsOwners).
func (t Take) EmbedIfAnswered(sql string, args ...any) Take {
	if t.firstRefused || t.answersGrants || t.heldAsStatement {
		panic("advisorystore: a take of " + t.row.Name + " already answers what it took in its own form")
	}
	t = t.Embed(sql, args...)
	t.answersIfTaken = true
	return t
}

// SQL returns the statement the take sends, and its args. A take that waits goes out in a batch
// (Batch.Send) as its timed statement (timedStatement), which answers the server's clock at its
// grant before the statement's own columns. A try and a take that a statement of the caller's
// embeds (Embed) go out alone as their own statement; a try queued on a batch goes out timed too
// (Batch.Track). A batch that tracks the take's queued query (Batch.Track), a test that finds a
// session waiting on the take in pg_stat_activity, and a holder that takes the same lock by hand
// send or read this text.
func (t Take) SQL() (string, []any) {
	if t.waits() {
		return t.timedSQL(), t.args
	}
	return t.statement.sql, t.args
}

// Fragment returns the take's statement as its row holds it, and its args, for a statement of the
// caller's that embeds it (Embed), or for store.ExecLockWait, which lifts the statement_timeout itself.
func (t Take) Fragment() (string, []any) { return t.statement.sql, t.args }

const clockSQL = `select clock_timestamp()`

var timed = func() map[string]string {
	timed := map[string]string{}
	for _, row := range Rows {
		for _, statement := range row.Statements {
			if statement.sql != "" {
				timed[statement.sql] = timedStatement(statement.sql)
			}
		}
	}
	return timed
}()

func (t Take) timedSQL() string {
	sql, ok := timed[t.statement.sql]
	if !ok {
		panic("advisorystore: no timed statement for a take of " + t.row.Name)
	}
	return sql
}

func timedStatement(sql string) string {
	return `select clock_timestamp(), * from (` + sql + ` offset 0) as taken`
}

func LockClickHouseMigration() Take {
	return take(&ClickHouseMigration, Tried, Session, "", ClickHouseMigrationKey)
}

// LockGitHubGraphQLSlot takes installation's key of the GraphQL lane bulk names, for the session
// of that lane's connection it is taken on.
func LockGitHubGraphQLSlot(installation int64, bulk bool) Take {
	return take(&GitHubGraphQLSlot, Exclusive, Session, strconv.FormatInt(installation, 10)+":"+strconv.FormatBool(bulk), installation, bulk)
}

func LockIndexRetirement() Take {
	return take(&IndexRetirement, Tried, Session, "", IndexRetirementKey)
}

func LockMachineLoginApprovals(email string, mode Mode) Take {
	return take(&MachineLoginApprovals, mode, Transaction, strings.ToLower(strings.Trim(email, " ")), email)
}

func LockMigration() Take { return take(&Migration, Tried, Session, "", MigrationKey) }

func LockMigrationRun() Take {
	return take(&MigrationRun, Shared, Session, "", MigrationRunKey)
}

func LockWorkflowTaskAttemptKeysFill() Take {
	return take(&WorkflowTaskAttemptKeysFill, Tried, Session, "", WorkflowTaskAttemptKeysFillKey)
}

func LockOwedIndexBuild() Take {
	return take(&OwedIndexBuild, Tried, Session, "", OwedIndexLockKey)
}

func LockSearchIndexBuild() Take {
	return take(&SearchIndexBuild, Tried, Session, "", SearchIndexLockKey)
}

func LockSearchItems() Take { return take(&SearchItems, Exclusive, Transaction, "") }

func LockSessionOwners(logins []string) Take {
	t := take(&SessionOwner, Exclusive, Transaction, "", logins)
	t.keys = logins
	if t.keys == nil {
		t.keys = []string{}
	}
	return t
}

func LockSessionOwnerShared(login string) Take {
	return TakeOf(&SessionOwner, Shared, Transaction, login)
}

func LockSessionTie(session string) Take {
	return TakeOf(&SessionTie, Exclusive, Transaction, session)
}

func LockAccessGroupName(name string) Take {
	return TakeOf(&AccessGroupName, Exclusive, Transaction, name)
}

func LockDeploymentIssueDependencies(mode Mode) Take {
	return take(&DeploymentIssueDependencies, mode, Transaction, "")
}

// LockDependencyTree takes the lock of the issue tree whose root is the issue root in mode,
// exclusive for a write that changes the tree and shared for a write that only reads it.
func LockDependencyTree(root string, mode Mode) Take {
	return take(&DependencyTree, mode, Transaction, root, DependencyTreeLockNamespace, root)
}

func LockIssueRank(project string) Take {
	return TakeOf(&IssueRank, Exclusive, Transaction, project)
}

// TryIssueRanks tries the issue rank key of each of projects once, in ascending key order, and
// stops at the first key it is not granted, which its one row names: the least project of projects
// that gives that key, and the key. It answers no row where it was granted every key. Read its
// answer through Query; it goes out alone, never in a batch. Each key it took, those below a
// refused one included, is held, timed and recorded to the end of its transaction, which a caller
// refused a key rolls back: the statement names the projects of the keys below the refused one in
// a last column of its row, which the registry reads and hides from the caller.
func TryIssueRanks(projects []string) Take {
	t := take(&IssueRank, Tried, Transaction, "", projects)
	t.keys, t.firstRefused = projects, true
	if t.keys == nil {
		t.keys = []string{}
	}
	return t
}

// LockLensKind takes the lock of lens kind id, as the catalogue's add does before it reads
// whether it holds that id (graphstore.AddLensKind).
func LockLensKind(id string) Take { return TakeOf(&LensKind, Exclusive, Transaction, id) }

func LockDashboardAssets(mode Mode) Take {
	return take(&DashboardAssets, mode, Transaction, "", DashboardAssetsName)
}

// LockDeployProgram takes the lock of program's deploys of repo in mode: exclusive for a deploy
// write, shared for a close that compares the program's current deploys.
func LockDeployProgram(repo, program string, mode Mode) Take {
	return take(&DeployProgram, mode, Transaction, repo+":"+program, repo, program)
}

// LockDeployProgramSet takes the lock of repo's set of deploy programs in mode: shared for a deploy
// write, before its program's lock (LockDeployProgram), and exclusive for a close whose check of
// the live deploy names no program.
func LockDeployProgramSet(repo string, mode Mode) Take {
	return TakeOf(&DeployProgramSet, mode, Transaction, repo)
}

// DeliveryChangeLogCall is a call of delivery_change_log, which takes the change log's lock in SQL,
// untimed, and logs one delivery change. Each argument is an SQL expression for the function's
// parameter in that position. A statement embeds the call to log a change as a write of the changed
// row would log it.
func DeliveryChangeLogCall(kind, runKind, repo, ref, before, after string) string {
	return "delivery_change_log(" + strings.Join([]string{kind, runKind, repo, ref, before, after}, ", ") + ")"
}

// MeaningVectorsOwnerTry is a try of MeaningVectorsOwner's key of the owner that kind and owner
// name, each an SQL expression: a statement that tries the owners of the rows it reads embeds it once
// for each of them, and goes out through TryMeaningVectorsOwners, as a move of a project's vectors,
// the owner repair, the repeat pass and the stale sweep do.
func MeaningVectorsOwnerTry(kind, owner string) string {
	return "pg_try_advisory_xact_lock(hashtextextended('meaning_vectors:' || " + kind + " || '/' || " + owner + ", 0))"
}

// TryMeaningVectorsOwners is the take of sql, bound to args, a statement that tries
// MeaningVectorsOwner's key of one or more owners, each through MeaningVectorsOwnerTry. Read it
// through Scan. Its answer alone says which keys it took, so the registry times the statement as
// one take of the row, whatever it took: one wait, the statement's time, and on a connection with
// the registry's tracer one hold and one take on the lock-order record, from its answer to the end
// of its transaction. A later such statement of the same transaction records its wait alone.
func TryMeaningVectorsOwners(sql string, args ...any) Take {
	t := take(&MeaningVectorsOwner, Tried, Transaction, "").Embed(sql, args...)
	t.heldAsStatement = true
	return t
}

// MeaningVectorsSetRepeatsCall is a call of meaning_vectors_set_repeats, which takes, in SQL and
// untimed, MeaningVectorsOwner's key of each owner whose copies it marks. Each argument is an SQL
// expression for the function's parameter in that position.
func MeaningVectorsSetRepeatsCall(project, owner, from, to string) string {
	return "public.meaning_vectors_set_repeats(" + strings.Join([]string{project, owner, from, to}, ", ") + ")"
}

func LockLegionObservations() Take {
	return take(&LegionObservations, Exclusive, Transaction, "", ObservationsLockKey)
}

func LockProjectCopies(project string) Take {
	return take(&ProjectCopies, Exclusive, Transaction, project, ProjectCopiesNamespace, project)
}

// TryProjectCopies is the try a document's settlement makes of its project's copy lock while it
// holds the document's room. The published order puts project-copies before document-room, the
// order in which an ask's block write takes them, so a settlement never waits for the copy lock
// under a room: one refused the try starts again and takes LockProjectCopies before the room.
func TryProjectCopies(project string) Take {
	return take(&ProjectCopies, Tried, Transaction, project, ProjectCopiesNamespace, project)
}

func LockDocumentRoom(room string, mode Mode, scope Scope) Take {
	return TakeOf(&DocumentRoom, mode, scope, room)
}

func LockDutyLease(lease string) Take {
	return take(&DutyLease, Tried, Session, lease, LeaseNamespace, lease)
}

// TryDutyLeaseForTransaction tries the duty lease named lease until the transaction it is sent in
// ends.
func TryDutyLeaseForTransaction(lease string) Take {
	return take(&DutyLease, Tried, Transaction, lease, LeaseNamespace, lease)
}

// LockDutyLeaseShared waits for the duty lease named lease shared until the transaction it is sent
// in ends, as the end of a search index compaction step does, only once it cancelled the step, in
// the statement that cancels it (EmbedIfAnswered).
func LockDutyLeaseShared(lease string) Take {
	return take(&DutyLease, Shared, Transaction, lease, LeaseNamespace, lease)
}

func LockSearchCoverageCounts() Take { return take(&SearchCoverageCounts, Exclusive, Transaction, "") }

func LockFilesBackfill() Take { return take(&FilesBackfill, Tried, Session, "", FilesBackfillKey) }

func LockPriorityRank() Take { return take(&PriorityRank, Exclusive, Transaction, "") }

func LockProcessRegistry() Take {
	return take(&ProcessRegistry, Exclusive, Transaction, "", ProcessRegistryKey)
}

func TryBuildAnnounce() Take { return take(&BuildAnnounce, Tried, Transaction, "", BuildAnnounceKey) }

// TryBuildAnnounceSession tries the announcement publisher's session lock.
func TryBuildAnnounceSession() Take {
	return take(&BuildAnnounce, Tried, Session, "", BuildAnnounceKey)
}

func linkReadIdentity(repo string, number int64) string {
	return strings.ToLower(repo) + "#" + strconv.FormatInt(number, 10)
}

func distinctKeys(keys []string) []string {
	slices.Sort(keys)
	return slices.Compact(keys)
}

// TryPullRequestLinkReadShared tries a shared hold of a pull request's head while its task report is checked.
func TryPullRequestLinkReadShared(repo string, number int) Take {
	return sharedTry(&PullRequestLinkRead, linkReadIdentity(repo, int64(number)), repo, number)
}

func sharedTry(row *Row, key string, args ...any) Take {
	for _, statement := range row.Statements {
		if statement.Scope == Transaction && statement.triesShared() {
			return Take{row: row, statement: statement, key: key, args: args}
		}
	}
	panic("advisorystore: " + row.Name + " lists no shared try")
}

// LockPullRequestLinkReads takes the link-read locks of numbers of repo in one statement, each key
// once and in the order of the keys, as the park of owed link reads does before it locks any of
// their rows.
func LockPullRequestLinkReads(repo string, numbers []int64) Take {
	t := Take{row: &PullRequestLinkRead, statement: PullRequestLinkRead.Statements[1], args: []any{repo, numbers}}
	t.keys = make([]string, 0, len(numbers))
	for _, number := range numbers {
		t.keys = append(t.keys, linkReadIdentity(repo, number))
	}
	t.keys = distinctKeys(t.keys)
	return t
}

// LockPullRequestLinkReadPairs takes the link-read locks of the pull requests numbers[i] of
// repos[i] in one statement, each key once and in the order of the keys, as a plan that binds its
// tasks to pull requests does before it reads them.
func LockPullRequestLinkReadPairs(repos []string, numbers []int) Take {
	t := Take{row: &PullRequestLinkRead, statement: PullRequestLinkRead.Statements[2], args: []any{repos, numbers}}
	t.keys = make([]string, 0, len(numbers))
	for i, number := range numbers {
		t.keys = append(t.keys, linkReadIdentity(repos[i], int64(number)))
	}
	t.keys = distinctKeys(t.keys)
	return t
}

// LockPullRequestHeadIdentities locks each immutable repository and pull ID pair in key order.
func LockPullRequestHeadIdentities(repositoryIDs, pullIDs []int64) Take {
	args := PullRequestHeadIdentityArgs(repositoryIDs, pullIDs)
	t := take(&PullRequestHeadIdentity, Exclusive, Transaction, "", args)
	t.keys = args
	return t
}

func PullRequestHeadIdentityArgs(repositoryIDs, pullIDs []int64) []string {
	args := make([]string, 0, len(repositoryIDs))
	for i, repositoryID := range repositoryIDs {
		args = append(args, strconv.FormatInt(repositoryID, 10)+":"+strconv.FormatInt(pullIDs[i], 10))
	}
	return distinctKeys(args)
}

// LockMergeWindowPostBudget takes the lock of installation's rolling post budget.
func LockMergeWindowPostBudget(installation string) Take {
	return take(&MergeWindowPostBudget, Exclusive, Transaction, installation, MergeWindowPostBudgetNamespace, installation)
}

// LockGoingAgent takes the lock of instance's working command-bar runs.
func LockGoingAgent(instance string) Take {
	return TakeOf(&GoingAgent, Exclusive, Transaction, instance)
}

// LockGoingRuns takes the lock of login's command-bar runs.
func LockGoingRuns(login string) Take {
	return TakeOf(&GoingRuns, Exclusive, Transaction, login)
}

// TryGoingRuns tries the lock of login's command-bar runs.
func TryGoingRuns(login string) Take {
	return TakeOf(&GoingRuns, Tried, Transaction, login)
}

// LockExternalIssueCreation serializes imports of the same external reference before their link reservation.
func LockExternalIssueCreation(reference string) Take {
	return take(&IssueCreateExternal, Exclusive, Transaction, reference, reference)
}

// TryRecipientsCatchUp tries the deployment's recipients catch-up cursor for one transaction.
func TryRecipientsCatchUp() Take {
	return take(&RecipientsCatchUp, Tried, Transaction, "")
}

// TryEventIDsRaise tries the lock of the event id raise until the transaction it is sent in ends.
func TryEventIDsRaise() Take { return take(&EventIDsRaise, Tried, Transaction, "") }

// LockMeaningVectorIndexBuild tries the session key of the meaning vector index build.
func LockMeaningVectorIndexBuild() Take {
	return take(&MeaningVectorIndexBuild, Tried, Session, "", MeaningVectorsIndexLockKey)
}

// LockMeaningGraphBuilds takes the meaning graph builds' key shared for the session.
func LockMeaningGraphBuilds() Take {
	return take(&MeaningGraphBuilds, Shared, Session, "", MeaningGraphBuildsKey)
}

// LockGitHubSnippetCache takes the lock of the snippet cache's publication, of the deletion of a
// name's files when the name passes to another repository, and of the cache's prune.
func LockGitHubSnippetCache() Take { return take(&GitHubSnippetCache, Exclusive, Transaction, "") }

// TryMeaningVectorPartition tries the key of a step that moves a project's vectors into or out of
// its meaning vector partition, for its transaction.
func TryMeaningVectorPartition() Take {
	return take(&MeaningVectorPartition, Tried, Transaction, "", MeaningVectorsPartitionKey)
}

// LockTextTreePartition takes the display tree partition key for its transaction, waiting, as an
// ensure of a version's partition does before it reads the partitions.
func LockTextTreePartition() Take {
	return take(&TextTreePartition, Exclusive, Transaction, "", TextTreePartitionLockKey)
}

// TryTextTreePartition tries the display tree partition key for its session, as a repair of a
// detach-pending partition does, on a connection it keeps until the key's unlock (Unlock).
func TryTextTreePartition() Take {
	return take(&TextTreePartition, Tried, Session, "", TextTreePartitionLockKey)
}

// FillMeaningVectorsBatch calls meaning_vectors_fill_batch(limit), which tries the owner key of
// each owner of its batch in SQL, untimed, and answers how many copies it wrote and whether the
// fill is done or paused.
func FillMeaningVectorsBatch(ctx context.Context, q RowQuerier, limit int) (written int64, done, paused bool, err error) {
	err = q.QueryRow(ctx, meaningVectorsFillBatchSQL, limit).Scan(&written, &done, &paused)
	return written, done, paused, err
}

// LockMergeBotStagingStart takes the lock of the start of repo's merge bot staging.
func LockMergeBotStagingStart(repo string) Take {
	return TakeOf(&MergeBotStagingStart, Exclusive, Transaction, repo)
}

// LockCILaneControls takes the lock of the CI lane's controls.
func LockCILaneControls() Take {
	return take(&CILaneControls, Exclusive, Transaction, "")
}

// LockCILoss takes the lock of one receipt debt, receipt being its copy stream, its stream epoch
// and the receipted object's key, joined by colons.
func LockCILoss(receipt string) Take {
	return TakeOf(&CILoss, Exclusive, Transaction, receipt)
}

// LockCILosses takes the locks of receipts in one statement, each key once and in the order of the
// keys.
func LockCILosses(receipts []string) Take {
	return Take{row: &CILoss, statement: CILoss.Statements[1], args: []any{receipts},
		keys: distinctKeys(append([]string{}, receipts...))}
}

// TryCILosses tries the lock of each of receipts once. Its rows name the receipts whose key it was
// granted, one for each place of receipts. Read them through Query; it goes out alone, never in a
// batch.
func TryCILosses(receipts []string) Take {
	return answeringGrants(&CILoss, CILoss.Statements[2], receipts)
}

// LockGitHubSendAllowances takes the locks of the GitHub send shares keys in one statement, each
// key once and in the order of the keys' hashes, the same in every process.
func LockGitHubSendAllowances(keys []string) Take {
	return Take{row: &GitHubSendAllowances, statement: GitHubSendAllowances.Statements[0], args: []any{keys},
		keys: distinctKeys(append([]string{}, keys...))}
}

// LockMergeWindowBase takes the lock of repo's merge-window base.
func LockMergeWindowBase(repo string) Take {
	return TakeOf(&MergeWindowBase, Exclusive, Transaction, repo)
}

// LockMergeWindowReadinessCheck takes the lock of the recorded GitHub readiness check runs of
// commit sha of repo.
func LockMergeWindowReadinessCheck(repo, sha string) Take {
	return take(&MergeWindowReadinessCheck, Exclusive, Transaction, repo+":"+sha, repo, sha)
}

// LockPushWaits takes the lock of the push waits, as the sender's comparison and an enrollment do
// first in their transactions.
func LockPushWaits() Take { return take(&PushWaits, Exclusive, Transaction, "") }

// LockHNSWFreezeWork takes the HNSW freeze's work guard, tried by a pass or held, waiting, by
// freezetest's fixture, on a connection of the caller's own.
func LockHNSWFreezeWork(mode Mode) Take {
	return take(&HNSWFreezeWork, mode, Session, "", HNSWFreezeWorkNamespace)
}

// TryBacklinkCountsExpansion tries the key of the kept backlink counts' expansion, for its
// transaction.
func TryBacklinkCountsExpansion() Take {
	return take(&BacklinkCountsExpansion, Tried, Transaction, "")
}

// TryBacklinkCountsMarkedAsks is the try of each marked ask's key in the where of the recount's
// select, over m(target_id), the marked asks. TryBacklinkCountsAsksToFill is the try of each ask's
// key in the where of the fill's select, over a, the elements of its array of asks. Embed the
// fragment (Fragment) in that select, whose every row names in its first column an ask whose key
// it was granted, and read the select through Query: it goes out alone, never in a batch. The
// registry times, holds and records only the keys of the asks the select answers, and a select
// that answers no row observes no wait.
func TryBacklinkCountsMarkedAsks() Take {
	return answeringGrants(&BacklinkCountsAsk, BacklinkCountsAsk.Statements[0])
}

func TryBacklinkCountsAsksToFill() Take {
	return answeringGrants(&BacklinkCountsAsk, BacklinkCountsAsk.Statements[1])
}

func answeringGrants(row *Row, statement Statement, args ...any) Take {
	return Take{row: row, statement: statement, args: args, keys: []string{}, answersGrants: true}
}

// TryKeyFillBatchTurn tries the turn of a batch of the key fill or of the session tuples fill, for
// its transaction.
func TryKeyFillBatchTurn() Take {
	return take(&KeyFillBatchTurn, Tried, Transaction, "", KeyFillBatchTurnKey)
}

// TryMigrationShared tries the migration key shared for its transaction, as a batch of the key fill
// does after its turn, so that a migration's hold refuses the batch.
func TryMigrationShared() Take { return sharedTry(&Migration, "", MigrationKey) }

// LockSessionFirstUse takes the first-use lock of session, as the use that makes the session's row
// does before it reads whether the session wrote before.
func LockSessionFirstUse(session string) Take {
	return take(&SessionFirstUse, Exclusive, Transaction, session, SessionFirstUseNamespace, session)
}

// TrySessionFirstUses is the try of each session's first-use key in the where of a select over
// named(session), the distinct sessions of a batch of the key fill. Embed the fragment (Fragment) as
// the only condition of that select, whose every row names in its first column a session whose key
// it was granted, and read the select through Query: it goes out alone, never in a batch. The
// registry times, holds and records only the keys of the sessions the select answers.
func TrySessionFirstUses() Take {
	return answeringGrants(&SessionFirstUse, SessionFirstUse.Statements[1])
}

// TrySearchUpkeepRecount tries the key of the search upkeep's recount, for its transaction.
func TrySearchUpkeepRecount() Take { return take(&SearchUpkeepRecount, Tried, Transaction, "") }

// LockLegionFenceActivation takes the Legion fence's activation lock shared, as a raise does before
// it reads the registry for a process of a build that does not check the fence.
func LockLegionFenceActivation() Take {
	return take(&LegionFenceActivation, Shared, Transaction, "", FenceActivationNamespace, FenceActivationKey)
}

// LockLegionFenceGate takes project's Legion fence gate exclusive, as a raise of its fence does.
func LockLegionFenceGate(project string) Take {
	return take(&LegionFenceGate, Exclusive, Transaction, project, FenceGateNamespace, project)
}

// LockLegionFenceGateIfWrote takes project's Legion fence gate shared where its transaction wrote
// at read committed, as a daemon write's step before its commit does (legion.TransactionStep). Its
// statement answers one row where it took the gate, and no row where it did not: that take
// observes no wait and records no hold and no take.
func LockLegionFenceGateIfWrote(project string) Take {
	return take(&LegionFenceGate, Shared, Transaction, project, FenceGateNamespace, project)
}

// Exec runs the take. One that waits goes out in a batch of its own, between the statements
// around its wait (lockwait.go), and is timed on the server's clock as a batch's take is
// (Batch.Send); a statement of the caller's that embeds a take that is not a try (Embed) goes out
// alone and is timed by the client. A try's answer says what it took, which Exec drops, so its
// hold would go unrecorded: Exec refuses a try before it sends anything, and it goes through Try or
// Query.
func (t Take) Exec(ctx context.Context, q Execer) (pgconn.CommandTag, error) {
	if err := t.scanOnly(); err != nil {
		return pgconn.CommandTag{}, err
	}
	if t.statement.Mode == Tried {
		return pgconn.CommandTag{}, errors.New("advisorystore: a try of " + t.row.Name + " answers what it took, which Exec drops: send it through Try or Query")
	}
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
	a.untraced(err)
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
	failure := err
	if t.answersIfTaken {
		a.granted = err == nil
		if errors.Is(err, pgx.ErrNoRows) {
			failure = nil
		}
	}
	a.untraced(failure)
	return err
}

func (t Take) scanOnly() error {
	if !t.answersIfTaken {
		return nil
	}
	return errors.New("advisorystore: a take of " + t.row.Name + " answers a row only where it took, which only Scan reads: send it through Scan")
}

func (t Take) sendWaiting(ctx context.Context, q BatchSender) (QueuedTake, pgx.BatchResults) {
	var locks Batch
	batch := &pgx.Batch{}
	item := locks.Queue(batch, t)
	return item, locks.Send(ctx, q, batch)
}

func closeResults(results pgx.BatchResults, err error) error {
	if closeErr := results.Close(); err == nil {
		err = closeErr
	}
	return err
}

func (t Take) Try(ctx context.Context, q RowQuerier) (bool, error) {
	return t.try(ctx, q, time.Time{})
}

// TryInExecMode avoids retaining a prepared statement on a disposable connection.
func (t Take) TryInExecMode(ctx context.Context, conn *pgx.Conn) (bool, error) {
	return t.try(ctx, conn, time.Time{}, pgx.QueryExecModeExec)
}

// PollTry tries once in a caller's polling loop, which owns its schedule and logs, on conn with
// pgx.QueryExecModeExec: one round trip that names no prepared statement, for a connection whose
// statement cache a reset empties. False answers do not emit separate waits: the grant is timed
// from started (before the first try).
func (t Take) PollTry(ctx context.Context, conn *pgx.Conn, started time.Time) (bool, error) {
	return t.try(ctx, conn, started, pgx.QueryExecModeExec)
}

func (t Take) try(ctx context.Context, q RowQuerier, started time.Time, options ...any) (bool, error) {
	if err := t.scanOnly(); err != nil {
		return false, err
	}
	a := newAttempt(t)
	a.pollStarted = started
	err := q.QueryRow(a.context(ctx), t.statement.sql, withOptions(options, t.args)...).Scan(&a.granted)
	a.untraced(err)
	return a.granted, err
}

func withOptions(options, args []any) []any {
	if len(options) == 0 {
		return args
	}
	return append(options, args...)
}

// Query returns the owner statement's rows. Consume or close them as with pgx.Query. For a try,
// the returned locked_key column tells the tracker which keys were granted. A take that waits goes
// out as Exec sends it: its rows read the answer of the statement after it, and free the batch's
// connection, once they end (Next, Close or a Scan or Values failure).
func (t Take) Query(ctx context.Context, q Querier) (pgx.Rows, error) {
	if err := t.scanOnly(); err != nil {
		return nil, err
	}
	if t.waits() {
		item, results := t.sendWaiting(ctx, q)
		return item.query(results, true)
	}
	a := newAttempt(t)
	rows, err := q.Query(a.context(ctx), t.statement.sql, t.args...)
	if err != nil {
		a.untraced(err)
		return rows, err
	}
	return a.rows(rows), nil
}

// Unlock is the inverse of a session take. Run it before returning the connection to the pool.
// If the unlock fails, close the connection instead and call ReportClosed after closing it.
type Unlock struct {
	row  *Row
	key  string
	mode Mode
	args []any
}

func (t Take) unlocks() bool {
	return t.statement.Scope == Session && t.row.unlockSQL != "" && (t.holdMode() == Shared) == t.row.sharedUnlock
}

// Unlock answers the unlock of a session take: its row's unlock statement, where that statement
// frees a hold of the take's kind. An exclusive unlock frees no shared hold, so a shared take whose
// row unlocks exclusively has none, and its hold ends at the close of its connection.
func (t Take) Unlock() Unlock {
	if !t.unlocks() {
		panic("advisorystore: no session unlock for " + t.row.Name)
	}
	return Unlock{row: t.row, key: t.key, mode: t.holdMode(), args: t.args}
}

func (u Unlock) SQL() (string, []any) { return u.row.unlockSQL, u.args }

// Try executes the existing unlock statement, returns its boolean and stops the hold timer only
// on a true answer. The connection remains owned by the caller.
func (u Unlock) Try(ctx context.Context, q RowQuerier) (bool, error) { return u.try(ctx, q) }

// TryInExecMode is Try sent on conn with pgx.QueryExecModeExec, for a connection its caller closes
// or resets next, where a cached statement would be prepared for one use.
func (u Unlock) TryInExecMode(ctx context.Context, conn *pgx.Conn) (bool, error) {
	return u.try(ctx, conn, pgx.QueryExecModeExec)
}

func (u Unlock) try(ctx context.Context, q RowQuerier, options ...any) (bool, error) {
	var freed bool
	sql, args := u.SQL()
	ctx = context.WithValue(ctx, unlockKey{}, unlockResult{unlock: u, freed: &freed})
	err := q.QueryRow(ctx, sql, withOptions(options, args)...).Scan(&freed)
	return freed, err
}

type unlockKey struct{}
type unlockResult struct {
	unlock Unlock
	freed  *bool
}

type takeRows struct {
	pgx.Rows
	a    *attempt
	dest []any
}

func (r *takeRows) timed() bool { return r.a.sent != nil }

func (r *takeRows) Next() bool {
	if !r.Rows.Next() {
		r.a.untraced(r.Err())
		return false
	}
	a, values, column := r.a, r.Rows.RawValues(), 0
	timed := r.timed()
	if timed {
		column = 1
	}
	tried := a.traced && a.take.statement.Mode == Tried && !a.take.heldAsStatement
	scalar := tried && a.take.keys == nil
	ranks := tried && a.take.firstRefused
	if timed || scalar || ranks {
		if cap(r.dest) < len(values) {
			r.dest = make([]any, len(values))
		} else {
			r.dest = r.dest[:len(values)]
			clear(r.dest)
		}
		if timed {
			r.dest[0] = &a.serverGrant
		}
		if scalar {
			r.dest[column] = &a.granted
		}
		if ranks {
			r.dest[len(r.dest)-1] = &a.rankGrants
		}
		if err := r.Rows.Scan(r.dest...); err != nil {
			a.untraced(err)
			return false
		}
	}
	if tried {
		a.take.owners.note(values[column])
	}
	if ranks {
		a.refused = true
	}
	if tried && a.take.answersGrants {
		a.take.keys = append(a.take.keys, string(values[column]))
	}
	return true
}

// Scan scans the statement's own columns into dest. The statement's own Scan runs a single
// pgx.RowScanner on these rows, so the clock stays hidden from it and its failure ends the rows
// as pgx's does: Err keeps the error and the rows close.
func (r *takeRows) Scan(dest ...any) error {
	err := r.scan(dest)
	if err != nil {
		r.a.untraced(err)
	}
	return err
}

func (r *takeRows) scan(dest []any) error {
	if len(dest) == 1 {
		if scanner, ok := dest[0].(pgx.RowScanner); ok {
			return r.Rows.Scan(takeRowScanner{r, scanner})
		}
	}
	switch {
	case r.timed():
		r.dest = append(append(r.dest[:0], nil), dest...)
	case r.a.take.firstRefused:
		r.dest = append(append(r.dest[:0], dest...), nil)
	default:
		return r.Rows.Scan(dest...)
	}
	return r.Rows.Scan(r.dest...)
}

type takeRowScanner struct {
	rows    pgx.Rows
	scanner pgx.RowScanner
}

func (s takeRowScanner) ScanRow(pgx.Rows) error { return s.scanner.ScanRow(s.rows) }

func (r *takeRows) Values() ([]any, error) {
	values, err := r.Rows.Values()
	if err != nil {
		r.a.untraced(err)
	}
	return ownColumns(r, values), err
}

func (r *takeRows) RawValues() [][]byte { return ownColumns(r, r.Rows.RawValues()) }

func (r *takeRows) FieldDescriptions() []pgconn.FieldDescription {
	return ownColumns(r, r.Rows.FieldDescriptions())
}

func ownColumns[T any](r *takeRows, s []T) []T {
	switch {
	case len(s) == 0:
	case r.timed():
		return s[1:]
	case r.a.take.firstRefused:
		return s[:len(s)-1]
	}
	return s
}

// Close reads the rows left, as Next does, and closes them; the Next that answers false ends the
// attempt where no tracer does (attempt.untraced).
func (r *takeRows) Close() {
	for r.Next() {
	}
	r.Rows.Close()
}
