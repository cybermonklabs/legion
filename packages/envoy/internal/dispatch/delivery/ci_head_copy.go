package delivery

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CIHeadAskAgainAfter is how long the backfill waits after its ask of intake for a head before it
// asks for it again: intake answers asynchronously, and the hour bounds the asks for one missing
// head to 24 a day. The listing's order writes it as the literal interval '1 hour'
// (ciHeadsToAskDue), as does the index ci_heads_unheld that serves the order: the two must stay
// equal.
const CIHeadAskAgainAfter = time.Hour

// CIHeadLateAfter is how long an enrolled head waits for its first revision before
// CIBackfillCounts counts it as waiting (CIHeadCounts.Waiting).
const CIHeadLateAfter = time.Hour

// CIHead is one head of the copy, its key in every table of the copy: a repository's name,
// lower-cased, and a head SHA as GitHub writes it. CIHeadOf makes one.
type CIHead struct {
	Repo    string
	HeadSHA string
}

// CIHeadOf is the copy's key of sha in repo: repo lower-cased, since GitHub compares owner and
// repository names without case, and sha as given.
func CIHeadOf(repo, sha string) CIHead {
	return CIHead{Repo: strings.ToLower(repo), HeadSHA: sha}
}

// CopiedCheck is one check run of a head as the copy holds it: the contract's run, keyed in its
// head by its App id and check-run id (AppID, ID), and the number of the revision that wrote the
// row. A check-suite id of 0, a zero start or completion time and a nil read point are each stored
// null; a text field GitHub leaves empty is "". The copy stores no Held, so a run it reads back is
// never held: every run the consumer writes comes from a revision the contract admits
// (cievidence.DecodeRevision), which carries no held run.
type CopiedCheck struct {
	cievidence.CheckRun
	Revision int64
}

// CopiedStatus is one commit status of a head as the copy holds it: the contract's status, the
// newest of its context by the order the consumer applies, and the number of the revision that
// wrote the row. A creator id of 0 is stored null.
type CopiedStatus struct {
	cievidence.Status
	Revision int64
}

// CopiedHead is what the copy holds of one head. Known is whether it has the head's row: a
// revision made it, or a results read enrolled it. Held is whether a revision of the head has been
// applied, so a head that is Known and not Held is one intake has sent nothing of, a gap of the
// copy, where a Held head with no check of a name is one on which intake holds no run of that name.
// Revision, Settled and Complete are the newest applied revision's, and Checks are the head's
// checks the read asked for, by name, App id and check-run id: those of the names
// ReadCIHeadCopies is given, or every check ReadCIHead reads.
type CopiedHead struct {
	Known, Held       bool
	Revision          int64
	Settled, Complete bool
	Checks            []CopiedCheck
}

// ciHeadCopyColumns is what a read of the copy answers of one head's row h of ci_heads and of one
// check c of it: whether the copy has the row and holds a revision of it, the revision and its two
// flags, whether the row holds a check, and the check's 18 columns (ciCheckRow), each column of a
// row the join found none of coalesced, in the order ciHeadCopyRow scans them.
const ciHeadCopyColumns = `h.repo is not null, h.revision is not null, coalesce(h.revision, 0),
		coalesce(h.settled, false), coalesce(h.complete, false), c.repo is not null,
		coalesce(c.app_id, 0), coalesce(c.check_run_id, 0), coalesce(c.app_slug, ''),
		coalesce(c.check_suite_id, 0), coalesce(c.workflow_event, ''), coalesce(c.name, ''),
		coalesce(c.status, ''), coalesce(c.conclusion, ''), c.started_at, c.completed_at,
		coalesce(c.url, ''), coalesce(c.output_title, ''), coalesce(c.output_summary, ''),
		coalesce(c.unresolved, false), coalesce(c.seq, 0), c.read_boundary, c.read_at, coalesce(c.revision, 0)`

// readCIHeadCopiesStatement answers one row for each head of $1 and $2, joined to its row of
// ci_heads and to each of its checks whose name $3 holds, through ci_head_checks_name, the checks
// by name, App id and check-run id: a head with no row or no such check answers one row whose
// check columns are null.
const readCIHeadCopiesStatement = `
	select want.repo, want.head_sha, ` + ciHeadCopyColumns + `
	from unnest($1::text[], $2::text[]) as want(repo, head_sha)
	left join ci_heads h on h.repo = want.repo and h.head_sha = want.head_sha
	left join ci_head_checks c on c.repo = want.repo and c.head_sha = want.head_sha and c.name = any($3::text[])
	order by c.name, c.app_id, c.check_run_id`

