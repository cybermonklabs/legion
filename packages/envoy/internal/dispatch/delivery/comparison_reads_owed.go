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
// so any number of reads and issues that miss one answer owe one row, which keeps for each owing
// issue whether its read found the answer missing or stale. The delivery reconcile reads each owed
// row from GitHub once, under its lease, stores the answer where the results read reads it, and
// appends GitHubReadLandedEventType to each owing issue that found it missing once an answer
// stands stored, and to each that found it stale where the stored answer changed
// (Reconcile.readOwedComparisonReads).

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

// OwedRead is one read a results read owes, the issue whose read owes it ("" for none), and how
// that read found the stored answer: AnswerMissing, the zero value, where no row answered it, or
// where the merged row of a pull request lacks its merge time or its merge commit, and AnswerStale
// where a row answered past its span and the read answered it as it stands. Repo is the
// repository, which the row keeps in lower case, as branch_commits keeps its own. Of Repo, Ref, SHA
// and Number, the fields outside Kind's key are not
// stored: a commit's pull requests are keyed by Repo and SHA, a default branch by Repo, a commit's
// place on a branch by Repo, Ref and SHA, a commit's hold of a merge by Repo, Ref and SHA, and a
// merged pull request by Repo and Number. The row keeps IssueKey among its issue keys, and among its
// missing ones where Freshness is AnswerMissing (OweComparisonReads).
type OwedRead struct {
	Kind      OwedReadKind
	Repo      string
	Ref       string
	SHA       string
	Number    int
	IssueKey  string
	Freshness Freshness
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
// and its next read reads the answer. OweComparisonReads logs each issue key it leaves out at it
// (warnIssueKeyLeftOut).
const owedReadIssueKeys = 1000

// OweComparisonReads owes each of owes in one statement: one row of comparison_reads_owed for each
// key, which holds each issue key once, at most owedReadIssueKeys of them, and among them the keys
// whose read found the answer missing (missing_issue_keys). A key already owed keeps its owed_at
// and its reads, takes the issue keys it does not hold while it holds fewer than
// owedReadIssueKeys, and takes a new revision, so a row whose read was under way when it was owed
// again stays for the next pass. An issue that any owe of the key found the answer missing for is
// held as missing, whatever another owe of it found: missing wins over stale, so the issue is woken
// once an answer stands stored, even one equal to the answer stored before. Owes of one key are
// folded here first, since one statement cannot write one row twice, and the rows are written in
// key order, so two owes of the same keys lock them in one order. An empty owes writes nothing.
//
// Each issue key left out at the bound is logged (warnIssueKeyLeftOut), whether the fold leaves it
// out or the statement does: the statement answers each row it leaves holding owedReadIssueKeys
// keys, and each issue key this call owed that row and the row does not hold is one it left out.
func OweComparisonReads(ctx context.Context, db store.Queryer, owes []OwedRead) error {
	if len(owes) == 0 {
		return nil
	}
	type owedRow struct {
		Kind        OwedReadKind `json:"kind"`
		Repo        string       `json:"repo"`
		Ref         string       `json:"ref"`
		SHA         string       `json:"sha"`
		Number      int          `json:"number"`
		IssueKeys   []string     `json:"issue_keys"`
		MissingKeys []string     `json:"missing_issue_keys"`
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
			rows = append(rows, owedRow{
				Kind: key.kind, Repo: key.repo, Ref: key.ref, SHA: key.sha, Number: key.number, IssueKeys: []string{}, MissingKeys: []string{},
			})
		}
		row := &rows[at]
		if owe.IssueKey == "" {
			continue
		}
		if !slices.Contains(row.IssueKeys, owe.IssueKey) {
			if len(row.IssueKeys) >= owedReadIssueKeys {
				warnIssueKeyLeftOut(key, owe.IssueKey)
				continue
			}
			row.IssueKeys = append(row.IssueKeys, owe.IssueKey)
		}
		if owe.Freshness == AnswerMissing && !slices.Contains(row.MissingKeys, owe.IssueKey) {
			row.MissingKeys = append(row.MissingKeys, owe.IssueKey)
		}
	}
	encoded, err := json.Marshal(rows)
	if err != nil {
		return fmt.Errorf("encode the owed GitHub reads: %w", err)
	}
	bounded, err := db.Query(ctx, `
		with written as (
			insert into comparison_reads_owed as owed (kind, repo, ref, sha, number, issue_keys, missing_issue_keys)
			select o.kind, o.repo, o.ref, o.sha, o.number,
				array(select k.key from jsonb_array_elements_text(o.issue_keys) with ordinality as k(key, at) order by k.at),
				array(select k.key from jsonb_array_elements_text(o.missing_issue_keys) with ordinality as k(key, at) order by k.at)
			from jsonb_to_recordset($1::jsonb) as o(kind text, repo text, ref text, sha text, number bigint, issue_keys jsonb, missing_issue_keys jsonb)
			order by o.kind, o.repo, o.ref, o.sha, o.number
			on conflict (kind, repo, ref, sha, number) do update set
				(issue_keys, missing_issue_keys) = (
					select kept.keys, array(
						select k.key from unnest(kept.keys) with ordinality as k(key, at)
						where k.key = any (owed.missing_issue_keys || excluded.missing_issue_keys)
						order by k.at)
					from (select owed.issue_keys || array(
						select added.key from unnest(excluded.issue_keys) with ordinality as added(key, at)
						where added.key <> all (owed.issue_keys)
						order by added.at
						limit greatest(0, $2::integer - cardinality(owed.issue_keys))) as keys) as kept),
				revision = nextval(pg_get_serial_sequence('comparison_reads_owed', 'revision'))
			returning kind, repo, ref, sha, number, issue_keys)
		select kind, repo, ref, sha, number, issue_keys from written where cardinality(issue_keys) >= $2::integer
	`, string(encoded), owedReadIssueKeys)
	if err != nil {
		return fmt.Errorf("owe %d GitHub reads: %w", len(rows), err)
	}
	defer bounded.Close()
	for bounded.Next() {
		var key owedReadKey
		var held []string
		if err := bounded.Scan(&key.kind, &key.repo, &key.ref, &key.sha, &key.number, &held); err != nil {
			return fmt.Errorf("read an owed GitHub read at its bound: %w", err)
		}
		for _, issueKey := range rows[index[key]].IssueKeys {
			if !slices.Contains(held, issueKey) {
				warnIssueKeyLeftOut(key, issueKey)
			}
		}
	}
	if err := bounded.Err(); err != nil {
		return fmt.Errorf("owe %d GitHub reads: %w", len(rows), err)
	}
	return nil
}

