package delivery

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// commit_pull_reads.go bounds when a writer may apply a commit's read-through answer, and tells a
// read refused that bound what holds the commit. Its caller is the results read
// (api/results_comparison.go, comparisonReader.readThroughHead). A writer claims the commit before
// applying an answer and ends its claim with one terminal call. A read-only caller takes no claim
// and only reads the writers' holds (Held, Refuses, CompletedSince, FailedBy), since it stores
// nothing after its request.
// Speculative fetches can run before a claim, so this cache does not bound their total cost.
//
// The claims live in one process's memory (CommitPullReads). What a writer's Complete and Settle
// hold, its read also records for every process on the database (RecordCommitPullAnswered, the
// table commit_pull_reads), and a results read where Dispatch holds a GitHub App reads those
// records of its before_merge result commits before it reads any heads (AnsweredCommitPulls, api's
// comparisonReader.learn): Dispatch runs several processes behind one load balancer, and a
// caller's asks land on any of them, so an answer one process stored holds the others off GitHub
// too. Only a record that holds the marker this build writes counts (answered_whole_at): no credit
// this build stores rests on a commit list GitHub cut (CommitHistories says why), while a record
// the release before wrote, which holds no marker, may rest on one, so it holds no read off
// GitHub. Only a read that recorded answers drops, once and after its last record, the records
// whose hold has ended (SweepCommitPullReads).

// CommitPullReadStaleAfter is how long one commit's read-through stands before another may be
// claimed for that commit. Each read costs one GET /repos/{owner}/{repo}/commits/{sha}/pulls for
// each page GitHub lists, at most commitPullPages, and the whole history of each pull request
// GitHub names whose head is in the pull request's own repository and whose links, cited GitHub
// issue, branch and body `Dispatch:` trailer name no issue Dispatch holds, whatever its title or
// body mentions (attributeHead, fetchCommitMessagesWithToken): a page of its commit list per 100
// commits, which GitHub cuts at 250; from 250 listed commits on, a read of the pull request; and
// past 250, the pages of its comparison, 250 commits a page where GitHub serves 250. The process's
// memo of whole histories (CommitHistories) or the stored row of a whole read at its head and base
// branch (storedHistoryKeys) can stand in for the history. Each page is asked up to
// githubPageAttempts times (readGitHubPage). The
// Verification tab refetches an issue's results on every result.recorded, so without a bound
// every refetch would spend those calls again for every result at a commit heading no pull
// request Dispatch knows — for ever, since nothing about such a commit is stored. Five minutes
// is the span every other answer about a commit is believed for (BranchCommitStaleAfter) and
// the longest the reconcile waits between two passes (ReconcileInterval), so a pull request
// opened at a recorded commit is read as that result's basis within it.
const CommitPullReadStaleAfter = 5 * time.Minute

// CommitPullSettledFor is how long the answer "GitHub names a pull request for this commit whose
// head is another commit" holds later read-throughs (Settle). The hour avoids retrying that
// settled answer every CommitPullReadStaleAfter, while allowing a later pull request opened
// at the recorded commit to become a basis on a subsequent read. An unlimited settle would
// leave that result at other_commit indefinitely, across process restarts too.
const CommitPullSettledFor = time.Hour

// CommitPullHold is what holds one repository-and-commit pair at a moment (CommitPullReads.Held):
// nothing, a claim whose holder has not ended it, one whose holder stored GitHub's answer, or one
// its holder failed. A read refused a claim reads it to choose what it answers the commit with
// (api/results_comparison.go, comparisonReader.readThroughHead).
type CommitPullHold int

const (
	// CommitPullUnheld is no hold: nothing is held for the pair, or the span of what was held
	// has passed. Claim grants a claim of it.
	CommitPullUnheld CommitPullHold = iota
	// CommitPullInFlight is a granted claim its holder has not ended: the holder is asking
	// GitHub, or storing what GitHub answered. A read refused by it answers the commit for its
	// own request, since what the holder is finding is not stored yet.
	CommitPullInFlight
	// CommitPullCompleted is a claim whose holder stored GitHub's answer (Complete), or a settle
	// (Settle). A read refused by it reads the stored rows, which hold that answer.
	CommitPullCompleted
	// CommitPullFailed is a claim its holder failed (Fail), where its read failed the commit's
	// discovery. A read refused by it answers the commit's discovery failed and asks GitHub
	// nothing.
	CommitPullFailed
)