// readCIHeadStatement answers the row of ci_heads of the head $1, $2 with the time of its newest
// revision, joined to every check and every status the copy holds of it: each part of the
// two-row series part(n) joins one table alone, n 1 the checks by name, App id and check-run id
// and n 2 the statuses by context, so a head of c checks and s statuses answers at most c+s rows,
// never c×s, and a part with none answers one row whose columns of that table are null. A
// status's description is not read.
const readCIHeadStatement = `
	select ` + ciHeadCopyColumns + `, h.revision_at, s.repo is not null,
		coalesce(s.context, ''), coalesce(s.state, ''), coalesce(s.target_url, ''), s.created_at,
		coalesce(s.creator_login, ''), coalesce(s.creator_id, 0), coalesce(s.revision, 0)
	from (values ($1::text, $2::text)) as want(repo, head_sha)
	left join ci_heads h on h.repo = want.repo and h.head_sha = want.head_sha
	cross join (values (1), (2)) as part(n)
	left join ci_head_checks c on part.n = 1 and c.repo = want.repo and c.head_sha = want.head_sha
	left join ci_head_statuses s on part.n = 2 and s.repo = want.repo and s.head_sha = want.head_sha
	order by part.n, c.name, c.app_id, c.check_run_id, s.context`

// ciHeadCopyRow is one row a read of the copy answers in ciHeadCopyColumns: what the copy holds of
// the head, and one check of it where hasCheck.
type ciHeadCopyRow struct {
	head     CopiedHead
	hasCheck bool
	check    ciCheckRow
}

func (r *ciHeadCopyRow) targets() []any {
	h := &r.head
	return append([]any{&h.Known, &h.Held, &h.Revision, &h.Settled, &h.Complete, &r.hasCheck}, r.check.targets()...)
}

// add is held, what the earlier rows of the head read, with this row's head and its check.
func (r *ciHeadCopyRow) add(held CopiedHead) CopiedHead {
	head := r.head
	head.Checks = held.Checks
	if r.hasCheck {
		head.Checks = append(head.Checks, r.check.copied())
	}
	return head
}

// ReadCIHeadCopies reads, in one statement, what the copy holds of each of heads and of their
// checks named in names. It answers every head given, a head the copy has no row of as the zero
// CopiedHead; a head given twice is read once.
func ReadCIHeadCopies(ctx context.Context, q store.Queryer, heads []CIHead, names []string) (map[CIHead]CopiedHead, error) {
	copies := make(map[CIHead]CopiedHead, len(heads))
	repos := make([]string, 0, len(heads))
	shas := make([]string, 0, len(heads))
	for _, head := range heads {
		if _, seen := copies[head]; seen {
			continue
		}
		copies[head] = CopiedHead{}
		repos = append(repos, head.Repo)
		shas = append(shas, head.HeadSHA)
	}
	if len(repos) == 0 {
		return copies, nil
	}
	rows, err := q.Query(ctx, readCIHeadCopiesStatement, repos, shas, names)
	if err != nil {
		return nil, fmt.Errorf("read the copy of %d CI heads: %w", len(repos), err)
	}
	defer rows.Close()
	var (
		head CIHead
		row  ciHeadCopyRow
	)
	targets := append([]any{&head.Repo, &head.HeadSHA}, row.targets()...)
	for rows.Next() {
		if err := rows.Scan(targets...); err != nil {
			return nil, fmt.Errorf("read the copy of %d CI heads: %w", len(repos), err)
		}
		copies[head] = row.add(copies[head])
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the copy of %d CI heads: %w", len(repos), err)
	}
	return copies, nil
}

// WholeCopiedHead is what ReadCIHead reads of one head: what the copy holds of it with every check,
// whatever its name; the time of its newest applied revision, the zero time where it holds none;
// and every status, the newest of each context, by context, with no description.
type WholeCopiedHead struct {
	CopiedHead
	RevisionAt time.Time
	Statuses   []CopiedStatus
}

// ReadCIHead reads what the copy holds of head, every check and every status of it, in one
// statement: a revision commits the head's row, its checks and its statuses in one transaction
// (ApplyCIHeadRevision), and one statement reads one snapshot, so the checks and statuses are those
// the revision the row names left. A head the copy has no row of is the zero WholeCopiedHead.
func ReadCIHead(ctx context.Context, q store.Queryer, head CIHead) (WholeCopiedHead, error) {
	rows, err := q.Query(ctx, readCIHeadStatement, head.Repo, head.HeadSHA)
	if err != nil {
		return WholeCopiedHead{}, fmt.Errorf("read the copy of CI head %s@%s: %w", head.Repo, head.HeadSHA, err)
	}
	defer rows.Close()
	var (
		whole      WholeCopiedHead
		row        ciHeadCopyRow
		revisionAt pgtype.Timestamptz
		hasStatus  bool
		status     CopiedStatus
		createdAt  pgtype.Timestamptz
	)
	targets := append(row.targets(), &revisionAt, &hasStatus, &status.Context, &status.State, &status.TargetURL,
		&createdAt, &status.CreatorLogin, &status.CreatorID, &status.Revision)
	for rows.Next() {
		if err := rows.Scan(targets...); err != nil {
			return WholeCopiedHead{}, fmt.Errorf("read the copy of CI head %s@%s: %w", head.Repo, head.HeadSHA, err)
		}
		whole.CopiedHead, whole.RevisionAt = row.add(whole.CopiedHead), revisionAt.Time
		if hasStatus {
			status.CreatedAt = createdAt.Time
			whole.Statuses = append(whole.Statuses, status)
		}
	}
	if err := rows.Err(); err != nil {
		return WholeCopiedHead{}, fmt.Errorf("read the copy of CI head %s@%s: %w", head.Repo, head.HeadSHA, err)
	}
	return whole, nil
}