// warnIssueKeyLeftOut logs that the owed row key holds owedReadIssueKeys issue keys and leaves
// issueKey out: that issue gets no wake when the read lands, and its next read reads the answer.
func warnIssueKeyLeftOut(key owedReadKey, issueKey string) {
	slog.Warn("dispatch: an owed comparison read holds its most issue keys and leaves an issue out",
		"kind", key.kind, "repo", key.repo, "ref", key.ref, "sha", key.sha, "number", key.number,
		"issue", issueKey, "most", owedReadIssueKeys)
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
func ReadStoredDefaultBranch(ctx context.Context, q store.Queryer, repoFull string, now time.Time) (StoredDefaultBranch, error) {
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
func ReadStoredCommitOnBranch(ctx context.Context, q store.Queryer, repoFull, branch, sha string, now time.Time) (BranchAnswer, Freshness, error) {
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
// HoldUnknown, where none is stored: an answer that is missing, and never one that is stale.
func ReadStoredCommitHolds(ctx context.Context, q store.Queryer, repoFull, commit, merge string) (HoldAnswer, error) {
	holds, found, err := readCommitHold(ctx, q, repoFull, commit, merge)
	if err != nil || !found {
		return HoldUnknown, err
	}
	return holdAnswerOf(holds), nil
}

// GitHubReadLandedEventType wakes issues whose owed read landed: an issue whose read found the
// comparison answer missing, once an answer stands stored, and one whose read found it stale, where
// the stored answer changed. The web app reads its results again on this event, as it does on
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

// owedReadsPerPass is the most owed rows one pass reads: it bounds rows, not GitHub calls. Each
// row's read makes at least one call. A commit-pulls read also pages the commit messages of each
// pull request it names whose own text names nobody (CommitPullReadStaleAfter), a merged pull
// request's refresh can page its commits, and an installation lookup or a token mint adds calls to
// any read. The rows past it wait for the next pass, in order.
const owedReadsPerPass = 100

// owedReadRow is one row of comparison_reads_owed as the pass listed it: its key, and the revision
// the settlement deletes it at. The issues it wakes are the ones the row holds at the settlement,
// each as missing or stale as the row holds it then.
type owedReadRow struct {
	key      owedReadKey
	revision int64
}

// listOwedReads is at most limit owed rows, in the order a pass reads them: the default branch
// rows first, since the other reads of a repository the App cannot see are refused, then the rows
// read the fewest times, then the rows owed longest.
func listOwedReads(ctx context.Context, q store.Queryer, limit int) ([]owedReadRow, error) {
	rows, err := q.Query(ctx, `
		select kind, repo, ref, sha, number, revision from comparison_reads_owed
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
		if err := rows.Scan(&row.key.kind, &row.key.repo, &row.key.ref, &row.key.sha, &row.key.number, &row.revision); err != nil {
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
// owedReadsPerPass rows (listOwedReads), one at a time, each from GitHub once, with no transaction
// open, and then settles the row in one transaction (settleOwedRead): it stores the answer where
// the results read reads it, deletes the row where its revision is still the one listed, and wakes
// each issue the row holds by then: one held as missing where an answer stands stored, changed or
// equal to the one stored before, and one held as stale where the stored answer changed. A stop
// before that transaction commits stores none of it: the row stays owed beside the answer stored
// before, and the next pass reads, stores and wakes again. A row owed again while its read was
// under way has another revision: the answer wakes the issues of both owes, the row stays, holding
// each issue it woke as stale, and the next pass deletes it with no wake where the answer it stores
// is the same, but for an issue a later owe holds as missing again. The head rows a read of pull
// requests writes are committed by their own writers as the read makes them (readOwedCommitPulls,
// readOwedMergedPullRequest), and the settlement reads what they left.
//
// A refusal is an answer: the App cannot see the repository (cannotSeeRepository), or GitHub cannot
// compare the pair a compare read asks about, and answers it with a 404 or a 422 `No commit found`
// (compareRefused). A default branch read stores the repository unreadable, and a compare read of a
// branch stores the branch's refusal, but for the repository's stored default branch; a refused
// read of any other kind is deleted with nothing stored, and wakes nobody: the results read owes no
// other read of a repository its stored default branch calls unreadable, and owes the hold of a
// pair GitHub cannot compare again only when a later read finds it missing. Every other failure (a
// 5xx, a timeout, a rate limit, an attribution or a store that failed) keeps the row, adds one to
// its reads and wakes nobody, and is noted on the pass's attempt at reading GitHub; a rate limit
// also ends the step, since the client holds every read of that installation until the limit ends,
// and is the step's error.
//
// It logs one line for the pass, with the rows it read, the answers that landed, the reads that
// failed, the rows still owed after it, and how many of those are reads of a commit's pull
// requests (left_commit_pulls).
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
	var left, leftCommitPulls any
	if rows, commitPulls, err := countOwedReads(ctx, r.pool); err != nil {
		left, leftCommitPulls, stepErr = "unknown", "unknown", errors.Join(stepErr, err)
	} else {
		left, leftCommitPulls = rows, commitPulls
	}
	slog.Info("dispatch delivery: owed comparison reads", "read", landed+failed, "landed", landed, "failed", failed,
		"left", left, "left_commit_pulls", leftCommitPulls)
	return stepErr
}

// owedAnswer is what one owed read learned from GitHub, as its settlement stores it: it reads and
// writes the stored answer in tx, the settlement's transaction, once the owners of the row's issues
// are locked (settleOwedRead), with the same readers (store.Queryer) and writers (refs.Execer) the
// rest of the package uses on the pool, and answers what it left stored (storedAnswer). A nil
// owedAnswer stores nothing, and settles as answerNone: the refusal of a read whose refusal the
// results read keeps no row of.
type owedAnswer func(ctx context.Context, tx pgx.Tx) (storedAnswer, error)

// storedAnswer is what an owedAnswer left where the results read reads it, once it ran. The
// settlement wakes an issue held as missing where an answer stands, the same or changed, and one
// held as stale where it changed (settleOwedRead).
type storedAnswer int

const (
	// answerNone: no answer to the owed read stands stored.
	answerNone storedAnswer = iota
	// answerSame: an answer stands stored, and it is the one the results read read before the
	// owedAnswer ran.
	answerSame
	// answerChanged: an answer stands stored, and it is another than the one the results read read
	// before the owedAnswer ran, or none stood before.
	answerChanged
)

// standingAnswer is the storedAnswer of an answer that stands stored: answerChanged where changed,
// and answerSame otherwise.
func standingAnswer(changed bool) storedAnswer {
	if changed {
		return answerChanged
	}
	return answerSame
}

// readOwed reads one owed row from GitHub and settles it with the answer (settleOwedRead), and
// answers the failure that keeps it owed.
func (r *Reconcile) readOwed(ctx context.Context, row owedReadRow, now time.Time) error {
	var answer owedAnswer
	var err error
	switch row.key.kind {
	case OwedCommitPulls:
		answer, err = r.readOwedCommitPulls(ctx, row.key, now)
	case OwedDefaultBranch:
		answer, err = r.readOwedDefaultBranch(ctx, row.key, now)
	case OwedCommitOnBranch:
		answer, err = r.readOwedCommitOnBranch(ctx, row.key, now)
	case OwedCommitHolds:
		answer, err = r.readOwedCommitHolds(ctx, row.key, now)
	case OwedMergedPullRequest:
		answer, err = r.readOwedMergedPullRequest(ctx, row.key, now)
	default:
		err = fmt.Errorf("an owed GitHub read of kind %q, which this build does not read", row.key.kind)
	}
	if err != nil {
		return err
	}
	return r.settleOwedRead(ctx, row, answer)
}

// answeredAlready is the owedAnswer of a row whose answer another writer stored fresh since it was
// owed (a read that ran while an owe moved the row's revision, the record route, a head write): it
// stores nothing and settles as answerSame, so GitHub is not asked again and the issues held as
// missing are woken.
func answeredAlready(context.Context, pgx.Tx) (storedAnswer, error) {
	return answerSame, nil
}

// readOwedCommitPulls reads the pull requests GitHub names for the owed commit and writes each
// one's head row (Attributor.readThroughCommitPulls, on the reconcile's clock), before the
// settlement and in the head writer's own transactions. A fresh answered read stored since the owe
// already answers it (answeredAlready). The settlement records the answered read in
// commit_pull_reads (recordCommitPullRead), which the results read reads before it owes the commit
// again (ReadStoredCommitPulls). That answered read stands once stored: answerChanged where no
// answered read was stored before, since a first answer turns the result's unknown into an
// answer, or where the open or merged heads stored at the commit are other than they were before
// the read (headsAtCommit), since the results read places a result by them; answerSame otherwise,
// as for a commit that heads a closed pull request or a head whose attribution stays incomplete,
// which the results read owes again each time its answer is stale. How many pull requests GitHub
// named says nothing of a change; a head write that moved an attribution appended its own event.
func (r *Reconcile) readOwedCommitPulls(ctx context.Context, key owedReadKey, now time.Time) (owedAnswer, error) {
	if stored, err := ReadStoredCommitPulls(ctx, r.pool, key.repo, key.sha, now); err != nil || stored == AnswerFresh {
		return answeredAlready, err
	}
	headsBefore, err := headsAtCommit(ctx, r.pool, key.repo, key.sha)
	if err != nil {
		return nil, err
	}
	named, atHead, err := r.attributor.readThroughCommitPulls(ctx, r.clock, r.pool, r.github, r.events, key.repo, key.sha, now)
	if err != nil {
		if cannotSeeRepository(err) {
			return nil, nil
		}
		return nil, err
	}
	return func(ctx context.Context, tx pgx.Tx) (storedAnswer, error) {
		before, err := ReadStoredCommitPulls(ctx, tx, key.repo, key.sha, now)
		if err != nil {
			return answerNone, err
		}
		if err := recordCommitPullRead(ctx, tx, key.repo, key.sha, commitPullReadStands(now, named, atHead)); err != nil {
			return answerNone, err
		}
		headsAfter, err := headsAtCommit(ctx, tx, key.repo, key.sha)
		if err != nil {
			return answerNone, err
		}
		return standingAnswer(before == AnswerMissing || headsAfter != headsBefore), nil
	}, nil
}

// headsAtCommit is the open and merged pull request heads stored at sha in repoFull, compared
// without case, as the results read places a result by them (HeadStoredAt): each one's number,
// state, issue and whether its attribution is complete, in one text a settlement compares with
// the one before its read.
func headsAtCommit(ctx context.Context, q store.Queryer, repoFull, sha string) (string, error) {
	var heads string
	if err := q.QueryRow(ctx, `
		select coalesce(string_agg(format('%s#%s:%s:%s:%s', repo, number, state, coalesce(issue_key, ''), attribution_complete),
			',' order by repo, number), '')
		from pull_request_heads
		where lower(repo) = lower($1) and head_sha = $2 and state in ('open', 'merged')
	`, repoFull, sha).Scan(&heads); err != nil {
		return "", fmt.Errorf("read the pull request heads stored at %s@%s: %w", repoFull, sha, err)
	}
	return heads, nil
}

// commitPullReadStands is until when an answered read of a commit's pull requests made at now
// stands: for CommitPullSettledFor where GitHub named pull requests and none of them heads the
// commit, and for CommitPullReadStaleAfter otherwise.
func commitPullReadStands(now time.Time, named int, atHead bool) time.Time {
	if named > 0 && !atHead {
		return now.Add(CommitPullSettledFor)
	}
	return now.Add(CommitPullReadStaleAfter)
}

// recordCommitPullRead records in q that GitHub answered the pull requests of sha in repo,
// standing until notBefore: the one write of commit_pull_reads, for the delivery reconcile's owed
// read (readOwedCommitPulls) and the result write's read-through (ReadThroughCommitPulls) alike.
func recordCommitPullRead(ctx context.Context, q dbWriter, repo, sha string, notBefore time.Time) error {
	if _, err := q.Exec(ctx, `
		insert into commit_pull_reads (repo, sha, not_before, answered) values (lower($1), $2, $3, true)
		on conflict (repo, sha) do update set not_before = excluded.not_before, answered = true
	`, repo, sha, notBefore); err != nil {
		return fmt.Errorf("record the read of the pull requests of %s@%s: %w", repo, sha, err)
	}
	return nil
}

// readOwedDefaultBranch reads the owed repository's default branch. The settlement stores it
// readable, or, on a refusal, stores the repository unreadable with the branch it held before (""
// where none). Either answer stands once stored: answerChanged where no row was stored, where the
// readability stored before is another, or where a readable answer names another branch than the
// one stored before; answerSame otherwise. A fresh stored answer, which another writer stored since
// the owe, already answers it (answeredAlready).
func (r *Reconcile) readOwedDefaultBranch(ctx context.Context, key owedReadKey, now time.Time) (owedAnswer, error) {
	if stored, err := ReadStoredDefaultBranch(ctx, r.pool, key.repo, now); err != nil || stored.Freshness == AnswerFresh {
		return answeredAlready, err
	}
	branch, err := repositoryDefaultBranch(ctx, r.github, key.repo)
	if err != nil && !cannotSeeRepository(err) {
		return nil, err
	}
	readable := err == nil
	return func(ctx context.Context, tx pgx.Tx) (storedAnswer, error) {
		before, err := ReadStoredDefaultBranch(ctx, tx, key.repo, now)
		if err != nil {
			return answerNone, err
		}
		if _, err := tx.Exec(ctx, `
			insert into repository_default_branches (repo, branch, readable, read_at) values (lower($1), $2, $3, $4)
			on conflict (repo) do update set
				branch = case when excluded.readable then excluded.branch else repository_default_branches.branch end,
				readable = excluded.readable, read_at = excluded.read_at
		`, key.repo, branch, readable, now); err != nil {
			if readable {
				return answerNone, fmt.Errorf("record the default branch of %s: %w", key.repo, err)
			}
			return answerNone, fmt.Errorf("record that the App cannot read %s: %w", key.repo, err)
		}
		return standingAnswer(before.Freshness == AnswerMissing || before.Readable != readable || readable && before.Branch != branch), nil
	}, nil
}

// compareRefused is whether err, a compare read's failure, is a refusal an owed read takes as its
// answer: the App cannot see the repository (cannotSeeRepository), or GitHub cannot compare the
// pair, which it answers with a 404 or a 422 `No commit found` (githubapp.ErrCompareNotFound, the
// tag githubapp.Client.CommitOnBranch puts on both, as pairFailure reads it).
func compareRefused(err error) bool {
	return cannotSeeRepository(err) || errors.Is(err, githubapp.ErrCompareNotFound)
}

// readOwedCommitOnBranch asks GitHub whether the owed branch carries the owed commit. The
// settlement stores the answer in branch_commits (writeBranchCommit), which keeps a stored yes for
// good, and drops the branch's refusal, as a compare read GitHub answered drops it; a refusal
// (compareRefused: the App cannot see the repository, or GitHub answers the pair with a 404 or a 422
// `No commit found`) is stored as the branch's refusal instead (storeBranchRefusal). The answer
// GitHub gave stands once stored: answerChanged where no answer was stored for the commit, where
// the answer branch_commits holds once written is another than the one it held before, or where a
// refusal was dropped; answerSame otherwise. So a no GitHub answers after a merge stored its yes
// (UpsertPullRequestHead) leaves the yes, and is answerSame. A fresh stored answer, which another
// writer stored since the owe (a yes stored for good among them), already answers it
// (answeredAlready).
func (r *Reconcile) readOwedCommitOnBranch(ctx context.Context, key owedReadKey, now time.Time) (owedAnswer, error) {
	if _, stored, err := ReadStoredCommitOnBranch(ctx, r.pool, key.repo, key.ref, key.sha, now); err != nil || stored == AnswerFresh {
		return answeredAlready, err
	}
	onBranch, err := askGitHubCommitOnBranch(ctx, r.github, key.repo, key.ref, key.sha)
	if err != nil {
		if !compareRefused(err) {
			return nil, err
		}
		return func(ctx context.Context, tx pgx.Tx) (storedAnswer, error) {
			return storeBranchRefusal(ctx, tx, key, now)
		}, nil
	}
	return func(ctx context.Context, tx pgx.Tx) (storedAnswer, error) {
		before, found, err := readBranchCommit(ctx, tx, key.repo, key.ref, key.sha)
		if err != nil {
			return answerNone, err
		}
		if err := writeBranchCommit(ctx, tx, key.repo, key.ref, key.sha, onBranch, now); err != nil {
			return answerNone, err
		}
		after, _, err := readBranchCommit(ctx, tx, key.repo, key.ref, key.sha)
		if err != nil {
			return answerNone, err
		}
		dropped, err := tx.Exec(ctx, `delete from branch_compare_refusals where repo = lower($1) and branch = $2`, key.repo, key.ref)
		if err != nil {
			return answerNone, fmt.Errorf("drop the refusal of %s of %s: %w", key.ref, key.repo, err)
		}
		return standingAnswer(!found || before != after || dropped.RowsAffected() > 0), nil
	}, nil
}

// storeBranchRefusal records in tx that GitHub refused a compare read of the owed branch: the
// refusal stands once stored, answerChanged where it is new and answerSame where it was stored
// before. The repository's stored default branch is held by no refusal: a refused read of it
// stores nothing, answerNone.
func storeBranchRefusal(ctx context.Context, tx pgx.Tx, key owedReadKey, now time.Time) (storedAnswer, error) {
	defaultBranch, err := ReadStoredDefaultBranch(ctx, tx, key.repo, now)
	if err != nil {
		return answerNone, err
	}
	if defaultBranch.Freshness != AnswerMissing && defaultBranch.Branch == key.ref {
		return answerNone, nil
	}
	var refused bool
	if err := tx.QueryRow(ctx, `
		select exists (select 1 from branch_compare_refusals where repo = lower($1) and branch = $2)
	`, key.repo, key.ref).Scan(&refused); err != nil {
		return answerNone, fmt.Errorf("read the refusal of %s of %s: %w", key.ref, key.repo, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into branch_compare_refusals (repo, branch, refused_at) values (lower($1), $2, $3)
		on conflict (repo, branch) do update set refused_at = excluded.refused_at
	`, key.repo, key.ref, now); err != nil {
		return answerNone, fmt.Errorf("record the refusal of %s of %s: %w", key.ref, key.repo, err)
	}
	return standingAnswer(!refused), nil
}

// readOwedCommitHolds asks GitHub whether the owed commit's history holds the owed merge commit.
// The settlement stores the answer for good (storeCommitHold): an answer stands once it ran, the
// one it stored (answerChanged) or the one a pair that held an answer keeps (answerSame). A
// refusal (compareRefused: the App cannot see the repository, or GitHub answers the pair with a 404
// or a 422 `No commit found`) is a nil owedAnswer, which stores nothing. A hold stored since the
// owe already answers it (answeredAlready).
func (r *Reconcile) readOwedCommitHolds(ctx context.Context, key owedReadKey, now time.Time) (owedAnswer, error) {
	if stored, err := ReadStoredCommitHolds(ctx, r.pool, key.repo, key.sha, key.ref); err != nil || stored != HoldUnknown {
		return answeredAlready, err
	}
	holds, err := askGitHubCommitHolds(ctx, r.github, key.repo, key.sha, key.ref)
	if err != nil {
		if compareRefused(err) {
			return nil, nil
		}
		return nil, err
	}
	return func(ctx context.Context, tx pgx.Tx) (storedAnswer, error) {
		stored, err := storeCommitHold(ctx, tx, key.repo, key.sha, key.ref, holds, now)
		if err != nil {
			return answerNone, err
		}
		return standingAnswer(stored), nil
	}, nil
}

// readOwedMergedPullRequest reads the owed pull request and writes its head row
// (Attributor.fillPullRequestHead, on the reconcile's clock), before the settlement and in the
// head writer's own transaction, under the spelling of the repository its stored row has. The
// results read owes the read only of a merged row that lacks its merge time or its merge commit
// (api's mergeCommitOf and mergesOrdered), so an answer stands where the merged row the settlement
// reads holds both (mergeStored); a row the refresh leaves without one of them is answerNone. That
// holds as well on the pass after one whose refresh wrote them and whose settlement then failed, so
// the owing issues, held as missing, are woken still. A row that holds both when the read begins,
// which another writer completed since the owe (the pass's head refresh, which runs first, or a
// pull_request event), already answers it: GitHub is not asked again, and the settlement wakes the
// issues held as missing. The answer is answerChanged only where the row lacked one of them when
// the read began, and answerSame where it held both. The settlement reads the row with a plain
// read, and takes none of the head writer's locks.
func (r *Reconcile) readOwedMergedPullRequest(ctx context.Context, key owedReadKey, now time.Time) (owedAnswer, error) {
	stored, found, err := MergedPullRequestOf(ctx, r.pool, key.repo, key.number)
	if err != nil {
		return nil, err
	}
	storedBefore := mergeStored(stored, found)
	if !storedBefore {
		repo := key.repo
		if found {
			repo = stored.Repo
		}
		if err := r.attributor.fillPullRequestHead(ctx, r.clock, r.pool, r.github, r.events, repo, key.number, now); err != nil {
			if cannotSeeRepository(err) {
				return nil, nil
			}
			return nil, err
		}
	}
	return func(ctx context.Context, tx pgx.Tx) (storedAnswer, error) {
		merged, found, err := MergedPullRequestOf(ctx, tx, key.repo, key.number)
		if err != nil {
			return answerNone, err
		}
		if !mergeStored(merged, found) {
			return answerNone, nil
		}
		return standingAnswer(!storedBefore), nil
	}, nil
}

// mergeStored is whether a merged row MergedPullRequestOf found holds both its merge time and its
// merge commit: the answer an owed read of a merged pull request reads for.
func mergeStored(merged MergedPullRequest, found bool) bool {
	return found && merged.MergedAt != nil && merged.MergeCommitSHA != ""
}

// settleOwedRead ends one owed read in one transaction, with answer, the answer its read learned
// (nil for none to store). It locks the owed row by its key and reads the issues the row holds
// now, an owe made while GitHub answered among them, the ones among them it holds as missing, and
// its revision; a row another process deleted since the pass listed it is settled already, and the
// transaction stores nothing. It then takes the owner locks of every one of those issues
// (events.Broker.LockOwners), before answer writes or locks any row of a stored answer, whatever
// answer turns out to store: a head write takes the owner locks of an attribution move before it
// seeds the branch_commits row of its merge (UpsertPullRequestHead), so a settlement that wrote
// that row first could wait on the owner lock such a head write holds while the head write waits
// on the row. Once answer has stored the answer, GitHubReadLandedEventType is appended to each of
// those issues that still exists and that the answer wakes: an issue held as missing where an
// answer stands (answerSame or answerChanged), and one held as stale where it changed
// (answerChanged). The row is deleted where its revision is still the one the pass listed. Where
// an owe moved it since, the row stays for the next pass and holds each issue this transaction
// woke as stale, so an equal answer then wakes none of them again, while an owe that lands later
// holds its issue as missing again (OweComparisonReads). The events are published once the
// transaction commits.
func (r *Reconcile) settleOwedRead(ctx context.Context, row owedReadRow, answer owedAnswer) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("settle the owed %s of %s: %w", row.key.kind, row.key.repo, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var issueKeys, missingKeys []string
	var revision int64
	err = tx.QueryRow(ctx, `
		select issue_keys, missing_issue_keys, revision from comparison_reads_owed
		where kind = $1 and repo = $2 and ref = $3 and sha = $4 and number = $5
		for update
	`, row.key.kind, row.key.repo, row.key.ref, row.key.sha, row.key.number).Scan(&issueKeys, &missingKeys, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("lock the owed %s of %s: %w", row.key.kind, row.key.repo, err)
	}
	payload := IssueGitHubReadLandedEventPayload{Kind: row.key.kind, Repo: row.key.repo}
	wakes := make([]model.Event, 0, len(issueKeys))
	for index := range issueKeys {
		wakes = append(wakes, model.Event{
			IssueKey: &issueKeys[index], Type: GitHubReadLandedEventType, Actor: GitHubReadLandedEventActor, Payload: payload,
		})
	}
	if len(wakes) > 0 {
		if err := r.events.LockOwners(ctx, tx, wakes...); err != nil {
			return fmt.Errorf("lock the issues that owe the %s of %s: %w", row.key.kind, row.key.repo, err)
		}
	}
	stored := answerNone
	if answer != nil {
		if stored, err = answer(ctx, tx); err != nil {
			return err
		}
	}
	switch stored {
	case answerChanged:
		// Every issue the row holds wakes, missing or stale.
	case answerSame:
		// The same answer stood before: only the issues that found none wake.
		missing := make(map[string]bool, len(missingKeys))
		for _, key := range missingKeys {
			missing[key] = true
		}
		wakes = slices.DeleteFunc(wakes, func(wake model.Event) bool { return !missing[*wake.IssueKey] })
	case answerNone:
		wakes = nil
	}
	woken := make([]string, len(wakes))
	for index, wake := range wakes {
		woken[index] = *wake.IssueKey
	}
	if len(woken) > 0 {
		existing, err := existingIssues(ctx, tx, woken)
		if err != nil {
			return err
		}
		wakes = slices.DeleteFunc(wakes, func(wake model.Event) bool { return !existing[*wake.IssueKey] })
		woken = slices.DeleteFunc(woken, func(key string) bool { return !existing[key] })
	}
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		switch {
		case revision == row.revision:
			batch.Queue("delete the owed read", `
				delete from comparison_reads_owed
				where kind = $1 and repo = $2 and ref = $3 and sha = $4 and number = $5 and revision = $6
			`, row.key.kind, row.key.repo, row.key.ref, row.key.sha, row.key.number, row.revision)
		case len(woken) > 0:
			batch.Queue("hold the issues the owed read woke as stale", `
				update comparison_reads_owed
				set missing_issue_keys = array(
					select k.key from unnest(missing_issue_keys) with ordinality as k(key, at)
					where k.key <> all ($6::text[])
					order by k.at)
				where kind = $1 and repo = $2 and ref = $3 and sha = $4 and number = $5 and missing_issue_keys && $6::text[]
			`, row.key.kind, row.key.repo, row.key.ref, row.key.sha, row.key.number, woken)
		}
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

// countOwedReads is how many rows comparison_reads_owed holds, and how many of them are owed reads
// of a commit's pull requests: the count a deploy watches fall to zero, since a check whose results
// sit at commits no stored head names reads unknown until those commits are read.
func countOwedReads(ctx context.Context, q store.Queryer) (rows, commitPulls int64, err error) {
	if err := q.QueryRow(ctx, `
		select count(*), count(*) filter (where kind = $1) from comparison_reads_owed
	`, string(OwedCommitPulls)).Scan(&rows, &commitPulls); err != nil {
		return 0, 0, fmt.Errorf("count the owed GitHub reads: %w", err)
	}
	return rows, commitPulls, nil
}