// String names the hold for a test's failure message.
func (h CommitPullHold) String() string {
	switch h {
	case CommitPullInFlight:
		return "in flight"
	case CommitPullCompleted:
		return "completed"
	case CommitPullFailed:
		return "failed"
	default:
		return "unheld"
	}
}

// CommitPullReads holds, for each repository-and-commit pair, what holds it and until when.
// Claim grants one writer permission to ask GitHub and apply the answer, and later claims are
// refused until the span ends. The holder ends its claim with one terminal call: Complete or
// Settle once GitHub's answer is stored, Fail where its read failed the commit's discovery, and
// Release where it leaves no hold, which drops the entry so the next read is granted at once;
// which one a results read makes is api's storeClaimed's rule. Held and Refuses let speculative
// planners and read-only callers observe the hold without changing it. Reads that plan before any
// claim can each fetch the same pair from GitHub (api/results_comparison.go,
// comparisonReader.prefetchCommitPulls).
// Its zero value is an empty cache. The server shares one across requests (api.server.commitPulls).
//
// Only the read-time read-through records here, and the one a recorded result makes
// (api/results.go's readThroughPullRequests) must not: a result recorded while no pull request
// carries its commit would leave a fresh read behind, and the read a moment after the pull
// request opened would be refused a read-through of its own and answer `other_commit` — which
// is the whole of what dispatch://INFRA-1240 repairs.
//
// One decision, one lock: Claim tests the hold and records the claim together, so no caller can
// hold the two apart and two reads that ask at once cannot both be granted. One entry per
// repository-and-commit pair carries the hold and its span: Claim records CommitPullReadStaleAfter
// past the read it grants, Complete and Fail keep that span, and Settle records
// CommitPullSettledFor past GitHub's answer that the pull request's head is elsewhere, which is the
// longer answer and the one that overwrites the claim that bought it. A claim whose holder never
// makes its terminal call, a process that stopped mid-read among them, lapses at its span as any
// other entry does.
//
// Each completion is counted (Completions), Complete's and Settle's alike, and the entry it
// completes carries its count, so a results read that took the count before it read any bases
// tells a store that finished after it began, which those bases may lack, from one they hold
// already (CompletedSince).
//
// What bounds the map is that one span. A granted claim drops every entry whose span has passed
// once the map has passed commitPullReadSweepAt, so nothing is kept for ever and a process that
// reads the results of many issues for weeks holds one entry per commit its last hour asked
// about. That sweep walks the whole map under the lock, and it runs only on a claim that is
// granting a GitHub call, so what waits for it is already waiting for a round trip.
type CommitPullReads struct {
	mu          sync.Mutex
	holds       map[commitPullKey]commitPullEntry
	completions uint64
}

// commitPullEntry is what holds one pair (hold), the moment the claim that holds it was granted
// (claimed), which names the holder whose terminal call may end it, the moment it stops refusing
// claims (until), for a completed hold, the count of the completion that made it (ended), and, for
// a failed hold, the id of the read that failed it (by) and why (cause), which FailedBy answers.
type commitPullEntry struct {
	hold      CommitPullHold
	claimed   time.Time
	until     time.Time
	ended     uint64
	by, cause string
}

// commitPullReadSweepAt is the size the map is swept from. An entry whose span has passed
// refuses nothing and is overwritten by the next claim for its pair, so it is dead weight; below
// this size the weight is not worth a walk, and above it a process that reads the results of
// many issues for weeks would otherwise hold one entry per commit it ever asked about.
const commitPullReadSweepAt = 1024

// commitPullKey is the pair one read-through is spent on: a repository, under the name its
// caller resolved, and a commit.
type commitPullKey struct {
	repo string
	sha  string
}