// CIParityRow is one difference a results read found between its CI answer from GitHub and the
// answer from the copy, for the check block CheckBlockID of the issue IssueKey at Head: Field names
// the compared field, or the comparison's outcome where the copy could not be compared, and
// CopyValue and GitHubValue are the two values. The issue, the block, the head and the field are
// its key in ci_parity_mismatches.
type CIParityRow struct {
	IssueKey, CheckBlockID string
	Head                   CIHead
	Field                  string
	CopyValue, GitHubValue string
}

// compareCIParityKeys orders two rows by their key, the order RecordCIParity writes them in.
func compareCIParityKeys(a, b CIParityRow) int {
	return cmp.Or(strings.Compare(a.IssueKey, b.IssueKey), strings.Compare(a.CheckBlockID, b.CheckBlockID),
		strings.Compare(a.Head.Repo, b.Head.Repo), strings.Compare(a.Head.HeadSHA, b.Head.HeadSHA),
		strings.Compare(a.Field, b.Field))
}

func compareCIHeads(a, b CIHead) int {
	return cmp.Or(strings.Compare(a.Repo, b.Repo), strings.Compare(a.HeadSHA, b.HeadSHA))
}

// recordCIParityStatement upserts each row of $1..$7 into ci_parity_mismatches at $8, in the
// order of the arrays: a new key with count 1, count_at_change 1, and first and last seen at $8; a
// key already there with its two values, last seen at $8, count + 1, and count_at_change set to
// that new count where the values differ from the row's, else kept. It answers the ordinal of each
// row whose new count equals its count_at_change: a key that was new, or whose values changed. The
// update compares the row it locked, the newest committed version, not the statement's snapshot,
// so of two writers of one key at once the second, which waits for the first's commit, compares
// its values with the first's. The count of the change is a column because the upsert can answer
// the values it replaced (RETURNING old) only from PostgreSQL 18.
const recordCIParityStatement = `
	with given as (
		select * from unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::text[])
			with ordinality as g(issue_key, check_block_id, repo, head_sha, field, copy_value, github_value, n)
	), written as (
		insert into ci_parity_mismatches as m
			(issue_key, check_block_id, repo, head_sha, field, copy_value, github_value, first_seen, last_seen, count, count_at_change)
		select issue_key, check_block_id, repo, head_sha, field, copy_value, github_value, $8::timestamptz, $8::timestamptz, 1, 1
		from given order by n
		on conflict (issue_key, check_block_id, repo, head_sha, field) do update set
			copy_value = excluded.copy_value, github_value = excluded.github_value,
			last_seen = excluded.last_seen, count = m.count + 1,
			count_at_change = case
				when (m.copy_value, m.github_value) is distinct from (excluded.copy_value, excluded.github_value) then m.count + 1
				else m.count_at_change
			end
		returning m.issue_key, m.check_block_id, m.repo, m.head_sha, m.field, m.count, m.count_at_change
	)
	select g.n from written w
	join given g using (issue_key, check_block_id, repo, head_sha, field)
	where w.count = w.count_at_change
	order by g.n`

// enrollCIHeadsStatement makes the row of each head of $1 and $2 that the copy has none of,
// enrolled at $3, in the order of the arrays, and leaves each row that exists as it is.
const enrollCIHeadsStatement = `
	insert into ci_heads (repo, head_sha, enrolled_at)
	select repo, head_sha, $3::timestamptz from unnest($1::text[], $2::text[]) with ordinality as h(repo, head_sha, n)
	order by n
	on conflict (repo, head_sha) do nothing`

