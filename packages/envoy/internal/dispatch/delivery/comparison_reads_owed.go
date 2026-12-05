package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// comparison_reads_owed.go holds the GitHub reads the results read owes rather than makes. The
// results read answers what it knows of GitHub from stored rows alone: a repository's default
// branch (repository_default_branches), a commit's place on a branch (branch_commits, and
// branch_compare_refusals for a branch GitHub refused), whether a commit holds a merge
// (commit_holds), the pull requests of a commit (pull_request_heads, and commit_pull_reads for the
// last read of them) and a merged pull request (pull_request_heads). Where no row answers, or one
// answers past its span, the read owes one read of it (OweComparisonReads), keyed by what it reads,
// so any number of reads and issues that miss one answer owe one row. The delivery reconcile reads
// each owed row from GitHub once, under its lease, stores the answer where the results read reads
// it, and appends GitHubReadLandedEventType to each issue that owed it whose stored answer changed
// (Reconcile.readOwedComparisonReads). This file owns the spans those rows are believed for.

// OwedReadKind is what one owed read reads from GitHub.
type OwedReadKind string

const (
	// OwedCommitPulls reads the pull requests GitHub names for a commit (Repo, SHA).
	OwedCommitPulls OwedReadKind = "commit_pulls"
	// OwedDefaultBranch reads a repository's default branch (Repo).
	OwedDefaultBranch OwedReadKind = "default_branch"
	// OwedCommitOnBranch reads whether a branch carries a commit (Repo, Ref the branch, SHA).
	OwedCommitOnBranch OwedReadKind = "commit_on_branch"
	// OwedCommitHolds reads whether a commit's history holds a merge commit (Repo, Ref the merge
	// commit, SHA the commit).
	OwedCommitHolds OwedReadKind = "commit_holds"
	// OwedMergedPullRequest reads a merged pull request (Repo, Number).
	OwedMergedPullRequest OwedReadKind = "merged_pull_request"
)

// OwedRead is one read a results read owes, and the issue whose read owes it ("" for none). Repo
// is the repository's canonical name (refs.Renames.Canonical), which the row keeps in lower case,
// as branch_commits keeps its own. The fields outside Kind's key are not stored: a commit's pull
// requests are keyed by Repo and SHA, a default branch by Repo, a commit's place on a branch by
// Repo, Ref and SHA, a commit's hold of a merge by Repo, Ref and SHA, and a merged pull request by
// Repo and Number.
type OwedRead struct {
	Kind     OwedReadKind
	Repo     string
	Ref      string
	SHA      string
	Number   int
	IssueKey string
}

// owedReadKey is the key of one row of comparison_reads_owed.
type owedReadKey struct {
	kind   OwedReadKind
	repo   string
	ref    string
	sha    string
	number int
}

// key is the row o is owed in: Kind's key, with the repository in lower case.
func (o OwedRead) key() (owedReadKey, error) {
	key := owedReadKey{kind: o.Kind, repo: strings.ToLower(o.Repo)}
	switch o.Kind {
	case OwedCommitPulls:
		key.sha = o.SHA
	case OwedDefaultBranch:
	case OwedCommitOnBranch, OwedCommitHolds:
		key.ref, key.sha = o.Ref, o.SHA
	case OwedMergedPullRequest:
		key.number = o.Number
	default:
		return owedReadKey{}, fmt.Errorf("owe a GitHub read of kind %q: no such kind", o.Kind)
	}
	return key, nil
}

// owedReadIssueKeys is the most issue keys one owed row holds. Ten times today's results reads in
// one ReconcileInterval is about 520 reads, so no row reaches it; an issue past it gets no wake,
// and its next read reads the answer.
const owedReadIssueKeys = 1000

