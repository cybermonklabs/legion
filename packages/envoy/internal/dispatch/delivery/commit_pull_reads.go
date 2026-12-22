package delivery

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// commit_pull_reads.go bounds when a writer may apply a commit's read-through answer, and tells a
// read refused that bound what holds the commit.
// Speculative fetches can run before a claim, so this cache does not bound their total cost.
//
// The claims live in one process's memory (CommitPullReads). RecordCommitPullAnswered records an
// answer for every process on the database, in the table commit_pull_reads, which
// AnsweredCommitPulls reads: Dispatch runs several processes behind one load balancer, and a
// caller's asks land on any of them. Only a record that holds the marker this build writes
// (answered_whole_at) is an answer; one an earlier release wrote holds none.

// CommitPullReadStaleAfter is how long one commit's read-through stands before another may be
// claimed for that commit. The Verification tab refetches an issue's results on every
// result.recorded, so without a bound every refetch would ask GitHub again about every result at
// a commit heading no pull request Dispatch knows.
const CommitPullReadStaleAfter = 5 * time.Minute

// CommitPullSettledFor is how long the answer "GitHub names a pull request for this commit whose
// head is another commit" holds later read-throughs (Settle) where Dispatch may hear of no event
// that moves it: a deployment where no GitHub pull_request delivery arrived lately
// (PullRequestEventsArrive), a fork, whose parent's pull requests can take a head at the commit,
// a repository read under a former name, and an answer naming a pull request of another
// repository (api/results_comparison.go, comparisonReader.holdsUntilHeadMoves). The hour avoids
// retrying that answer every CommitPullReadStaleAfter, while a pull request opened at the
// recorded commit, which no event tells Dispatch of there, becomes a basis on a later read.
const CommitPullSettledFor = time.Hour

// CommitPullHeldMost is the longest a held answer stands (CommitPullHeldUntil), and the window in
// which a pull_request delivery counts as evidence that GitHub's events arrive
// (PullRequestEventsArrive).
const CommitPullHeldMost = 24 * time.Hour

// commitPullHeldSpread is how many seconds the ends of answers held together spread over: the
// second half of CommitPullHeldMost.
const commitPullHeldSpread = uint32(CommitPullHeldMost / 2 / time.Second)

// CommitPullHeldUntil is the moment a held answer about sha, claimed at claimed, ends:
// claimed + CommitPullHeldMost/2 + (h mod 43200) seconds, h the FNV-1a 32 hash of sha and 43200
// the seconds in twelve hours. So answers recorded together, as a deploy's first reads record
// thousands, end spread over twelve hours in whole seconds rather than in one hour, and every
// process computes the same moment from the commit alone.
func CommitPullHeldUntil(sha string, claimed time.Time) time.Time {
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(sha))
	return claimed.Add(CommitPullHeldMost/2 + time.Duration(hash.Sum32()%commitPullHeldSpread)*time.Second)
}

// CommitPullHold is what holds one repository-and-commit pair at a moment (CommitPullReads.Held):
// nothing, a claim whose holder has not ended it, one whose holder stored GitHub's answer, or one
// its holder failed.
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
	// discovery.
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
// Settle, which hold the pair completed, Fail, which holds it failed, or Release, which drops the
// entry so the next claim is granted at once. Held and Refuses let speculative planners and
// read-only callers observe the hold without changing it.
// Reads that plan before any claim can each fetch the same pair from GitHub
// (api/results_comparison.go, comparisonReader.prefetchCommitPulls).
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
// The failed mark (Fail) holds the pair for the span of the claim that asked, so Claim refuses a
// later read inside it.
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
// id, the moment its claim was granted and its error; false where no failed mark holds the pair.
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

// Fail ends the claim on sha's pull requests in repoFull granted at claimed, where that claim still
// holds the pair in flight (end), with a failed mark: Held answers CommitPullFailed for the pair,
// and FailedBy names the holder's read, by, the id it carried (ReadIDOf), and cause, why its
// discovery failed. The span stays the claim's, and the sweep drops the mark after it as it drops
// any other.
func (c *CommitPullReads) Fail(repoFull, sha string, claimed time.Time, by string, cause error) {
	c.end(repoFull, sha, claimed, CommitPullFailed, EarlierRead{By: by, Cause: causeText(cause)})
}