// RecordCIParity records what one results read found at now, on pool in one implicit
// transaction of at most two statements: each of rows in ci_parity_mismatches
// (recordCIParityStatement), and each of enroll, the heads the copy holds no revision of, in
// ci_heads (enrollCIHeadsStatement), each statement skipped where its list is empty. It answers
// the rows whose key was new, or whose values differ from those the key's row held when this
// write took its lock, in the order of their keys, so the caller logs one line for each: of two
// reads that record one key's same values at once, the one that waited for the other's commit
// does not answer the key. A key given twice is written once, with its last values, and a head
// given twice is enrolled once. Each statement writes its rows in the order of their keys, so two
// reads that record the same keys at once wait for each other in one order and never deadlock.
// Its input is the rows and heads of one read.
func RecordCIParity(ctx context.Context, pool *store.Pool, rows []CIParityRow, enroll []CIHead, now time.Time) ([]CIParityRow, error) {
	rows = slices.Clone(rows)
	slices.SortStableFunc(rows, compareCIParityKeys)
	rows = lastOfEachKey(rows)
	enroll = slices.Clone(enroll)
	slices.SortFunc(enroll, compareCIHeads)
	enroll = slices.Compact(enroll)
	if len(rows) == 0 && len(enroll) == 0 {
		return nil, nil
	}
	batch := &pgx.Batch{}
	var answered []CIParityRow
	if len(rows) > 0 {
		columns := [7][]string{}
		for i := range columns {
			columns[i] = make([]string, len(rows))
		}
		for i, row := range rows {
			columns[0][i], columns[1][i], columns[2][i], columns[3][i] = row.IssueKey, row.CheckBlockID, row.Head.Repo, row.Head.HeadSHA
			columns[4][i], columns[5][i], columns[6][i] = row.Field, row.CopyValue, row.GitHubValue
		}
		batch.Queue(recordCIParityStatement, columns[0], columns[1], columns[2], columns[3], columns[4], columns[5], columns[6], now).
			Query(func(result pgx.Rows) error {
				for result.Next() {
					var n int
					if err := result.Scan(&n); err != nil {
						return fmt.Errorf("upsert the mismatches: %w", err)
					}
					answered = append(answered, rows[n-1])
				}
				if err := result.Err(); err != nil {
					return fmt.Errorf("upsert the mismatches: %w", err)
				}
				return nil
			})
	}
	if len(enroll) > 0 {
		repos, shas := ciHeadColumns(enroll)
		store.QueueExec(batch, "enroll the heads", enrollCIHeadsStatement, repos, shas, now)
	}
	// A batch sent on the pool runs as one implicit transaction: pgx sends one Sync after its
	// statements, and neither of them ends a transaction.
	if err := pool.SendBatch(ctx, batch).Close(); err != nil {
		return nil, fmt.Errorf("record a results read's CI parity, %d mismatches and %d heads: %w", len(rows), len(enroll), err)
	}
	return answered, nil
}

// lastOfEachKey is rows, sorted by key with each key's rows in their given order, with the last
// row of each key alone.
func lastOfEachKey(rows []CIParityRow) []CIParityRow {
	kept := rows[:0]
	for i, row := range rows {
		if i+1 < len(rows) && compareCIParityKeys(row, rows[i+1]) == 0 {
			continue
		}
		kept = append(kept, row)
	}
	return kept
}

func ciHeadColumns(heads []CIHead) (repos, shas []string) {
	repos, shas = make([]string, len(heads)), make([]string, len(heads))
	for i, head := range heads {
		repos[i], shas[i] = head.Repo, head.HeadSHA
	}
	return repos, shas
}

// CIHeadRevision is the part of one of intake's revisions that the copy stores of its head: its
// number, which rises for the head, its two flags, its time, and the head's checks and statuses as
// the revision holds them. RevisionAt is stored as the time of the head's newest revision.
type CIHeadRevision struct {
	Head              CIHead
	Revision          int64
	Settled, Complete bool
	RevisionAt        time.Time
	Checks            []CopiedCheck
	Statuses          []CopiedStatus
}

// CIHeadApplied is what ApplyCIHeadRevision did with one revision. Applied is whether it wrote
// the revision; First, whether the head held no revision before it; and AskedAt, the time of the
// backfill's last ask of intake for the head, nil where the backfill never asked for it. First and
// AskedAt are set only where Applied is.
type CIHeadApplied struct {
	Applied bool
	First   bool
	AskedAt *time.Time
}

// insertCIHeadStatement makes the head's row where the copy has none, so that lockCIHeadStatement
// has a row to lock. Of two consumers that make one head's row at once, the second waits for the
// first's commit and then makes nothing.
const insertCIHeadStatement = `insert into ci_heads (repo, head_sha) values ($1, $2) on conflict (repo, head_sha) do nothing`

// lockCIHeadStatement is ApplyCIHeadRevision's locked read of the head's stored revision: it
// takes the head's row for update, so two processes apply two revisions of one head one after the
// other, and every write of the head's checks and statuses waits for it. A test that holds a
// consumer after this read matches its text with a tracer (ci_head_checks_test.go's
// holdAfterCIHeadLock).
const lockCIHeadStatement = `select revision, asked_at from ci_heads where repo = $1 and head_sha = $2 for update`

const storedCIChecksStatement = `
	select app_id, check_run_id, app_slug, coalesce(check_suite_id, 0), workflow_event, name, status, conclusion,
		started_at, completed_at, url, output_title, output_summary, unresolved, seq, read_boundary, read_at, revision
	from ci_head_checks where repo = $1 and head_sha = $2`

const storedCIStatusesStatement = `
	select context, state, target_url, description, created_at, status_id, creator_login, coalesce(creator_id, 0), revision
	from ci_head_statuses where repo = $1 and head_sha = $2`

const writeCIHeadStatement = `
	update ci_heads set revision = $3, settled = $4, complete = $5, revision_at = $6
	where repo = $1 and head_sha = $2`