// OweComparisonReads owes each of owes in one statement: one row of comparison_reads_owed for each
// key, which holds each issue key once, at most owedReadIssueKeys of them. A key already owed keeps
// its owed_at and its reads, takes the issue keys it does not hold while it holds fewer than
// owedReadIssueKeys, and takes a new revision, so a row whose read was under way when it was owed
// again stays for the next pass. Owes of one key are folded here first, since one statement cannot
// write one row twice, and the rows are written in key order, so two owes of the same keys lock
// them in one order. An empty owes writes nothing.
func OweComparisonReads(ctx context.Context, db refs.Execer, owes []OwedRead) error {
	if len(owes) == 0 {
		return nil
	}
	type owedRow struct {
		Kind      OwedReadKind `json:"kind"`
		Repo      string       `json:"repo"`
		Ref       string       `json:"ref"`
		SHA       string       `json:"sha"`
		Number    int          `json:"number"`
		IssueKeys []string     `json:"issue_keys"`
	}
	rows := make([]owedRow, 0, len(owes))
	index := make(map[owedReadKey]int, len(owes))
	for _, owe := range owes {
		key, err := owe.key()
		if err != nil {
			return err
		}
		at, folded := index[key]
		if !folded {
			at = len(rows)
			index[key] = at
			rows = append(rows, owedRow{Kind: key.kind, Repo: key.repo, Ref: key.ref, SHA: key.sha, Number: key.number, IssueKeys: []string{}})
		}
		row := &rows[at]
		if owe.IssueKey != "" && len(row.IssueKeys) < owedReadIssueKeys && !slices.Contains(row.IssueKeys, owe.IssueKey) {
			row.IssueKeys = append(row.IssueKeys, owe.IssueKey)
		}
	}
	encoded, err := json.Marshal(rows)
	if err != nil {
		return fmt.Errorf("encode the owed GitHub reads: %w", err)
	}
	if _, err := db.Exec(ctx, `
		insert into comparison_reads_owed as owed (kind, repo, ref, sha, number, issue_keys)
		select o.kind, o.repo, o.ref, o.sha, o.number,
			array(select k.key from jsonb_array_elements_text(o.issue_keys) with ordinality as k(key, at) order by k.at)
		from jsonb_to_recordset($1::jsonb) as o(kind text, repo text, ref text, sha text, number integer, issue_keys jsonb)
		order by o.kind, o.repo, o.ref, o.sha, o.number
		on conflict (kind, repo, ref, sha, number) do update set
			issue_keys = owed.issue_keys || array(
				select added.key from unnest(excluded.issue_keys) with ordinality as added(key, at)
				where added.key <> all (owed.issue_keys)
				order by added.at
				limit greatest(0, $2::integer - cardinality(owed.issue_keys))),
			revision = nextval(pg_get_serial_sequence('comparison_reads_owed', 'revision'))
	`, string(encoded), owedReadIssueKeys); err != nil {
		return fmt.Errorf("owe %d GitHub reads: %w", len(rows), err)
	}
	return nil
}

// Freshness is how a stored answer about GitHub stands for the results read: missing, where no row
// answers; fresh, within its span; or stale, past it. A fresh answer answers and owes nothing; a
// stale one answers as it stands and owes one read; a missing one owes one read.
type Freshness int

const (
	// AnswerMissing is no stored answer.
	AnswerMissing Freshness = iota
	// AnswerFresh is a stored answer within its span: a yes of a branch or a hold, which stands
	// for good, or a no, a refusal or a default branch read within BranchCommitStaleAfter.
	AnswerFresh
	// AnswerStale is a stored answer past its span.
	AnswerStale
)

func (f Freshness) String() string {
	switch f {
	case AnswerFresh:
		return "fresh"
	case AnswerStale:
		return "stale"
	default:
		return "missing"
	}
}

// freshnessAt is how an answer read at readAt stands at now, for an answer believed for
// BranchCommitStaleAfter: a default branch, a branch's no and a refusal.
func freshnessAt(readAt, now time.Time) Freshness {
	if now.Sub(readAt) < BranchCommitStaleAfter {
		return AnswerFresh
	}
	return AnswerStale
}

// StoredDefaultBranch is what repository_default_branches holds of a repository: the default
// branch GitHub last named ("" where no read named one), whether the App could read the repository
// at that read, and how the row stands (AnswerMissing where none is stored).
type StoredDefaultBranch struct {
	Branch    string
	Readable  bool
	Freshness Freshness
}

