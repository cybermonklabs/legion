//go:build testhooks

package advisorystore

import (
	"strconv"
	"strings"
)

func LockMigration() Take { return take(&Migration, Tried, Session, "", MigrationKey) }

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

func linkReadIdentity(repo string, number int64) string {
	return strings.ToLower(repo) + "#" + strconv.FormatInt(number, 10)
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

// LockExternalIssueCreation serializes imports of the same external reference before their link reservation.
func LockExternalIssueCreation(reference string) Take {
	return take(&IssueCreateExternal, Exclusive, Transaction, reference, reference)
}

// TryRecipientsCatchUp tries the deployment's recipients catch-up cursor for one transaction.
func TryRecipientsCatchUp() Take {
	return take(&RecipientsCatchUp, Tried, Transaction, "")
}

// LockMeaningVectorIndexBuild tries the session key of the meaning vector index build.
func LockMeaningVectorIndexBuild() Take {
	return take(&MeaningVectorIndexBuild, Tried, Session, "", MeaningVectorsIndexLockKey)
}

// LockMeaningGraphBuilds takes the meaning graph builds' key shared for the session.
func LockMeaningGraphBuilds() Take {
	return take(&MeaningGraphBuilds, Shared, Session, "", MeaningGraphBuildsKey)
}

// LockGitHubSendAllowances takes the locks of the GitHub send shares keys in one statement, each
// key once and in the order of the keys' hashes, the same in every process.
func LockGitHubSendAllowances(keys []string) Take {
	return Take{row: &GitHubSendAllowances, statement: GitHubSendAllowances.Statements[0], args: []any{keys},
		keys: distinctKeys(append([]string{}, keys...))}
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