// writeCIChecksStatement writes each check of $3..$19 of the head $1, $2 as revision $20's: a
// check-suite id of 0 as null, and a read point whose boundary and time are null as none.
const writeCIChecksStatement = `
	insert into ci_head_checks (repo, head_sha, app_id, check_run_id, app_slug, check_suite_id, workflow_event,
		name, status, conclusion, started_at, completed_at, url, output_title, output_summary, unresolved,
		seq, read_boundary, read_at, revision)
	select $1::text, $2::text, c.app_id, c.check_run_id, c.app_slug, nullif(c.check_suite_id, 0), c.workflow_event,
		c.name, c.status, c.conclusion, c.started_at, c.completed_at, c.url, c.output_title, c.output_summary,
		c.unresolved, c.seq, c.read_boundary, c.read_at, $20::bigint
	from unnest($3::bigint[], $4::bigint[], $5::text[], $6::bigint[], $7::text[], $8::text[], $9::text[],
		$10::text[], $11::timestamptz[], $12::timestamptz[], $13::text[], $14::text[], $15::text[], $16::boolean[],
		$17::bigint[], $18::bigint[], $19::timestamptz[])
		as c(app_id, check_run_id, app_slug, check_suite_id, workflow_event, name, status, conclusion,
			started_at, completed_at, url, output_title, output_summary, unresolved, seq, read_boundary, read_at)
	on conflict (repo, head_sha, app_id, check_run_id) do update set
		app_slug = excluded.app_slug, check_suite_id = excluded.check_suite_id,
		workflow_event = excluded.workflow_event, name = excluded.name, status = excluded.status,
		conclusion = excluded.conclusion, started_at = excluded.started_at, completed_at = excluded.completed_at,
		url = excluded.url, output_title = excluded.output_title, output_summary = excluded.output_summary,
		unresolved = excluded.unresolved, seq = excluded.seq, read_boundary = excluded.read_boundary,
		read_at = excluded.read_at, revision = excluded.revision`

// writeCIStatusesStatement writes each status of $3..$10 of the head $1, $2 as revision $11's: a
// creator id of 0 as null.
const writeCIStatusesStatement = `
	insert into ci_head_statuses (repo, head_sha, context, state, target_url, description, created_at, status_id,
		creator_login, creator_id, revision)
	select $1::text, $2::text, s.context, s.state, s.target_url, s.description, s.created_at, s.status_id,
		s.creator_login, nullif(s.creator_id, 0), $11::bigint
	from unnest($3::text[], $4::text[], $5::text[], $6::text[], $7::timestamptz[], $8::bigint[], $9::text[], $10::bigint[])
		as s(context, state, target_url, description, created_at, status_id, creator_login, creator_id)
	on conflict (repo, head_sha, context) do update set
		state = excluded.state, target_url = excluded.target_url, description = excluded.description,
		created_at = excluded.created_at, status_id = excluded.status_id, creator_login = excluded.creator_login,
		creator_id = excluded.creator_id, revision = excluded.revision`

type ciCheckKey struct{ appID, checkRunID int64 }

// CIToWrite decides what the copy writes of incoming, an observation of one key of a head (a check
// run, or a status context), against stored, the one the copy holds of that key: the row to write,
// and whether to write it. The revisions' consumer passes intake's contract's order as one
// (ciCheckByContract, ciStatusByContract), so the copy holds no order rule of its own.
type CIToWrite[T any] func(stored, incoming T) (T, bool)