// ReadStoredDefaultBranch is the stored default branch of repoFull at now.
func ReadStoredDefaultBranch(ctx context.Context, q refs.Queryer, repoFull string, now time.Time) (StoredDefaultBranch, error) {
	var stored StoredDefaultBranch
	var readAt time.Time
	err := q.QueryRow(ctx, `
		select branch, readable, read_at from repository_default_branches where repo = lower($1)
	`, repoFull).Scan(&stored.Branch, &stored.Readable, &readAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return StoredDefaultBranch{}, nil
	}
	if err != nil {
		return StoredDefaultBranch{}, fmt.Errorf("read the stored default branch of %s: %w", repoFull, err)
	}
	stored.Freshness = freshnessAt(readAt, now)
	return stored, nil
}

// ReadStoredCommitOnBranch is what Dispatch has stored about branch of repoFull carrying sha, and
// how it stands at now. A stored yes is BranchCarries, fresh for good; a stored no is
// BranchDoesNotCarry, fresh for BranchCommitStaleAfter; with no answer stored for the commit, a
// refusal of a compare read of the branch is BranchUnseen, fresh for BranchCommitStaleAfter;
// nothing stored is BranchUnknown, missing. The repository is compared in lower case, as both
// tables key it; the branch as it is, since a branch name is case-sensitive.
func ReadStoredCommitOnBranch(ctx context.Context, q refs.Queryer, repoFull, branch, sha string, now time.Time) (BranchAnswer, Freshness, error) {
	var onBranch *bool
	var checkedAt, refusedAt *time.Time
	if err := q.QueryRow(ctx, `
		select c.on_branch, c.checked_at, r.refused_at
		from (select lower($1) as repo) asked
		left join branch_commits c on c.repo = asked.repo and c.branch = $2 and c.sha = $3
		left join branch_compare_refusals r on r.repo = asked.repo and r.branch = $2
	`, repoFull, branch, sha).Scan(&onBranch, &checkedAt, &refusedAt); err != nil {
		return BranchUnknown, AnswerMissing, fmt.Errorf("read whether %s@%s is stored on %s: %w", repoFull, sha, branch, err)
	}
	switch {
	case onBranch != nil && *onBranch:
		return BranchCarries, AnswerFresh, nil
	case onBranch != nil:
		return BranchDoesNotCarry, freshnessAt(*checkedAt, now), nil
	case refusedAt != nil:
		return BranchUnseen, freshnessAt(*refusedAt, now), nil
	default:
		return BranchUnknown, AnswerMissing, nil
	}
}

// ReadStoredCommitHolds is what commit_holds holds of whether commit's history holds merge in
// repoFull: Holds or DoesNotHold, each fresh for good, since two commits never change, or
// HoldUnknown, missing.
func ReadStoredCommitHolds(ctx context.Context, q refs.Queryer, repoFull, commit, merge string) (HoldAnswer, Freshness, error) {
	holds, found, err := readCommitHold(ctx, q, repoFull, commit, merge)
	if err != nil || !found {
		return HoldUnknown, AnswerMissing, err
	}
	return holdAnswerOf(holds), AnswerFresh, nil
}

// CommitPullsReadStands reports whether a read of the pull requests of sha in repoFull that
// GitHub answered stands at now (commit_pull_reads): its not_before, CommitPullReadStaleAfter or
// CommitPullSettledFor past the read (readOwedCommitPulls), is after now.
func CommitPullsReadStands(ctx context.Context, q refs.Queryer, repoFull, sha string, now time.Time) (bool, error) {
	var stands bool
	if err := q.QueryRow(ctx, `
		select exists (
			select 1 from commit_pull_reads where repo = lower($1) and sha = $2 and answered and not_before > $3
		)
	`, repoFull, sha, now).Scan(&stands); err != nil {
		return false, fmt.Errorf("read whether the pull requests of %s@%s were read: %w", repoFull, sha, err)
	}
	return stands, nil
}

// GitHubReadLandedEventType is the event the delivery reconcile appends to each issue that owed a
// read of GitHub once the read has landed and changed the answer the issue's results read gives
// (readOwedComparisonReads): the web app reads the issue's results again on it, as it does on
// AttributionEventType.
const GitHubReadLandedEventType = "issue.github_read_landed"

// GitHubReadLandedEventActor writes every issue.github_read_landed: a system actor, since no
// person or session made the read. Broker.Notify is false for a system actor, which keeps the
// event out of inboxes and routed delivery; the outbox publishes it on the issue's subject, and the
// event feed and the event log carry it.
var GitHubReadLandedEventActor = model.Actor{Kind: "system", ID: "delivery-github-reads"}