// Release drops the claim on sha's pull requests in repoFull granted at claimed, where that claim
// still holds the pair in flight (end), so the next claim is granted at once.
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
// the pair off GitHub before notBefore: the commit_pull_reads row of the pair, answered, with the
// answer's marker (answered_whole_at), a moment past the row's own. A row that holds the marker
// keeps the later of its moment and notBefore, as a settle outlasts a claim's span in the
// process's own map; a row an earlier release recorded, which holds none, takes notBefore.
//
// renamed is whether the writer's own read of the repository found GitHub naming it otherwise
// than repoFull. Such a writer records no held answer (a renamed repository keeps the short
// spans), so a held answer the row stands for (one standing more than CommitPullSettledFor past
// now) was recorded before the rename, and its end is no longer what holds the pair: the writer's
// record replaces it, and every process shares the short record, as for any renamed repository.
// The later moment is kept only between records made under one name.
//
// The trigger commit_pull_reads_whole_answer takes the marker away on any update that leaves it as
// it was, such as an earlier release's record of an answer. It writes the pair's row alone.
func RecordCommitPullAnswered(ctx context.Context, pool *store.Pool, repoFull, sha string, notBefore, now time.Time, renamed bool) error {
	if _, err := pool.Exec(ctx, `
		insert into commit_pull_reads (repo, sha, not_before, answered, answered_whole_at) values ($1, $2, $3, true, clock_timestamp())
		on conflict (repo, sha) do update
			set not_before = case
				when commit_pull_reads.answered_whole_at is null then excluded.not_before
				when $4 and commit_pull_reads.not_before > $5 then excluded.not_before
				else greatest(commit_pull_reads.not_before, excluded.not_before)
			end, answered = true,
			answered_whole_at = greatest(clock_timestamp(), commit_pull_reads.answered_whole_at + interval '1 microsecond')
	`, repoFull, sha, notBefore, renamed, now.Add(CommitPullSettledFor)); err != nil {
		return fmt.Errorf("record the answered read of %s at %s: %w", repoFull, sha, err)
	}
	return nil
}

// SweepCommitPullReads drops every commit_pull_reads row whose moment had passed at now and that
// no other transaction holds, which refuses nothing. It passes over a row another transaction holds
// rather than wait for it: a head write deleting the rows of its commit (endCommitPullReads) holds
// them, and a sweep that waited for one head write while holding another pair's row could cross a
// second head write deleting that pair's rows under two spellings of its repository.
func SweepCommitPullReads(ctx context.Context, pool *store.Pool, now time.Time) error {
	if _, err := pool.Exec(ctx, `
		delete from commit_pull_reads where (repo, sha) in (
			select repo, sha from commit_pull_reads where not_before <= $1 and results_recorded_at is null for update skip locked
		)
	`, now); err != nil {
		return fmt.Errorf("sweep the expired answered reads: %w", err)
	}
	return nil
}

// endCommitPullReads deletes, in the head write's transaction tx, every commit_pull_reads row of
// sha in repoFull, the repository compared without case: every hold of a commit a head is now
// written at, a held answer, a settle, a claim's record and an answer at the head alike. A result
// at that commit can stand at a basis now, so the next read reads the stored heads and, where they
// do not answer, asks GitHub once.
//
// It reads first and deletes only where a row is there. Postgres gives a transaction its id at the
// first row it changes or locks, so a delete that matches no row takes none, but the xid rig takes
// a delete it cannot place between two of its polls as the start of the window it measures
// (xidwindowtest.XidShape), and most head writes are at a commit no hold names. On the intake's path
// the delivery's claim (claimEffect) gave the transaction its id already, so there the read and any
// delete run inside its window.
func endCommitPullReads(ctx context.Context, tx pgx.Tx, repoFull, sha string) error {
	var held bool
	if err := tx.QueryRow(ctx, `
		select exists (select 1 from commit_pull_reads where sha = $2 and lower(repo) = lower($1))
	`, repoFull, sha).Scan(&held); err != nil {
		return fmt.Errorf("read the holds of %s at %s: %w", repoFull, sha, err)
	}
	if !held {
		return nil
	}
	if _, err := tx.Exec(ctx, `delete from commit_pull_reads where sha = $2 and lower(repo) = lower($1)`, repoFull, sha); err != nil {
		return fmt.Errorf("end the holds of %s at %s: %w", repoFull, sha, err)
	}
	return nil
}