// ApplyCIHeadRevision writes rev in tx, the caller's transaction, which it leaves open. It takes
// the lock of the head's row first (insertCIHeadStatement, then lockCIHeadStatement), and writes
// nothing where the head's stored revision is at or above rev.Revision. Else it sets the head row
// to rev, and writes each check of rev, keyed by its App id and check-run id, and each status,
// keyed by its context: one the copy holds none of its key of as rev holds it, and one it holds a
// row of as checkToWrite(stored, incoming) or statusToWrite(stored, incoming) decides. The caller
// passes the contract's order as the two decisions, so the copy keeps no order rule of its own,
// and a revision the contract admits (cievidence.DecodeRevision), which holds each key once and no
// held run: the write of a key rev holds twice fails, and a held run would be stored as known, as
// the copy stores no Held. Each row written records rev.Revision, the Revision that incoming
// carries when it is decided on, whatever the caller set. A check or a status the copy holds that
// rev leaves out stays.
//
// The locked read, the reads of the stored checks and statuses, and the writes are two round
// trips: the reads run after the lock in one batch, so they read what the previous holder of the
// lock committed.
func ApplyCIHeadRevision(ctx context.Context, tx pgx.Tx, rev CIHeadRevision, checkToWrite CIToWrite[CopiedCheck], statusToWrite CIToWrite[CopiedStatus]) (CIHeadApplied, error) {
	head := rev.Head
	var (
		storedRevision *int64
		askedAt        *time.Time
		storedChecks   = map[ciCheckKey]CopiedCheck{}
		storedStatuses = map[string]CopiedStatus{}
	)
	reads := &pgx.Batch{}
	store.QueueExec(reads, "make the head's row", insertCIHeadStatement, head.Repo, head.HeadSHA)
	reads.Queue(lockCIHeadStatement, head.Repo, head.HeadSHA).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(&storedRevision, &askedAt); err != nil {
			return fmt.Errorf("lock the head's row: %w", err)
		}
		return nil
	})
	reads.Queue(storedCIChecksStatement, head.Repo, head.HeadSHA).Query(func(rows pgx.Rows) error {
		var row ciCheckRow
		targets := row.targets()
		for rows.Next() {
			if err := rows.Scan(targets...); err != nil {
				return fmt.Errorf("read the head's stored checks: %w", err)
			}
			check := row.copied()
			storedChecks[ciCheckKey{check.AppID, check.ID}] = check
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read the head's stored checks: %w", err)
		}
		return nil
	})
	reads.Queue(storedCIStatusesStatement, head.Repo, head.HeadSHA).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var status CopiedStatus
			if err := rows.Scan(&status.Context, &status.State, &status.TargetURL, &status.Description, &status.CreatedAt,
				&status.ID, &status.CreatorLogin, &status.CreatorID, &status.Revision); err != nil {
				return fmt.Errorf("read the head's stored statuses: %w", err)
			}
			storedStatuses[status.Context] = status
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read the head's stored statuses: %w", err)
		}
		return nil
	})
	if err := tx.SendBatch(ctx, reads).Close(); err != nil {
		return CIHeadApplied{}, fmt.Errorf("apply revision %d of CI head %s@%s: %w", rev.Revision, head.Repo, head.HeadSHA, err)
	}
	if storedRevision != nil && *storedRevision >= rev.Revision {
		return CIHeadApplied{}, nil
	}

	checks := toWriteOfEachKey(rev.Checks, rev.Revision, func(c CopiedCheck) ciCheckKey { return ciCheckKey{c.AppID, c.ID} },
		func(c *CopiedCheck, revision int64) { c.Revision = revision }, storedChecks, checkToWrite)
	statuses := toWriteOfEachKey(rev.Statuses, rev.Revision, func(s CopiedStatus) string { return s.Context },
		func(s *CopiedStatus, revision int64) { s.Revision = revision }, storedStatuses, statusToWrite)

	writes := &pgx.Batch{}
	store.QueueExec(writes, "write the head's row", writeCIHeadStatement,
		head.Repo, head.HeadSHA, rev.Revision, rev.Settled, rev.Complete, rev.RevisionAt)
	if len(checks) > 0 {
		queueCIChecksWrite(writes, rev, checks)
	}
	if len(statuses) > 0 {
		queueCIStatusesWrite(writes, rev, statuses)
	}
	if err := tx.SendBatch(ctx, writes).Close(); err != nil {
		return CIHeadApplied{}, fmt.Errorf("apply revision %d of CI head %s@%s: %w", rev.Revision, head.Repo, head.HeadSHA, err)
	}
	return CIHeadApplied{Applied: true, First: storedRevision == nil, AskedAt: askedAt}, nil
}

// toWriteOfEachKey is the observations of incoming that the copy writes, each with its revision
// set to revision: one of a key stored holds none of as it is, and one of a key stored holds a row
// of as toWrite(stored, observation) gives it where that decides to write. incoming holds each key
// once (ApplyCIHeadRevision), so no two of its observations are compared.
func toWriteOfEachKey[T any, K comparable](incoming []T, revision int64, key func(T) K, setRevision func(*T, int64), stored map[K]T, toWrite CIToWrite[T]) []T {
	written := make([]T, 0, len(incoming))
	for _, observation := range incoming {
		setRevision(&observation, revision)
		if held, found := stored[key(observation)]; found {
			kept, write := toWrite(held, observation)
			if !write {
				continue
			}
			observation = kept
		}
		written = append(written, observation)
	}
	return written
}

func queueCIChecksWrite(batch *pgx.Batch, rev CIHeadRevision, checks []CopiedCheck) {
	n := len(checks)
	appIDs, runIDs, suiteIDs := make([]int64, n), make([]int64, n), make([]int64, n)
	slugs, events, names := make([]string, n), make([]string, n), make([]string, n)
	statuses, conclusions := make([]string, n), make([]string, n)
	started, completed := make([]pgtype.Timestamptz, n), make([]pgtype.Timestamptz, n)
	urls, titles, summaries := make([]string, n), make([]string, n), make([]string, n)
	unresolved := make([]bool, n)
	seqs, boundaries, readAts := make([]int64, n), make([]pgtype.Int8, n), make([]pgtype.Timestamptz, n)
	for i, c := range checks {
		appIDs[i], runIDs[i], slugs[i], suiteIDs[i], events[i] = c.AppID, c.ID, c.AppSlug, c.CheckSuiteID, c.WorkflowEvent
		names[i], statuses[i], conclusions[i] = c.Name, string(c.Status), string(c.Conclusion)
		started[i], completed[i] = ciTime(c.StartedAt), ciTime(c.CompletedAt)
		urls[i], titles[i], summaries[i], unresolved[i] = c.URL, c.Output.Title, c.Output.Summary, c.Unresolved
		seqs[i] = int64(c.Seq)
		if c.Read != nil {
			boundaries[i] = pgtype.Int8{Int64: int64(c.Read.Boundary), Valid: true}
			readAts[i] = pgtype.Timestamptz{Time: c.Read.ReadAt, Valid: true}
		}
	}
	store.QueueExec(batch, "write the head's checks",
		writeCIChecksStatement, rev.Head.Repo, rev.Head.HeadSHA, appIDs, runIDs, slugs, suiteIDs, events, names, statuses,
		conclusions, started, completed, urls, titles, summaries, unresolved, seqs, boundaries, readAts, rev.Revision)
}