// Claim reports whether sha's pull requests in repoFull may be read through at now — nothing holds
// the pair, or the span of what held it has passed — and records a claim in flight,
// CommitPullReadStaleAfter long, when it answers yes, under the one lock that read the hold. The
// holder passes now to its terminal call (Complete, Settle, Fail, Release).
//
// The failed mark (Fail) is what holds a pair whose read failed off GitHub, for the span of the
// claim that asked, so a later read inside it answers the discovery failed without asking again.
// One read of one issue's results asks about a
// commit once whatever this answers (api/results_comparison.go, comparisonReader's own memo).
func (c *CommitPullReads) Claim(repoFull, sha string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := commitPullKey{repo: repoFull, sha: sha}
	if c.heldLocked(key, now) != CommitPullUnheld {
		return false
	}
	if c.holds == nil {
		c.holds = map[commitPullKey]commitPullEntry{}
	} else if len(c.holds) >= commitPullReadSweepAt {
		for swept, entry := range c.holds {
			if !now.Before(entry.until) {
				delete(c.holds, swept)
			}
		}
	}
	c.holds[key] = commitPullEntry{hold: CommitPullInFlight, claimed: now, until: now.Add(CommitPullReadStaleAfter)}
	return true
}

// Held is what holds sha's pull requests in repoFull at now, CommitPullUnheld where Claim would
// grant a claim, read under the lock Claim reads the hold under, and records nothing: no claim,
// and no sweep. A writer's results read asks it once Claim has refused it, and a read-only
// caller's read asks it where a writer's read claims (api/results_comparison.go,
// comparisonReader.readThroughHead), so each answers the commit by what refused it and leaves
// every later read's claim as it found it.
func (c *CommitPullReads) Held(repoFull, sha string, now time.Time) CommitPullHold {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.heldLocked(commitPullKey{repo: repoFull, sha: sha}, now)
}

// Refuses reports whether Claim would refuse sha's pull requests in repoFull at now: whether
// anything holds the pair (Held). The speculative reads of a results read ask it, and fetch
// nothing for a pair a claim, a failed mark or a settle holds.
func (c *CommitPullReads) Refuses(repoFull, sha string, now time.Time) bool {
	return c.Held(repoFull, sha, now) != CommitPullUnheld
}

// heldLocked is what holds key at now, the one test Claim, Held, Refuses, CompletedSince and
// FailedBy read the hold by: the entry's hold while its span has not passed, and CommitPullUnheld
// after.
func (c *CommitPullReads) heldLocked(key commitPullKey, now time.Time) CommitPullHold {
	entry, found := c.holds[key]
	if !found || !now.Before(entry.until) {
		return CommitPullUnheld
	}
	return entry.hold
}

// FailedBy is the read whose failed claim holds sha's pull requests in repoFull at now (Fail): its
// id, the moment its claim was granted and its error, which a read refused by the failed mark
// names as the read its failed discovery rests on (api/results_comparison.go, discover); false
// where no failed mark holds the pair.
func (c *CommitPullReads) FailedBy(repoFull, sha string, now time.Time) (EarlierRead, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := commitPullKey{repo: repoFull, sha: sha}
	if c.heldLocked(key, now) != CommitPullFailed {
		return EarlierRead{}, false
	}
	entry := c.holds[key]
	return EarlierRead{By: entry.by, At: entry.claimed, Cause: entry.cause}, true
}

// Completions is how many entries have become completed so far, by Complete or Settle. A results
// read takes it before it reads any bases (api/results_comparison.go, newComparisonReader), as the
// mark CompletedSince tells a later completion by.
func (c *CommitPullReads) Completions() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.completions
}

// CompletedSince reports whether sha's pull requests in repoFull are held completed at now by a
// completion counted after mark (Completions): another read stored GitHub's answer for the pair,
// or settled it, after the read that took mark began, so that read's bases and its first read of
// the stored heads may lack what it stored. A completion counted at or before mark came after its
// store, and before that read took any bases, so both hold the store already.
func (c *CommitPullReads) CompletedSince(repoFull, sha string, now time.Time, mark uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := commitPullKey{repo: repoFull, sha: sha}
	return c.heldLocked(key, now) == CommitPullCompleted && c.holds[key].ended > mark
}