// AnsweredCommitPulls is each pair, at one of shas, whose commit_pull_reads row holds a stored
// answer of GitHub's that this build recorded (answered_whole_at) and that still stands at now
// (RecordCommitPullAnswered), by its repository lowercased and its commit, and whether that answer
// is a held one: GitHub compares a repository's name without case, and a process records the pair
// under the spelling its own read resolved, so two rows can hold one pair, and the earliest of
// their moments decides. An answer standing more than CommitPullSettledFor past now is held
// (CommitPullHeldUntil), since a claim's span and a settle end within it; a held answer in its
// last CommitPullSettledFor reads as a settle. A row with no marker, an earlier release's record,
// counts for nothing.
func AnsweredCommitPulls(ctx context.Context, q store.Queryer, shas []string, now time.Time) (map[[2]string]bool, error) {
	rows, err := q.Query(ctx, `
		select repo, sha, not_before from commit_pull_reads
		where answered and answered_whole_at is not null and not_before > $1 and sha = any($2)
	`, now, shas)
	earliest := map[[2]string]time.Time{}
	var repo, sha string
	var until time.Time
	if err == nil {
		_, err = pgx.ForEachRow(rows, []any{&repo, &sha, &until}, func() error {
			pair := [2]string{strings.ToLower(repo), sha}
			if first, found := earliest[pair]; !found || until.Before(first) {
				earliest[pair] = until
			}
			return nil
		})
	}
	if err != nil {
		return nil, fmt.Errorf("read the answered reads of %d commits: %w", len(shas), err)
	}
	answered := make(map[[2]string]bool, len(earliest))
	for pair, until := range earliest {
		answered[pair] = until.After(now.Add(CommitPullSettledFor))
	}
	return answered, nil
}

// beginResultsCommitPulls gives an attempt a database-issued fence before its fetch. Starting
// another attempt never clears the last failure, but only the current attempt may publish.
func beginResultsCommitPulls(ctx context.Context, pool *store.Pool, repo, sha string) (int64, error) {
	var attempt int64
	err := pool.QueryRow(ctx, `
		insert into results_commit_pull_outcomes (repo, sha) values (lower($1), $2)
		on conflict (repo, sha) do update set attempt = excluded.attempt
		returning attempt
	`, repo, sha).Scan(&attempt)
	if err != nil {
		return 0, fmt.Errorf("begin discovery of pull requests for %s at %s: %w", repo, sha, err)
	}
	return attempt, nil
}