func queueCIStatusesWrite(batch *pgx.Batch, rev CIHeadRevision, statuses []CopiedStatus) {
	n := len(statuses)
	contexts, states, targets, descriptions := make([]string, n), make([]string, n), make([]string, n), make([]string, n)
	created, ids := make([]time.Time, n), make([]int64, n)
	logins, creators := make([]string, n), make([]int64, n)
	for i, s := range statuses {
		contexts[i], states[i], targets[i], descriptions[i] = s.Context, string(s.State), s.TargetURL, s.Description
		created[i], ids[i], logins[i], creators[i] = s.CreatedAt, s.ID, s.CreatorLogin, s.CreatorID
	}
	store.QueueExec(batch, "write the head's statuses",
		writeCIStatusesStatement, rev.Head.Repo, rev.Head.HeadSHA, contexts, states, targets, descriptions, created, ids,
		logins, creators, rev.Revision)
}

func ciTime(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t, Valid: !t.IsZero()}
}

// ciReadPointOf is the read point a check of the copy stores as boundary and readAt, nil where
// both are null: an observation no read answer gave (the table's check holds the two null
// together).
func ciReadPointOf(boundary pgtype.Int8, readAt pgtype.Timestamptz) *cievidence.ReadPoint {
	if !boundary.Valid {
		return nil
	}
	return &cievidence.ReadPoint{Boundary: uint64(boundary.Int64), ReadAt: readAt.Time}
}

// ciCheckRow is one check of the copy as a statement answers its 18 columns, in the order of
// storedCIChecksStatement and of the check columns of ciHeadCopyColumns: the scan's
// targets (targets), and the check they hold once a row is scanned into them (copied).
type ciCheckRow struct {
	check              CopiedCheck
	started, completed pgtype.Timestamptz
	seq                int64
	boundary           pgtype.Int8
	readAt             pgtype.Timestamptz
}

func (r *ciCheckRow) targets() []any {
	c := &r.check
	return []any{&c.AppID, &c.ID, &c.AppSlug, &c.CheckSuiteID, &c.WorkflowEvent, &c.Name, &c.Status,
		&c.Conclusion, &r.started, &r.completed, &c.URL, &c.Output.Title, &c.Output.Summary, &c.Unresolved, &r.seq,
		&r.boundary, &r.readAt, &c.Revision}
}

func (r *ciCheckRow) copied() CopiedCheck {
	check := r.check
	check.StartedAt, check.CompletedAt = r.started.Time, r.completed.Time
	check.Seq, check.Read = uint64(r.seq), ciReadPointOf(r.boundary, r.readAt)
	return check
}

// ciHeadsToAskDue is the moment a head became due for an ask, in UTC: a head never asked is due
// from its enrollment, and a head asked before is due CIHeadAskAgainAfter, written as a literal
// interval, after its last ask. It is the first column of the index ci_heads_unheld (migration
// 20261209213309_ci_head_checks) word for word, as the planner reads an order from an index only
// where the order's expression is the index's. An index holds only an immutable expression:
// timezone('UTC', timestamptz) and a timestamp plus an interval are, where a timestamptz plus an
// interval is not, as its days follow the session's time zone.
const ciHeadsToAskDue = `coalesce((asked_at at time zone 'UTC') + interval '1 hour', enrolled_at at time zone 'UTC')`

// ciHeadsToAskStatement lists up to $2 enrolled heads that hold no revision and that the backfill
// has not asked for since $1, in the order each became due (ciHeadsToAskDue), the oldest first,
// and by repository and head SHA where two became due at once. A head so waits only for the heads
// that became due before it, and the backlog ahead of it divided by ciHeadAsksAPass bounds the
// passes it waits, the passes that hold it back for budget aside. The heads never asked first by
// repository and SHA would let newer heads that sort earlier pass over an older head at every
// pass; the heads never asked first by enrollment would leave a head intake did not answer behind
// every new head while new heads come faster than ciHeadAsksAPass a pass. The index
// ci_heads_unheld, partial on the heads that hold no revision, holds them in that order, so a page
// reads its heads off the index in order and sorts none.
const ciHeadsToAskStatement = `
	select repo, head_sha, ` + ciHeadsToAskDue + ` from ci_heads
	where revision is null and enrolled_at is not null and (asked_at is null or asked_at < $1)
	order by ` + ciHeadsToAskDue + `, repo, head_sha
	limit $2`