// Complete ends the claim on sha's pull requests in repoFull granted at claimed: its holder stored
// GitHub's answer, so a read inside the claim's span reads the stored rows. The span stays the
// claim's. It reports whether this holder completed it and when that completed hold ends.
func (c *CommitPullReads) Complete(repoFull, sha string, claimed time.Time) (time.Time, bool) {
	return c.end(repoFull, sha, claimed, CommitPullCompleted, EarlierRead{})
}

// Fail ends the claim on sha's pull requests in repoFull granted at claimed where its holder's read
// failed the commit's discovery, so a read inside the claim's span answers the commit's discovery
// failed and asks GitHub nothing, and names the holder's read: by, the id it carried (ReadIDOf),
// and cause, why its discovery failed (FailedBy). Which failures fail a claim, and which release it
// instead, is api's storeClaimed's rule. The span stays the claim's, and the sweep drops the mark
// after it as it drops any other.
func (c *CommitPullReads) Fail(repoFull, sha string, claimed time.Time, by string, cause error) {
	c.end(repoFull, sha, claimed, CommitPullFailed, EarlierRead{By: by, Cause: causeText(cause)})
}

// Release drops the claim on sha's pull requests in repoFull granted at claimed and leaves no
// claim, failed mark or settle, so the next read is granted at once. A results read releases where
// how its read ended is no answer to hold the pair by (api's storeClaimed): its request ended, its
// store failed and nothing failed its discovery, or every cause of its discovery is the end of its
// own GitHub deadline (WithGitHubDeadline).
func (c *CommitPullReads) Release(repoFull, sha string, claimed time.Time) {
	c.end(repoFull, sha, claimed, CommitPullUnheld, EarlierRead{})
}

// end makes hold what holds the pair where the claim granted at claimed still holds it in flight,
// counting the completion where hold is CommitPullCompleted, keeping failed's read where hold is
// CommitPullFailed, and dropping the entry where hold is CommitPullUnheld. A claim that lapsed and
// was granted again is another holder's, whose entry another moment names, so a late terminal call
// of the first holder leaves it as it is. It reports whether it ended this holder's claim and,
// unless it released it, when the resulting hold ends.
func (c *CommitPullReads) end(repoFull, sha string, claimed time.Time, hold CommitPullHold, failed EarlierRead) (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := commitPullKey{repo: repoFull, sha: sha}
	entry, found := c.holds[key]
	if !found || entry.hold != CommitPullInFlight || !entry.claimed.Equal(claimed) {
		return time.Time{}, false
	}
	if hold == CommitPullUnheld {
		delete(c.holds, key)
		return time.Time{}, true
	}
	switch hold {
	case CommitPullCompleted:
		c.completions++
		entry.ended = c.completions
	case CommitPullFailed:
		entry.by, entry.cause = failed.By, failed.Cause
	}
	entry.hold = hold
	c.holds[key] = entry
	return entry.until, true
}

// Settle holds the asking about one repository and commit off for CommitPullSettledFor, as a
// completed hold: GitHub has been read for the pair and named a pull request whose head is
// another commit, so this commit is behind that pull request and nothing a read within that span
// can learn about it repairs a result there (api/results_comparison.go,
// comparisonReader.readThroughHead). Without it the pair would be claimed again every
// CommitPullReadStaleAfter for as long as the result is read, since nothing is stored at a commit
// no pull request heads. The holder of a claim settles it in place of Complete, with the moment
// its claim was granted. A retained entry may be settled only while that same claim is in flight:
// a late terminal call leaves a newer holder's claim or finished hold as it is, and a finished
// claim is counted once. Where nothing holds the pair, Settle records all the same. It reports
// whether it settled this holder's claim and when that completed hold ends.
//
// It carries a moment because the answer does go stale: GitHub has answered about this commit
// for now, and a pull request opened later can have its head at it, so the answer is believed
// for a span and then asked again. The moment is recorded in the same map a claim records in,
// which is what makes the settling a longer bound of the same kind rather than a second rule:
// the sweep drops it once it has passed, as it drops every other entry no claim can be refused
// by.
func (c *CommitPullReads) Settle(repoFull, sha string, now time.Time) (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := commitPullKey{repo: repoFull, sha: sha}
	if entry, found := c.holds[key]; found && (entry.hold != CommitPullInFlight || !entry.claimed.Equal(now)) {
		return time.Time{}, false
	}
	if c.holds == nil {
		c.holds = map[commitPullKey]commitPullEntry{}
	}
	c.completions++
	until := now.Add(CommitPullSettledFor)
	c.holds[key] = commitPullEntry{hold: CommitPullCompleted, claimed: now, until: until, ended: c.completions}
	return until, true
}