func recordResultsCommitPullFailure(ctx context.Context, pool *store.Pool, repo, sha string, attempt int64, at time.Time, cause string) error {
	// The result is already committed. Give its failure a bounded write even if a
	// disconnect ended the request.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_, err := pool.Exec(ctx, `
		update results_commit_pull_outcomes set failed_by = $4, failed_at = $5, failure = $6
		where repo = lower($1) and sha = $2 and attempt = $3
	`, repo, sha, attempt, ReadIDOf(ctx), at, cause)
	if err != nil {
		return fmt.Errorf("store the discovery failure for %s at %s: %w", repo, sha, err)
	}
	return nil
}

// recordResultsCommitPulls clears the failure and marks coverage in the same statement,
// once this attempt stored a whole answer. A new head can invalidate coverage without
// touching a failure or the fence in results_commit_pull_outcomes.
func recordResultsCommitPulls(ctx context.Context, pool *store.Pool, repo, sha string, attempt int64, now time.Time) error {
	_, err := pool.Exec(ctx, `
		with current_attempt as (
			delete from results_commit_pull_outcomes
			where repo = lower($1) and sha = $2 and attempt = $3
			returning repo, sha
		)
		insert into commit_pull_reads (repo, sha, not_before, answered, answered_whole_at, results_recorded_at)
		select repo, sha, $4::timestamptz, true, clock_timestamp(), clock_timestamp() from current_attempt
		on conflict (repo, sha) do update set answered = true,
			answered_whole_at = greatest(clock_timestamp(), commit_pull_reads.answered_whole_at + interval '1 microsecond'),
			results_recorded_at = clock_timestamp()
	`, repo, sha, attempt, now)
	if err != nil {
		return fmt.Errorf("store whole pull request discovery for %s at %s: %w", repo, sha, err)
	}
	return nil
}

// discardResultsCommitPullAttempt removes an attempt that proved no whole answer
// and has no discovery failure to publish. A previous failure remains visible.
func discardResultsCommitPullAttempt(ctx context.Context, pool *store.Pool, repo, sha string, attempt int64) error {
	_, err := pool.Exec(ctx, `
		delete from results_commit_pull_outcomes
		where repo = lower($1) and sha = $2 and attempt = $3 and failure is null
	`, repo, sha, attempt)
	if err != nil {
		return fmt.Errorf("discard incomplete pull request discovery for %s at %s: %w", repo, sha, err)
	}
	return nil
}

const resultsCommitPullFailureSource = `from results_commit_pull_outcomes where failure is not null`

// ResultsCommitPullFailure returns the writer's failure for one repository and commit.
func ResultsCommitPullFailure(ctx context.Context, q store.Queryer, repo, sha string) (EarlierRead, bool, error) {
	var read EarlierRead
	err := q.QueryRow(ctx, `select failed_by, failed_at, failure `+resultsCommitPullFailureSource+` and repo = lower($1) and sha = $2`, repo, sha).
		Scan(&read.By, &read.At, &read.Cause)
	if errors.Is(err, pgx.ErrNoRows) {
		return EarlierRead{}, false, nil
	}
	if err != nil {
		return EarlierRead{}, false, fmt.Errorf("read the pull request discovery failure for %s at %s: %w", repo, sha, err)
	}
	return read, true, nil
}

// ResultsCommitPullFailures reads stored discovery failures in one query, keyed by
// lowercase repository and commit.
func ResultsCommitPullFailures(ctx context.Context, q store.Queryer, shas []string) (map[[2]string]EarlierRead, error) {
	if len(shas) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `select repo, sha, failed_by, failed_at, failure `+resultsCommitPullFailureSource+` and sha = any($1)`, shas)
	if err != nil {
		return nil, fmt.Errorf("read pull request discovery failures: %w", err)
	}
	failures := make(map[[2]string]EarlierRead)
	var key [2]string
	var read EarlierRead
	_, err = pgx.ForEachRow(rows, []any{&key[0], &key[1], &read.By, &read.At, &read.Cause}, func() error {
		failures[key] = read
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read pull request discovery failures: %w", err)
	}
	return failures, nil
}

// ResultsAnsweredCommitPulls reads the stored coverage for a results GET. An
// expired legacy hold alone is not evidence of a complete committed list.
func ResultsAnsweredCommitPulls(ctx context.Context, q store.Queryer, shas []string, now time.Time) (map[[2]string]struct{}, error) {
	rows, err := q.Query(ctx, `
		select lower(repo), sha from commit_pull_reads
		where answered and answered_whole_at is not null
			and (results_recorded_at is not null or not_before > $1) and sha = any($2)
	`, now, shas)
	proved := make(map[[2]string]struct{})
	if err == nil {
		var key [2]string
		_, err = pgx.ForEachRow(rows, []any{&key[0], &key[1]}, func() error {
			proved[key] = struct{}{}
			return nil
		})
	}
	return proved, err
}