// ciHeadsToAskAfterStatement is ciHeadsToAskStatement after a page's end (CIHeadAskCursor): it
// lists only the heads after the head of repository $4 and SHA $5, due at $3, in that order. The
// cursor compares the row of the index's three columns, so the index scan starts at it rather than
// reading every head before it.
const ciHeadsToAskAfterStatement = `
	select repo, head_sha, ` + ciHeadsToAskDue + ` from ci_heads
	where revision is null and enrolled_at is not null and (asked_at is null or asked_at < $1)
		and (` + ciHeadsToAskDue + `, repo, head_sha) > ($3::timestamp, $4::text, $5::text)
	order by ` + ciHeadsToAskDue + `, repo, head_sha
	limit $2`

// CIHeadAskCursor is where a page of CIHeadsToAsk ended, for the page after it: the last head the
// page listed and the time it became due, in UTC (ciHeadsToAskDue). The zero value is the start of
// the list.
type CIHeadAskCursor struct {
	last *CIHead
	due  time.Time
}

// CIHeadsToAsk lists up to limit heads the backfill asks intake for at now, after the page that
// ended at after: each enrolled head that holds no revision, at any age, that it has not asked
// for within CIHeadAskAgainAfter before now, the head due longest first (ciHeadsToAskStatement,
// and ciHeadsToAskAfterStatement after a page). It answers the cursor of the page's end, which is
// after where the page is empty. A head that becomes due after a page and comes before its end in
// the order is left to the next pass, and none is listed twice.
func CIHeadsToAsk(ctx context.Context, q store.Queryer, now time.Time, after CIHeadAskCursor, limit int) ([]CIHead, CIHeadAskCursor, error) {
	statement, args := ciHeadsToAskStatement, []any{now.Add(-CIHeadAskAgainAfter), limit}
	if after.last != nil {
		statement, args = ciHeadsToAskAfterStatement, append(args, after.due, after.last.Repo, after.last.HeadSHA)
	}
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return nil, after, fmt.Errorf("list the CI heads to ask intake for: %w", err)
	}
	var (
		heads   []CIHead
		head    CIHead
		lastDue time.Time
	)
	if _, err := pgx.ForEachRow(rows, []any{&head.Repo, &head.HeadSHA, &lastDue}, func() error {
		heads = append(heads, head)
		return nil
	}); err != nil {
		return nil, after, fmt.Errorf("list the CI heads to ask intake for: %w", err)
	}
	if len(heads) == 0 {
		return nil, after, nil
	}
	return heads, CIHeadAskCursor{last: &heads[len(heads)-1], due: lastDue}, nil
}

// markCIHeadAsked records now before sending head's ask and returns its previous nullable
// asked_at in the same statement. The pool commits the write before the ask can reach intake.
func markCIHeadAsked(ctx context.Context, q dbWriter, head CIHead, now time.Time) (pgtype.Timestamptz, error) {
	var previous pgtype.Timestamptz
	if err := q.QueryRow(ctx, `
		update ci_heads as head set asked_at = $3
		from ci_heads as previous
		where head.repo = $1 and head.head_sha = $2
			and previous.repo = head.repo and previous.head_sha = head.head_sha
		returning previous.asked_at`, head.Repo, head.HeadSHA, now).Scan(&previous); err != nil {
		return previous, fmt.Errorf("record the ask of intake for CI head %s@%s: %w", head.Repo, head.HeadSHA, err)
	}
	return previous, nil
}

// restoreCIHeadAsk restores previous after a failed ask, only while head's asked_at is still
// this attempt's now. A newer ask keeps its timestamp, and previous can restore a null.
func restoreCIHeadAsk(ctx context.Context, q dbWriter, head CIHead, now time.Time, previous pgtype.Timestamptz) error {
	if _, err := q.Exec(ctx, `
		update ci_heads set asked_at = $4
		where repo = $1 and head_sha = $2 and asked_at = $3`, head.Repo, head.HeadSHA, now, previous); err != nil {
		return fmt.Errorf("restore the previous ask of intake for CI head %s@%s: %w", head.Repo, head.HeadSHA, err)
	}
	return nil
}

// CIHeadCounts are the copy's heads that a backfill pass logs: Enrolled, the heads a results read
// enrolled; Held, the heads that hold a revision; and Waiting, the enrolled heads that hold none
// and were enrolled more than CIHeadLateAfter before the count.
type CIHeadCounts struct {
	Enrolled, Held, Waiting int64
}

func CIBackfillCounts(ctx context.Context, q store.Queryer, now time.Time) (CIHeadCounts, error) {
	var counts CIHeadCounts
	if err := q.QueryRow(ctx, `
		select count(*) filter (where enrolled_at is not null),
			count(*) filter (where revision is not null),
			count(*) filter (where revision is null and enrolled_at < $1)
		from ci_heads`, now.Add(-CIHeadLateAfter)).Scan(&counts.Enrolled, &counts.Held, &counts.Waiting); err != nil {
		return CIHeadCounts{}, fmt.Errorf("count the CI heads of the copy: %w", err)
	}
	return counts, nil
}