// IssueGitHubReadLandedEventPayload is an issue.github_read_landed event's payload: the kind of
// the read that landed and its repository, in lower case.
type IssueGitHubReadLandedEventPayload struct {
	Kind OwedReadKind `json:"kind"`
	Repo string       `json:"repo"`
}

// owedReadsPerPass is the most owed rows one pass reads. Each costs one call: 100 a pass is 1,200
// calls an hour, 8% of a 15,000-call hour. The rows past it wait for the next pass, in order.
const owedReadsPerPass = 100

// owedReadRow is one row of comparison_reads_owed as the pass read it.
type owedReadRow struct {
	key       owedReadKey
	issueKeys []string
	revision  int64
}

// listOwedReads is at most limit owed rows, in the order a pass reads them: the default branch
// rows first, since the other reads of a repository the App cannot see are refused, then the rows
// read the fewest times, then the rows owed longest.
func listOwedReads(ctx context.Context, q refs.Queryer, limit int) ([]owedReadRow, error) {
	rows, err := q.Query(ctx, `
		select kind, repo, ref, sha, number, issue_keys, revision from comparison_reads_owed
		order by kind <> 'default_branch', reads, owed_at, kind, repo, ref, sha, number
		limit $1
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("list the owed GitHub reads: %w", err)
	}
	defer rows.Close()
	var owed []owedReadRow
	for rows.Next() {
		var row owedReadRow
		if err := rows.Scan(&row.key.kind, &row.key.repo, &row.key.ref, &row.key.sha, &row.key.number, &row.issueKeys, &row.revision); err != nil {
			return nil, fmt.Errorf("read an owed GitHub read: %w", err)
		}
		owed = append(owed, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the owed GitHub reads: %w", err)
	}
	return owed, nil
}

// readOwedComparisonReads is the pass's step over comparison_reads_owed. It reads at most
// owedReadsPerPass rows (listOwedReads), one at a time, each from GitHub once with the read the
// results read made on its own request before it owed them, stores each answer where the results
// read reads it, and then, in one transaction, deletes the row at the revision it read and wakes
// each issue the row named whose answer changed (settleOwedRead). A row owed again while its read
// was under way has another revision, and stays for the next pass; a stop between the store and
// that transaction leaves the row, and the next pass stores the same answer again.
//
// A refusal (cannotSeeRepository) is an answer: a default branch read stores the repository
// unreadable, and a compare read of a branch stores the branch's refusal, but for the repository's
// stored default branch; a refused read of any other kind is deleted with nothing stored, since the
// results read owes no other read of a repository its stored default branch calls unreadable.
// Every other failure (a 5xx, a timeout, a rate limit, an attribution or a store that failed)
// keeps the row and adds one to its reads, and is noted on the pass's attempt at reading GitHub; a
// rate limit also ends the step, since the client holds every read of that installation until the
// limit ends, and is the step's error.
//
// It logs one line for the pass, with the rows it read, the answers that landed, the reads that
// failed and the rows still owed after it.
func (r *Reconcile) readOwedComparisonReads(ctx context.Context, now time.Time) error {
	owed, err := listOwedReads(ctx, r.pool, owedReadsPerPass)
	if err != nil {
		return err
	}
	var landed, failed int
	var stepErr error
	for _, row := range owed {
		if err := ctx.Err(); err != nil {
			stepErr = err
			break
		}
		err := r.readOwed(ctx, row, now)
		if err == nil {
			landed++
			continue
		}
		if ctx.Err() != nil {
			stepErr = ctx.Err()
			break
		}
		failed++
		if again := oweAgain(ctx, r.pool, row.key); again != nil {
			err = errors.Join(err, again)
		}
		if limited, ok := githubapp.AsRateLimit(err); ok {
			stepErr = fmt.Errorf("rate-limited reading the owed %s of %s: %w", row.key.kind, row.key.repo, limited)
			break
		}
		slog.Warn("dispatch delivery: read an owed comparison read", "kind", row.key.kind, "repo", row.key.repo,
			"ref", row.key.ref, "sha", row.key.sha, "number", row.key.number, "error", err)
		githubreads.NoteFailuref(ctx, "read the owed %s of %s: %w", row.key.kind, row.key.repo, err)
	}
	var left any
	if count, err := countOwedReads(ctx, r.pool); err != nil {
		left, stepErr = "unknown", errors.Join(stepErr, err)
	} else {
		left = count
	}
	slog.Info("dispatch delivery: owed comparison reads", "read", landed+failed, "landed", landed, "failed", failed, "left", left)
	return stepErr
}

// readOwed reads one owed row from GitHub, stores the answer and settles the row, and answers the
// failure that keeps it owed.
func (r *Reconcile) readOwed(ctx context.Context, row owedReadRow, now time.Time) error {
	var changed bool
	var err error
	switch row.key.kind {
	case OwedCommitPulls:
		changed, err = r.readOwedCommitPulls(ctx, row.key, now)
	case OwedDefaultBranch:
		changed, err = r.readOwedDefaultBranch(ctx, row.key, now)
	case OwedCommitOnBranch:
		changed, err = r.readOwedCommitOnBranch(ctx, row.key, now)
	case OwedCommitHolds:
		changed, err = r.readOwedCommitHolds(ctx, row.key, now)
	case OwedMergedPullRequest:
		changed, err = r.readOwedMergedPullRequest(ctx, row.key, now)
	default:
		err = fmt.Errorf("an owed GitHub read of kind %q, which this build does not read", row.key.kind)
	}
	if err != nil {
		return err
	}
	return r.settleOwedRead(ctx, row, changed)
}

// readOwedCommitPulls reads the pull requests GitHub names for the owed commit and writes each
// one's head row (Attributor.ReadThroughCommitPulls), and records the answered read in
// commit_pull_reads, which the results read reads before it owes the commit again
// (CommitPullsReadStands): for CommitPullReadStaleAfter, or for CommitPullSettledFor where GitHub
// named pull requests and none of them heads the commit. The answer changed where a head row was
// written.
func (r *Reconcile) readOwedCommitPulls(ctx context.Context, key owedReadKey, now time.Time) (bool, error) {
	written, atHead, err := r.attributor.ReadThroughCommitPulls(ctx, r.pool, r.github, r.events, key.repo, key.sha, now)
	if err != nil {
		if cannotSeeRepository(err) {
			return false, nil
		}
		return false, err
	}
	notBefore := now.Add(CommitPullReadStaleAfter)
	if written > 0 && !atHead {
		notBefore = now.Add(CommitPullSettledFor)
	}
	if _, err := r.pool.Exec(ctx, `
		insert into commit_pull_reads (repo, sha, not_before, answered) values (lower($1), $2, $3, true)
		on conflict (repo, sha) do update set not_before = excluded.not_before, answered = true
	`, key.repo, key.sha, notBefore); err != nil {
		return false, fmt.Errorf("record the read of the pull requests of %s@%s: %w", key.repo, key.sha, err)
	}
	return written > 0, nil
}

// readOwedDefaultBranch reads the owed repository's default branch and stores it readable, or, on
// a refusal, stores the repository unreadable with the branch it held before ("" where none). The
// answer changed where no row was stored or the branch or the readability is another.
func (r *Reconcile) readOwedDefaultBranch(ctx context.Context, key owedReadKey, now time.Time) (bool, error) {
	before, err := ReadStoredDefaultBranch(ctx, r.pool, key.repo, now)
	if err != nil {
		return false, err
	}
	branch, err := repositoryDefaultBranch(ctx, r.github, key.repo)
	if err != nil {
		if !cannotSeeRepository(err) {
			return false, err
		}
		if _, err := r.pool.Exec(ctx, `
			insert into repository_default_branches (repo, branch, readable, read_at) values (lower($1), '', false, $2)
			on conflict (repo) do update set readable = false, read_at = excluded.read_at
		`, key.repo, now); err != nil {
			return false, fmt.Errorf("record that the App cannot read %s: %w", key.repo, err)
		}
		return before.Freshness == AnswerMissing || before.Readable, nil
	}
	if _, err := r.pool.Exec(ctx, `
		insert into repository_default_branches (repo, branch, readable, read_at) values (lower($1), $2, true, $3)
		on conflict (repo) do update set branch = excluded.branch, readable = true, read_at = excluded.read_at
	`, key.repo, branch, now); err != nil {
		return false, fmt.Errorf("record the default branch of %s: %w", key.repo, err)
	}
	return before.Freshness == AnswerMissing || !before.Readable || before.Branch != branch, nil
}

// readOwedCommitOnBranch asks GitHub whether the owed branch carries the owed commit and stores
// the answer in branch_commits (writeBranchCommit), dropping the branch's refusal, as a compare
// read GitHub answered drops it. A refusal stores the branch's refusal, but for the repository's
// stored default branch, which no refusal holds (isDefaultBranch). The answer changed where no
// answer was stored for the commit or it is another, or where a refusal was dropped or added.
func (r *Reconcile) readOwedCommitOnBranch(ctx context.Context, key owedReadKey, now time.Time) (bool, error) {
	onBranch, err := askGitHubCommitOnBranch(ctx, r.github, key.repo, key.ref, key.sha)
	if err != nil {
		if !cannotSeeRepository(err) {
			return false, err
		}
		return r.storeBranchRefusal(ctx, key, now)
	}
	before, found, err := readBranchCommit(ctx, r.pool, key.repo, key.ref, key.sha)
	if err != nil {
		return false, err
	}
	if err := writeBranchCommit(ctx, r.pool, key.repo, key.ref, key.sha, onBranch, now); err != nil {
		return false, err
	}
	dropped, err := r.pool.Exec(ctx, `delete from branch_compare_refusals where repo = lower($1) and branch = $2`, key.repo, key.ref)
	if err != nil {
		return false, fmt.Errorf("drop the refusal of %s of %s: %w", key.ref, key.repo, err)
	}
	return !found || before.OnBranch != onBranch || dropped.RowsAffected() > 0, nil
}

// storeBranchRefusal records that GitHub refused a compare read of the owed branch, and answers
// whether the refusal is new. The repository's stored default branch is held by no refusal: a
// refused read of it deletes the owed row with nothing stored.
func (r *Reconcile) storeBranchRefusal(ctx context.Context, key owedReadKey, now time.Time) (bool, error) {
	defaultBranch, err := ReadStoredDefaultBranch(ctx, r.pool, key.repo, now)
	if err != nil {
		return false, err
	}
	if defaultBranch.Freshness != AnswerMissing && defaultBranch.Branch == key.ref {
		return false, nil
	}
	var refused bool
	if err := r.pool.QueryRow(ctx, `
		select exists (select 1 from branch_compare_refusals where repo = lower($1) and branch = $2)
	`, key.repo, key.ref).Scan(&refused); err != nil {
		return false, fmt.Errorf("read the refusal of %s of %s: %w", key.ref, key.repo, err)
	}
	if _, err := r.pool.Exec(ctx, `
		insert into branch_compare_refusals (repo, branch, refused_at) values (lower($1), $2, $3)
		on conflict (repo, branch) do update set refused_at = excluded.refused_at
	`, key.repo, key.ref, now); err != nil {
		return false, fmt.Errorf("record the refusal of %s of %s: %w", key.ref, key.repo, err)
	}
	return !refused, nil
}

// readOwedCommitHolds asks GitHub whether the owed commit's history holds the owed merge commit and
// stores the answer for good (storeCommitHold). The answer changed where it was stored.
func (r *Reconcile) readOwedCommitHolds(ctx context.Context, key owedReadKey, now time.Time) (bool, error) {
	holds, err := askGitHubCommitHolds(ctx, r.github, key.repo, key.sha, key.ref)
	if err != nil {
		if cannotSeeRepository(err) {
			return false, nil
		}
		return false, err
	}
	return storeCommitHold(ctx, r.pool, key.repo, key.sha, key.ref, holds, now)
}

// readOwedMergedPullRequest reads the owed pull request and writes its head row
// (Attributor.RefreshPullRequestHead), under the spelling of the repository its stored row has.
// The answer changed where the stored merge, its time or its commit, is another.
func (r *Reconcile) readOwedMergedPullRequest(ctx context.Context, key owedReadKey, now time.Time) (bool, error) {
	before, found, err := MergedPullRequestOf(ctx, r.pool, key.repo, key.number, HeadAnswers{})
	if err != nil {
		return false, err
	}
	repo := key.repo
	if found {
		repo = before.Repo
	}
	if err := r.attributor.RefreshPullRequestHead(ctx, r.pool, r.github, r.events, repo, key.number, now); err != nil {
		if cannotSeeRepository(err) {
			return false, nil
		}
		return false, err
	}
	after, stored, err := MergedPullRequestOf(ctx, r.pool, key.repo, key.number, HeadAnswers{})
	if err != nil {
		return false, err
	}
	sameTime := (before.MergedAt == nil) == (after.MergedAt == nil) &&
		(before.MergedAt == nil || before.MergedAt.Equal(*after.MergedAt))
	return found != stored || !sameTime || before.MergeCommitSHA != after.MergeCommitSHA, nil
}

// settleOwedRead is the transaction that ends one landed read: it deletes the owed row where its
// revision is still the one the pass read, and, where the stored answer changed, appends
// GitHubReadLandedEventType to each issue the row named when the pass read it that still exists,
// locking every one of their owners before the first append (events.Broker.LockOwners). It
// publishes the events once the transaction commits.
func (r *Reconcile) settleOwedRead(ctx context.Context, row owedReadRow, changed bool) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("settle the owed %s of %s: %w", row.key.kind, row.key.repo, err)
	}
	defer tx.Rollback(ctx)
	var wakes []model.Event
	if changed && len(row.issueKeys) > 0 {
		payload := IssueGitHubReadLandedEventPayload{Kind: row.key.kind, Repo: row.key.repo}
		for index := range row.issueKeys {
			wakes = append(wakes, model.Event{
				IssueKey: &row.issueKeys[index], Type: GitHubReadLandedEventType, Actor: GitHubReadLandedEventActor, Payload: payload,
			})
		}
		if err := r.events.LockOwners(ctx, tx, wakes...); err != nil {
			return fmt.Errorf("lock the issues that owed the %s of %s: %w", row.key.kind, row.key.repo, err)
		}
		existing, err := existingIssues(ctx, tx, row.issueKeys)
		if err != nil {
			return err
		}
		wakes = slices.DeleteFunc(wakes, func(wake model.Event) bool { return !existing[*wake.IssueKey] })
	}
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		batch.Queue("delete the owed read", `
			delete from comparison_reads_owed
			where kind = $1 and repo = $2 and ref = $3 and sha = $4 and number = $5 and revision = $6
		`, row.key.kind, row.key.repo, row.key.ref, row.key.sha, row.key.number, row.revision)
		for index, wake := range wakes {
			if err := r.events.QueueAppend(batch, wake, func(written model.Event) { wakes[index] = written }); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("settle the owed %s of %s: %w", row.key.kind, row.key.repo, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("settle the owed %s of %s: %w", row.key.kind, row.key.repo, err)
	}
	for _, wake := range wakes {
		r.events.Publish(wake)
	}
	return nil
}

// existingIssues is the keys of keys that name an issue Dispatch holds: an issue deleted since it
// owed a read is woken by no event.
func existingIssues(ctx context.Context, tx pgx.Tx, keys []string) (map[string]bool, error) {
	rows, err := tx.Query(ctx, `select key from issues where key = any($1)`, keys)
	if err != nil {
		return nil, fmt.Errorf("read the issues that owed a read: %w", err)
	}
	existing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the issues that owed a read: %w", err)
	}
	held := make(map[string]bool, len(existing))
	for _, key := range existing {
		held[key] = true
	}
	return held, nil
}

// oweAgain adds one to the reads of the owed row key, whose read failed, and keeps it owed.
func oweAgain(ctx context.Context, db refs.Execer, key owedReadKey) error {
	if _, err := db.Exec(ctx, `
		update comparison_reads_owed set reads = reads + 1
		where kind = $1 and repo = $2 and ref = $3 and sha = $4 and number = $5
	`, key.kind, key.repo, key.ref, key.sha, key.number); err != nil {
		return fmt.Errorf("count a failed read of the owed %s of %s: %w", key.kind, key.repo, err)
	}
	return nil
}

// countOwedReads is how many rows comparison_reads_owed holds.
func countOwedReads(ctx context.Context, q refs.Queryer) (int64, error) {
	var count int64
	if err := q.QueryRow(ctx, `select count(*) from comparison_reads_owed`).Scan(&count); err != nil {
		return 0, fmt.Errorf("count the owed GitHub reads: %w", err)
	}
	return count, nil
}