// RecordCommitPullAnswered records, for every process on the database, that a writer stored
// GitHub's answer about sha's pull requests in repoFull and that the answer holds every read of
// the pair off GitHub before notBefore: the commit_pull_reads row of the pair, answered. It is what
// a writer's Complete or Settle holds in its own process, with the same moment (the claim's span,
// or CommitPullSettledFor past the claim), and the writer records it once its store has returned,
// so a read that finds the row finds the stored rows too. A row already holding the pair keeps the
// later of its moment and notBefore, as a settle outlasts a claim's span in the process's own map.
// It writes the answer's marker (answered_whole_at), a moment past the row's own: no credit this
// build stores rests on a commit list GitHub cut (CommitHistories). The trigger
// commit_pull_reads_whole_answer takes the marker away on any update that leaves it as it was,
// such as the release before's record of an answer, which may rest on cut lists. It writes the
// pair's row alone; a read that recorded answers drops the rows whose moment has passed once,
// after its records (SweepCommitPullReads).
func RecordCommitPullAnswered(ctx context.Context, pool *store.Pool, repoFull, sha string, notBefore time.Time) error {
	if _, err := pool.Exec(ctx, `
		insert into commit_pull_reads (repo, sha, not_before, answered, answered_whole_at) values ($1, $2, $3, true, clock_timestamp())
		on conflict (repo, sha) do update
			set not_before = greatest(commit_pull_reads.not_before, excluded.not_before), answered = true,
				answered_whole_at = greatest(clock_timestamp(), commit_pull_reads.answered_whole_at + interval '1 microsecond')
	`, repoFull, sha, notBefore); err != nil {
		return fmt.Errorf("record the answered read of %s at %s: %w", repoFull, sha, err)
	}
	return nil
}

// SweepCommitPullReads drops every commit_pull_reads row whose moment had passed at now, which
// refuses nothing, so after it the table holds only the rows whose hold still stands; a row that
// expires later stays until the next read that records an answer sweeps. A results read that
// recorded answers (RecordCommitPullAnswered) runs it once, after its records have committed, so a
// lock another transaction holds on an expired row keeps no record of the read from view.
func SweepCommitPullReads(ctx context.Context, pool *store.Pool, now time.Time) error {
	if _, err := pool.Exec(ctx, `delete from commit_pull_reads where not_before <= $1`, now); err != nil {
		return fmt.Errorf("sweep the expired answered reads: %w", err)
	}
	return nil
}

// AnsweredCommitPulls is each pair, at one of shas, whose commit_pull_reads row holds a stored
// answer of GitHub's that this build recorded (answered_whole_at) and that still stands at now
// (RecordCommitPullAnswered), by its repository lowercased and its commit: GitHub compares a
// repository's name without case, and a process records the pair under the spelling its own read
// resolved. A results read reads it before it reads any heads (api's comparisonReader.learn), so
// every store such a row stands for is in the heads it reads after. An answer the release before
// recorded counts for nothing: it may rest on a commit list GitHub cut at 250, so its settle holds
// no read off GitHub.
func AnsweredCommitPulls(ctx context.Context, q store.Queryer, shas []string, now time.Time) (map[[2]string]bool, error) {
	rows, err := q.Query(ctx, `
		select repo, sha from commit_pull_reads
		where answered and answered_whole_at is not null and not_before > $1 and sha = any($2)
	`, now, shas)
	answered := map[[2]string]bool{}
	var repo, sha string
	if err == nil {
		_, err = pgx.ForEachRow(rows, []any{&repo, &sha}, func() error {
			answered[[2]string{strings.ToLower(repo), sha}] = true
			return nil
		})
	}
	if err != nil {
		return nil, fmt.Errorf("read the answered reads of %d commits: %w", len(shas), err)
	}
	return answered, nil
}
