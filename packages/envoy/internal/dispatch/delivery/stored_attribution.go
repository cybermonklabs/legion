package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AttributePullRequests judges again, from the database alone, the issue of up to limit stored
// pull requests whose inputs have been read, those checked longest ago first: an issue that links
// a pull request, or one of the GitHub issues it cites, credits it here; one that no longer does,
// and one that has moved to another repository, uncredits it. Every row it reads is marked checked
// now, so the next pass takes the rows after it. Answers how many delivery rows' issue it changed.
//
// A pull request's issue is its head row's (pull_request_heads.issue_key): the row the issue page
// and the results read, and the one every issue.pull_request_attribution_changed is written from.
// The delivery row follows it. Each change of a pull request's issue this pass makes appends that
// event on the issue the pull request left and on the issue it reached, in the transaction that
// makes it, as a head write does (UpsertPullRequestHead), through broker; a nil broker writes the
// rows and appends nothing, as it does there. A pass that changes no issue appends nothing, and a
// move is appended once, on each issue it left and reached, however many rows of the pull request
// it writes. Of a stored row
// whose inputs are read (attributionInputsUnread: no read owed after an edit, and the trailer keys
// and the head repository stored):
//
//   - with a merged head row, its owner row moves the head row and itself to the verdict
//     (attributedTo, the verdict a head write gives) where the head row holds another issue,
//     whatever write left it, and the pull request's other rows take the head row's issue with no
//     event. An open pull request's head row is judged by its own events. The verdict holds
//     a fork's head to nobody by the stored head repository, as a read of GitHub does, so the two
//     never move one pull request back and forth;
//   - with any other head row a read of every source decided (attribution_complete), the delivery
//     row takes the head row's issue: the delivery row is the copy that fell behind, and the
//     pull request's issue does not change, so no event;
//   - with no head row (one stored before pull_request_heads existed, or one of a pull request
//     none of whose events reached Dispatch), the pull request's owner row (ownerRowJoin) is its
//     only record: the pass moves it to the verdict and appends the move, and the pull request's
//     other rows, which hold its repository in another spelling, take its issue with no event.
//     When a head row is written later, its move is from that issue (attributionBefore);
//   - with an open head row an incomplete write left, nothing: the head row keeps an issue no read
//     of every source chose, and its next complete read, or a move of this pass once it is merged,
//     decides it.
//
// Of a row whose inputs wait for a read, the pass writes nothing but its checked stamp. While an
// edit's re-read is owed the stored text is the old one, and the edit's own head write has judged
// the new one. A row stored before 20261215043907 holds no head repository, so the pass cannot
// tell a fork's head; the backfill reads it again (reconcileAttributionInputs), and the pass after
// that read judges it.
//
// The pass runs in slices of attributionSlice rows. A slice is judged by one statement on the
// pool, before the slice's transaction begins (attributionBatchQuery): the candidates of every row
// are collected first, then one repository walk resolves all of their issues together
// (refs.IssueRepoTerms over the slice's whole candidate list), then each row takes its own best
// held candidate. Resolving inside the lateral instead would pay for a recursive walk per row.
// Judging before BEGIN is as safe as judging inside the transaction: under READ COMMITTED each
// statement reads its own snapshot, so the judgement saw no more of the writes after it from inside
// the transaction, and the lock step reads again under its locks every fact of a row a write after
// the judgement can change (lockStoredPullRequests). The transaction then holds only the locks, the
// read again and the writes. In it, for each row the pass may write and every row of the same pull
// request, it tries the pull request's advisory lock (refs.PullRequestHeadLockKeyOf, which a head
// write tries first), takes the head rows in key order without waiting (skip locked), and reads the
// delivery rows again, with whether each follows a head row now; a delivery row written since the
// judgement read it (its updated_at moved: an edit's stale mark, a head write's copy, a re-read of
// its inputs), and one judged with no head row that follows one now, is judged at a later pass
// instead. Then it tries the owners of the moves' events (store.TryOwnerLocks), then takes the
// delivery rows it writes without waiting, which it reads once more, appends the events, moves the
// head rows, and writes the delivery rows in its last statement, which stamps only the rows it can
// take at once. A pull request any of whose locks another transaction holds - its advisory lock, a
// head row, an owner of its move or a delivery row it writes - writes nothing this pass but the
// checked stamp of its rows no transaction holds, and is logged at INFO (storedAttributionHeld); a
// later pass judges it. So no statement of the walk waits for a lock another transaction holds. A
// head write takes the advisory lock, its head row, the owners and then its delivery row in that
// order too, and RecordDeployedEvents its owner and then its delivery row.
func (a *Attributor) AttributePullRequests(ctx context.Context, pool *store.Pool, broker *events.Broker, limit int) (int64, error) {
	var changed int64
	var judgedRepos []string
	var judgedNumbers []int
	for len(judgedRepos) < limit {
		size := min(attributionSlice, limit-len(judgedRepos))
		judged, more, err := a.judgeStoredPullRequests(ctx, pool, size, judgedRepos, judgedNumbers)
		if err != nil {
			return changed, err
		}
		if len(judged) == 0 {
			break
		}
		written, err := writeStoredSlice(ctx, pool, broker, judged)
		changed += written
		if err != nil {
			return changed, err
		}
		if !more {
			break
		}
		for _, j := range judged {
			judgedRepos, judgedNumbers = append(judgedRepos, j.repo), append(judgedNumbers, j.number)
		}
	}
	return changed, nil
}

// attributionSlice is how many stored rows one statement of the walk judges and one transaction of
// it writes (AttributePullRequests). A transaction that moves every row of a slice appends two
// events and moves a head row for each, so the slice bounds both the judgement's statement and the
// transaction (TestEachSliceOfTheStoredAttributionWalkStaysWithinItsBound); one transaction over
// all AttributionResolveBatch rows of a pass could append 2,000 events.
const attributionSlice = 50

// writeStoredSlice is the transaction of one judged slice of AttributePullRequests: it locks what
// the slice may write, decides again what each row writes, and writes it, and answers how many
// delivery rows' issue it changed.
func writeStoredSlice(ctx context.Context, pool *store.Pool, broker *events.Broker, judged []storedJudgement) (int64, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return 0, fmt.Errorf("attribute stored pull requests: %w", err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	held := walkHeld{}
	if err := lockStoredPullRequests(ctx, tx, judged, held); err != nil {
		return 0, err
	}
	decideStoredWrites(judged)
	if broker != nil {
		if err := tryMoveOwners(ctx, tx, judged, held); err != nil {
			return 0, err
		}
	}
	if err := lockWrittenDeliveryRows(ctx, tx, judged, held); err != nil {
		return 0, err
	}
	var moved []model.Event
	if broker != nil {
		for i := range judged {
			moved = append(moved, judged[i].moveEvents()...)
		}
	}
	writes := storedWrites(judged)
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for i, event := range moved {
			if err := broker.QueueAppend(batch, event, func(written model.Event) { moved[i] = written }); err != nil {
				return fmt.Errorf("record a stored pull request's attribution move: %w", err)
			}
		}
		for _, j := range judged {
			if j.write == writeMoveHead {
				issue, source := j.verdict()
				batch.Queue("move the head row", moveStoredHeadRow, j.head.repo, j.number, issue, string(source))
			}
		}
		batch.Queue("write the stored rows", writeStoredRows,
			writes.repos, writes.numbers, writes.issues, writes.write, writes.readAt)
		return nil
	}); err != nil {
		return 0, fmt.Errorf("attribute stored pull requests: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("attribute stored pull requests: %w", err)
	}
	held.log()
	for _, event := range moved {
		broker.Publish(event)
	}
	return writes.changed, nil
}

// moveStoredHeadRow moves the head row $1#$2 to issue $3 by source $4, a row the slice's
// transaction holds (lockStoredPullRequests).
const moveStoredHeadRow = `update pull_request_heads set issue_key = $3, attribution_source = $4 where repo = $1 and number = $2`

// storedAttributionHeld is the line a slice of the walk of the stored pull requests logs at INFO
// where another transaction holds a lock of a pull request the slice would write (site
// attribute-pull-requests): the pass writes nothing of it but the checked stamp of its rows no
// transaction holds, and a later pass judges it. pull_requests names each and the lock held.
const storedAttributionHeld = "dispatch delivery: the walk of the stored pull requests found locks of pull requests held and left them for a later pass"

// walkHeld is the pull requests of a slice whose locks another transaction holds, keyed as
// one pull request's rows share a key (lower-cased repository and number), each with the lock held.
type walkHeld map[pullRequestKey]string

// leave records what held of j's pull request, and makes every row of that pull request in judged
// write nothing this pass.
func (h walkHeld) leave(judged []storedJudgement, j storedJudgement, what string) {
	key := pullRequestKey{strings.ToLower(j.repo), j.number}
	if _, seen := h[key]; !seen {
		h[key] = what
	}
	for i := range judged {
		if r := &judged[i]; strings.EqualFold(r.repo, j.repo) && r.number == j.number {
			r.locked, r.write = false, writeNothing
		}
	}
}

// log logs the held pull requests at INFO, once for the slice (storedAttributionHeld).
func (h walkHeld) log() {
	if len(h) == 0 {
		return
	}
	names := make([]string, 0, len(h))
	for key, what := range h {
		names = append(names, key.repo+"#"+strconv.Itoa(key.number)+": "+what)
	}
	slices.Sort(names)
	slog.Default().Info(storedAttributionHeld, "site", "attribute-pull-requests", "pull_requests", names)
}

// storedWrite is what the pass writes of one stored row (AttributePullRequests).
type storedWrite int

const (
	// writeNothing stamps the row checked and writes nothing else.
	writeNothing storedWrite = iota
	// writeMoveHead moves the head row and the delivery row to the verdict, with the move.
	writeMoveHead
	// writeFollow writes another row's issue to the delivery row, with no event: the head row's it
	// follows, or its pull request's owner row's, or the issue the owner row moves either to this
	// pass.
	writeFollow
	// writeMoveUnheaded moves the owner row of a pull request with no head row to the verdict,
	// with the move.
	writeMoveUnheaded
)

// storedJudgement is one stored row as attributionBatchQuery answers it, the head row it follows
// and its owner row as lockStoredPullRequests read them again under its locks, and
// what the pass writes of it.
type storedJudgement struct {
	repo   string
	number int
	url    string
	// issue is the issue the delivery row holds.
	issue *string
	// unread is attributionInputsUnread: the stored inputs wait for a read of GitHub.
	unread bool
	// headRepo is the head repository the stored inputs were read with, nil where none is stored.
	headRepo *string
	cited    []string
	// readAt is the delivery row's updated_at as the judgement read it. Every write of the row's
	// inputs, its stale mark or its issue moves it (StoreAttributionInputs), so the pass writes the
	// row only while the row still holds it.
	readAt time.Time
	// picked is the first held candidate of the first source that names an issue, the
	// judgement; passed is that source's first candidate, held or not; each nil where none is.
	picked, passed *attributionCandidate
	// head is the head row the delivery row follows (followedHeadJoin), nil where none is stored.
	head *followedHead
	// owner is the owner row of the head row this row follows, or of the pull request where it
	// follows none (ownerRowJoin): this row itself where it is that row.
	owner ownerRow
	// locked is whether lockStoredPullRequests locked the row, the only rows the pass writes.
	locked bool
	// write is what the pass writes of the row, as decideStoredWrites decides it under the locks;
	// before that it is what the judgement alone would write, which says which rows to lock.
	write storedWrite
	// followed is the issue writeFollow writes; mover is the index of the row whose move this pass
	// that issue is, -1 where it is another row's stored issue.
	followed *string
	mover    int
}

// followedHead is the head row a delivery row follows: its key's repository, its issue, its state,
// its head branch, and whether a read of every source decided its issue (attribution_complete).
type followedHead struct {
	repo, state, ref string
	issue            *string
	complete         bool
}

// ownerRow is the row whose stored inputs move a pull request (ownerRowJoin): its key's
// repository and its issue.
type ownerRow struct {
	repo  string
	issue *string
}

// verdict is the issue the stored inputs credit and its source (attributedTo).
func (j storedJudgement) verdict() (*string, attributionSource) {
	return attributedTo(j.repo, j.headRepository(), j.picked)
}

// headRepository is the repository the stored inputs were read with, "" for a deleted fork's head
// and for inputs that hold none. A row that holds none is unread (attributionInputsUnread), which
// the pass writes nothing of but its checked stamp, so no verdict of the second kind is written.
func (j storedJudgement) headRepository() string {
	if j.headRepo == nil {
		return ""
	}
	return *j.headRepo
}

// isOwner is whether the row is the owner row of the head row it follows, or of its pull request
// where it follows none: the one row whose stored inputs move it.
func (j storedJudgement) isOwner() bool {
	return j.owner.repo == j.repo
}

// followedRepo is the repository of the head row the judgement found the row following
// (followedHeadJoin), nil where it found none.
func (j storedJudgement) followedRepo() *string {
	if j.head == nil {
		return nil
	}
	return &j.head.repo
}

// judgeStoredPullRequests runs attributionBatchQuery on pool, outside any transaction, over up to
// limit stored rows its pass has not judged yet (judgedRepos, judgedNumbers), decides what each
// would write by the judgement alone, and answers whether more such rows wait past them.
func (a *Attributor) judgeStoredPullRequests(ctx context.Context, pool *store.Pool, limit int, judgedRepos []string, judgedNumbers []int) ([]storedJudgement, bool, error) {
	rows, err := pool.Query(ctx, a.batchQuery, limit, judgedRepos, judgedNumbers)
	if err != nil {
		return nil, false, fmt.Errorf("judge stored pull requests: %w", err)
	}
	defer rows.Close()
	var judged []storedJudgement
	more := false
	for rows.Next() {
		j := storedJudgement{mover: -1}
		var pickedKey, pickedSource, passedKey, headRepo, headState, headRef *string
		var pickedRank, pickedN, passedRank, passedN *int
		var headIssue *string
		var headComplete *bool
		if err := rows.Scan(&j.repo, &j.number, &j.url, &j.issue, &j.readAt, &j.unread, &j.headRepo, &j.cited,
			&pickedKey, &pickedSource, &pickedRank, &pickedN, &passedKey, &passedRank, &passedN,
			&headRepo, &headIssue, &headState, &headRef, &headComplete, &j.owner.repo, &j.owner.issue, &more); err != nil {
			return nil, false, fmt.Errorf("judge stored pull requests: %w", err)
		}
		if pickedKey != nil {
			j.picked = &attributionCandidate{key: *pickedKey, source: attributionSource(*pickedSource), rank: *pickedRank, n: *pickedN, held: true}
		}
		if passedKey != nil {
			j.passed = &attributionCandidate{key: *passedKey, rank: *passedRank, n: *passedN}
		}
		if headRepo != nil {
			j.head = &followedHead{repo: *headRepo, state: *headState, ref: *headRef, issue: headIssue, complete: *headComplete}
		}
		j.write, j.followed = j.wants()
		judged = append(judged, j)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("judge stored pull requests: %w", err)
	}
	return judged, more, nil
}

// lockStoredPullRequests locks the rows the pass may write: each judged row that would write, and
// every judged row of the same pull request, which may have to follow its move. It tries their pull
// requests' advisory locks (refs.PullRequestHeadLockKeyOf, which a head write tries first); then
// takes their head rows for no key update, in key order, each only where no other transaction
// holds it (skip locked), and reads their issue, state and completeness again; then reads the
// delivery rows again, in a statement of its own, so it sees every write that committed before
// those locks were granted: the issue, the inputs mark, the head repository, updated_at, which head
// row the row follows now (followedHeadJoin) and its pull request's owner row (ownerRowJoin). A
// pull request whose advisory lock or head row another transaction holds, or whose head row is
// gone, is left (held.leave): none of its rows is locked. A row whose delivery row was written
// since the judgement, or which follows another head row than the judgement found, or none where
// it found one, or one where it found none (a head write that committed between the judgement and
// the advisory lock: a first head row, or a head row under the row's own spelling), is not locked.
// A row not locked writes nothing this pass but its checked stamp, which a row written since the
// judgement does not take; a later pass judges it with what it holds then.
func lockStoredPullRequests(ctx context.Context, tx pgx.Tx, judged []storedJudgement, held walkHeld) error {
	writing := map[pullRequestKey]bool{}
	for _, j := range judged {
		if j.write != writeNothing {
			writing[pullRequestKey{strings.ToLower(j.repo), j.number}] = true
		}
	}
	var repos []string
	var numbers []int
	for i := range judged {
		j := &judged[i]
		if !writing[pullRequestKey{strings.ToLower(j.repo), j.number}] {
			continue
		}
		j.locked = true
		repos, numbers = append(repos, j.repo), append(numbers, j.number)
	}
	if len(repos) == 0 {
		return nil
	}
	taken := map[pullRequestKey]bool{}
	rows, err := tx.Query(ctx, `
		select keys.repo, keys.number, pg_try_advisory_xact_lock(keys.key)
		from (select distinct lower(pr.repo) as repo, pr.number, `+refs.PullRequestHeadLockKeyOf("pr.repo")+` as key
			from unnest($1::text[], $2::bigint[]) as pr(repo, number) offset 0) keys`,
		repos, numbers)
	if err != nil {
		return fmt.Errorf("try the locks of the stored pull requests the pass writes: %w", err)
	}
	for rows.Next() {
		var k pullRequestKey
		var took bool
		if err := rows.Scan(&k.repo, &k.number, &took); err != nil {
			rows.Close()
			return fmt.Errorf("try the locks of the stored pull requests the pass writes: %w", err)
		}
		taken[k] = took
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("try the locks of the stored pull requests the pass writes: %w", err)
	}
	var headRepos []string
	var headNumbers []int
	for i := range judged {
		j := judged[i]
		if !j.locked {
			continue
		}
		if !taken[pullRequestKey{strings.ToLower(j.repo), j.number}] {
			held.leave(judged, j, "its head link read lock")
			continue
		}
		if j.head != nil {
			headRepos, headNumbers = append(headRepos, j.head.repo), append(headNumbers, j.number)
		}
	}
	heads := map[pullRequestKey]followedHead{}
	if len(headRepos) > 0 {
		rows, err := tx.Query(ctx, `
			select h.repo, h.number, h.issue_key, h.state, h.attribution_complete from pull_request_heads h
			join unnest($1::text[], $2::int[]) as locked(repo, number) on h.repo = locked.repo and h.number = locked.number
			order by h.repo collate "C", h.number
			for no key update of h skip locked`, headRepos, headNumbers)
		if err != nil {
			return fmt.Errorf("lock the head rows stored pull requests follow: %w", err)
		}
		for rows.Next() {
			var k pullRequestKey
			var head followedHead
			if err := rows.Scan(&k.repo, &k.number, &head.issue, &head.state, &head.complete); err != nil {
				rows.Close()
				return fmt.Errorf("lock the head rows stored pull requests follow: %w", err)
			}
			heads[k] = head
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("lock the head rows stored pull requests follow: %w", err)
		}
	}
	type stored struct {
		issue, headRepo *string
		unread          bool
		followed        *string
		readAt          time.Time
		owner           ownerRow
	}
	again := map[pullRequestKey]stored{}
	rows, err = tx.Query(ctx, `
		select pr.repo, pr.number, pr.issue_key, pr.attribution_head_repo, `+attributionInputsUnread+`, pr.updated_at,
			h.repo, r.repo, r.issue_key
		from delivery_pull_requests pr
			join unnest($1::text[], $2::int[]) as judged(repo, number) on pr.repo = judged.repo and pr.number = judged.number
			`+followedHeadJoin("pr")+`
			`+ownerRowJoin("pr"), repos, numbers)
	if err != nil {
		return fmt.Errorf("read the stored pull requests the pass writes again: %w", err)
	}
	for rows.Next() {
		var k pullRequestKey
		var row stored
		if err := rows.Scan(&k.repo, &k.number, &row.issue, &row.headRepo, &row.unread, &row.readAt,
			&row.followed, &row.owner.repo, &row.owner.issue); err != nil {
			rows.Close()
			return fmt.Errorf("read the stored pull requests the pass writes again: %w", err)
		}
		again[k] = row
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the stored pull requests the pass writes again: %w", err)
	}
	for i := range judged {
		j := &judged[i]
		if !j.locked {
			continue
		}
		if j.head != nil {
			head, found := heads[pullRequestKey{j.head.repo, j.number}]
			if !found {
				held.leave(judged, *j, "its head row, held or gone")
				continue
			}
			j.head.issue, j.head.state, j.head.complete = head.issue, head.state, head.complete
		}
		row, found := again[pullRequestKey{j.repo, j.number}]
		if !found || !row.readAt.Equal(j.readAt) || !sameText(row.followed, j.followedRepo()) {
			j.locked = false
			continue
		}
		j.issue, j.headRepo, j.unread, j.owner = row.issue, row.headRepo, row.unread, row.owner
	}
	return nil
}

// decideStoredWrites decides again, from what lockStoredPullRequests read under its locks, what
// each locked row writes (wants), and gives each row that another row's move moves the issue that
// move reaches. One row moves a head row, its owner row (ownerRowJoin), so each head row, or a
// pull request with none, moves once a pass however many delivery rows follow it. A row that was
// not locked writes nothing; a later pass judges it again.
func decideStoredWrites(judged []storedJudgement) {
	movers := map[pullRequestKey]int{}
	for i := range judged {
		j := &judged[i]
		if !j.locked {
			j.write = writeNothing
			continue
		}
		j.write, j.followed = j.wants()
		if j.write == writeMoveHead || j.write == writeMoveUnheaded {
			movers[moverKey(*j)] = i
		}
	}
	for i := range judged {
		j := &judged[i]
		m, moved := movers[moverKey(*j)]
		if !j.locked || j.unread || !moved || m == i {
			continue
		}
		to, _ := judged[m].verdict()
		j.write, j.followed, j.mover = writeFollow, to, m
		if sameText(j.issue, to) {
			j.write = writeNothing
		}
	}
}

// moverKey names what one move moves: the head row the row follows, or the pull request where it
// follows none. The rows of one pull request that follow one head row share its key.
func moverKey(j storedJudgement) pullRequestKey {
	if j.head != nil {
		return pullRequestKey{j.head.repo, j.number}
	}
	return pullRequestKey{strings.ToLower(j.repo), j.number}
}

// tryMoveOwners tries, in one call sorted by lock key (store.TryOwnerLocks), the owner of every
// issue a move of the slice names, as a head write tries its move's owners, and leaves each pull
// request a move of which names an owner another transaction holds (held.leave). The owners it
// took stay held to the commit, so the appends after it lock nothing they wait for.
func tryMoveOwners(ctx context.Context, tx pgx.Tx, judged []storedJudgement, held walkHeld) error {
	var owners []store.Owner
	for i := range judged {
		for _, event := range judged[i].moveEvents() {
			if owner := store.IssueOwner(*event.IssueKey); !slices.Contains(owners, owner) {
				owners = append(owners, owner)
			}
		}
	}
	if len(owners) == 0 {
		return nil
	}
	try, err := store.TryOwnerLocks(ctx, tx, owners...)
	if err != nil {
		return fmt.Errorf("try the owners of the stored pull requests' moves: %w", err)
	}
	if len(try.Locked) == 0 && len(try.Rows) == 0 {
		return nil
	}
	for i := range judged {
		for _, event := range judged[i].moveEvents() {
			owner := store.IssueOwner(*event.IssueKey)
			if slices.Contains(try.Locked, owner) || slices.Contains(try.Rows, owner) {
				held.leave(judged, judged[i], "the owner of "+*event.IssueKey)
				break
			}
		}
	}
	return nil
}

// lockWrittenDeliveryRows locks, for no key update and in key order, the delivery row of each
// row the pass writes, after the owners of its events, each only where no other transaction holds
// it (skip locked), and reads its updated_at once more: a pull request one of whose written rows
// another transaction holds, or that is gone, is left (held.leave); a row a writer that takes
// neither the advisory lock nor the head row (a re-read of its inputs, an edit's stale mark) wrote
// since writes nothing this pass, and its move, whose events are not appended yet, is not made;
// nor is the follow of every row that would have taken that move's issue.
func lockWrittenDeliveryRows(ctx context.Context, tx pgx.Tx, judged []storedJudgement, held walkHeld) error {
	var repos []string
	var numbers []int
	for _, j := range judged {
		if j.write != writeNothing {
			repos, numbers = append(repos, j.repo), append(numbers, j.number)
		}
	}
	if len(repos) == 0 {
		return nil
	}
	readAt := map[pullRequestKey]time.Time{}
	rows, err := tx.Query(ctx, `
		select pr.repo, pr.number, pr.updated_at from delivery_pull_requests pr
		join unnest($1::text[], $2::int[]) as written(repo, number) on pr.repo = written.repo and pr.number = written.number
		order by pr.repo collate "C", pr.number
		for no key update of pr skip locked`, repos, numbers)
	if err != nil {
		return fmt.Errorf("lock the delivery rows the pass writes: %w", err)
	}
	for rows.Next() {
		var k pullRequestKey
		var at time.Time
		if err := rows.Scan(&k.repo, &k.number, &at); err != nil {
			rows.Close()
			return fmt.Errorf("lock the delivery rows the pass writes: %w", err)
		}
		readAt[k] = at
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("lock the delivery rows the pass writes: %w", err)
	}
	for i := range judged {
		j := &judged[i]
		if j.write == writeNothing {
			continue
		}
		at, found := readAt[pullRequestKey{j.repo, j.number}]
		switch {
		case !found:
			held.leave(judged, *j, "its delivery row "+j.repo+"#"+strconv.Itoa(j.number)+", held or gone")
		case !at.Equal(j.readAt):
			j.write = writeNothing
		}
	}
	for i := range judged {
		if j := &judged[i]; j.mover >= 0 && judged[j.mover].write == writeNothing {
			j.write = writeNothing
		}
	}
	return nil
}

// wants is what the row writes by the values it holds (AttributePullRequests), and the issue a
// writeFollow writes. A row whose inputs wait for a read (attributionInputsUnread) writes
// nothing: the read stores what the walk after it judges. Only the owner row's inputs move the
// pull request; every other row takes the issue its head row holds, or its owner row's where it
// follows no head row.
func (j storedJudgement) wants() (storedWrite, *string) {
	if j.unread {
		return writeNothing, nil
	}
	to, _ := j.verdict()
	switch {
	case j.head == nil && !j.isOwner():
		if !sameText(j.issue, j.owner.issue) {
			return writeFollow, j.owner.issue
		}
	case j.head == nil:
		if !sameText(j.issue, to) {
			return writeMoveUnheaded, nil
		}
	case j.isOwner() && j.head.state == "merged" && !sameText(j.head.issue, to):
		return writeMoveHead, nil
	case (j.head.complete || j.head.state == "merged") && !sameText(j.issue, j.head.issue):
		return writeFollow, j.head.issue
	}
	return writeNothing, nil
}

// moveEvents is the move the row's write makes (attributionMoveEvents), none where the row moves
// nothing. A head row's move names the head row's repository, as a head write's does, and a move
// with no head row the owner row's, which is the row itself.
func (j storedJudgement) moveEvents() []model.Event {
	var repo string
	var from *string
	switch j.write {
	case writeMoveHead:
		repo, from = j.head.repo, j.head.issue
	case writeMoveUnheaded:
		repo, from = j.repo, j.issue
	default:
		return nil
	}
	to, source := j.verdict()
	ref := ""
	if j.head != nil {
		ref = j.head.ref
	}
	reason := attributionReasonOf(j.repo, j.headRepository(), j.picked, j.passed, func(candidate attributionCandidate) string {
		return candidate.decidingInput(j.url, ref, j.cited, nil)
	})
	return attributionMoveEvents(repo, j.number, j.url, from, to, string(source), reason)
}

// storedRowWrites is what writeStoredRows writes of each judged row, as five parallel arrays, and
// how many rows' issue it changes (storedWrites): each row's key, the issue a row that writes one
// takes (write), and the updated_at the judgement read it at.
type storedRowWrites struct {
	repos   []string
	numbers []int
	issues  []*string
	write   []bool
	readAt  []time.Time
	changed int64
}

func storedWrites(judged []storedJudgement) storedRowWrites {
	writes := storedRowWrites{
		repos: make([]string, 0, len(judged)), numbers: make([]int, 0, len(judged)), issues: make([]*string, 0, len(judged)),
		write: make([]bool, 0, len(judged)), readAt: make([]time.Time, 0, len(judged)),
	}
	for _, j := range judged {
		var issue *string
		switch j.write {
		case writeMoveHead, writeMoveUnheaded:
			issue, _ = j.verdict()
		case writeFollow:
			issue = j.followed
		}
		write := j.write != writeNothing
		if write && !sameText(j.issue, issue) {
			writes.changed++
		}
		writes.repos, writes.numbers = append(writes.repos, j.repo), append(writes.numbers, j.number)
		writes.issues, writes.write = append(writes.issues, issue), append(writes.write, write)
		writes.readAt = append(writes.readAt, j.readAt)
	}
	return writes
}

// writeStoredRows writes the judged rows (storedWrites), the slice's last statement: the issue of
// each row it writes, whose delivery row lockWrittenDeliveryRows holds, and the checked stamp of
// every row still at the updated_at the judgement read, so a row whose inputs were read again
// meanwhile, which that read left unchecked (StoreAttributionInputs), is judged at the next pass.
// It takes each row first where no other transaction holds it (taken, skip locked), so it waits
// for no row: a row another transaction holds is left unstamped, and the next pass judges it.
const writeStoredRows = `
	with given as (
		select * from unnest($1::text[], $2::int[], $3::text[], $4::boolean[], $5::timestamptz[]) as given(repo, number, issue, write, read_at)
	), taken as materialized (
		select pr.repo, pr.number from delivery_pull_requests pr
		join given on pr.repo = given.repo and pr.number = given.number and pr.updated_at = given.read_at
		order by pr.repo collate "C", pr.number
		for no key update of pr skip locked
	)
	update delivery_pull_requests pr
	set issue_key = case when given.write then given.issue else pr.issue_key end,
		updated_at = case when given.write and pr.issue_key is distinct from given.issue then now() else pr.updated_at end,
		attribution_checked_at = now()
	from given join taken on taken.repo = given.repo and taken.number = given.number
	where pr.repo = given.repo and pr.number = given.number and pr.updated_at = given.read_at`

// storeCompletedPullRequest is the merge's completion's write of pull request pr.Repo#pr.Number's
// complete delivery row (completePullRequest), with the inputs it read from GitHub
// (pr.Attribution). It stores the issue of the head row the delivery row follows
// (followedHeadJoin), whatever write left it, since a pull request's issue is its head row's; and
// where no head row stands, its owner row's (ownerRowJoin), nobody where it has none yet. It
// decides no issue from the inputs: the walk of the stored rows judges them at its next pass and
// makes any move they call for, with its events (AttributePullRequests).
//
// The read of the head row and the write run in one transaction under the pull request's lock,
// which a head write takes first and holds through its copy to the delivery row (followHeadIssue).
// So a head write either committed before the read, and the completion sees its issue, or waits
// for the completion's commit, and its copy then finds the row and marks it. Where the head row
// holds another issue than the completion's own inputs credit (attributedTo), one of the two read
// older text than the other, so the write marks the stored inputs stale, and the backfill's read of
// GitHub, newer than both, settles it: without the mark, a completion that fetched before an edit
// would store the older text as read inputs, and the walk would move the head row back to the
// issue that text names.
//
// The lock is tried in the transaction (refs.TryPullRequestHeadLock), as the head write tries it:
// where another transaction holds it, the attempt rolls back having written nothing, logs
// completionHeld at INFO, waits for the lock outside any transaction (passHeld) and runs again.
// The delivery's claim after it is a try too, waited for the same way (claimBusy, waitForClaim).
// What stays inside is the lock, the claim, one read of the head row, the walk of the inputs'
// candidates (resolveAttributionCandidates, the head write's own read of them) and the upsert.
func (a *Attributor) storeCompletedPullRequest(ctx context.Context, pool *store.Pool, pr DeliveryPullRequest) error {
	for {
		locked, err := a.storeCompletedPullRequestOnce(ctx, pool, pr)
		var claim *claimBusy
		switch {
		case errors.As(err, &claim):
			if err := waitForClaim(ctx, pool, claim); err != nil {
				return fmt.Errorf("complete %s#%d: wait for the claim of %s: %w", pr.Repo, pr.Number, claim.effect, err)
			}
		case err != nil || locked:
			return err
		default:
			key := refs.PullRequestHeadKey(pr.Repo, int64(pr.Number))
			slog.Default().Info(completionHeld, "site", "store-completed-pull-request", "repository", pr.Repo, "pr", pr.Number)
			if err := passHeld(ctx, pool, store.HoldKeys(key)); err != nil {
				return fmt.Errorf("complete %s#%d: wait for %s: %w", pr.Repo, pr.Number, key.What, err)
			}
		}
	}
}

// completionHeld is the line the store of a completed pull request logs at INFO (site
// store-completed-pull-request) where another transaction holds the pull request's head link read
// lock it tries: it waits for the lock outside its transaction and stores again.
const completionHeld = "dispatch delivery: the store of a completed pull request found its head link read lock held; it waits for it outside its transaction and stores again"

// storeCompletedPullRequestOnce is one transaction of storeCompletedPullRequest. It answers false,
// having written nothing, where another transaction holds the pull request's head link read lock,
// and *claimBusy, having rolled back, where another holds the delivery's claim.
func (a *Attributor) storeCompletedPullRequestOnce(ctx context.Context, pool *store.Pool, pr DeliveryPullRequest) (bool, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, fmt.Errorf("complete %s#%d: %w", pr.Repo, pr.Number, err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	var locked bool
	if err := tx.QueryRow(ctx, refs.TryPullRequestHeadLock, pr.Repo, int64(pr.Number)).Scan(&locked); err != nil || !locked {
		if err != nil {
			return false, fmt.Errorf("lock %s#%d: %w", pr.Repo, pr.Number, err)
		}
		return false, nil
	}
	if claimed, err := claimEffect(ctx, tx, effectPullRequest); err != nil || !claimed {
		return true, err
	}
	var headed bool
	var headIssue, ownerIssue *string
	if err := tx.QueryRow(ctx, `
		select h.repo is not null, h.issue_key, r.issue_key
		from (select $1::text as repo, $2::int as number) pr
		`+followedHeadJoin("pr")+`
		`+ownerRowJoin("pr"), pr.Repo, pr.Number).Scan(&headed, &headIssue, &ownerIssue); err != nil {
		return true, fmt.Errorf("read the head row of %s#%d: %w", pr.Repo, pr.Number, err)
	}
	stale := false
	pr.IssueKey = ownerIssue
	if headed {
		pr.IssueKey = headIssue
		candidates, err := a.resolveAttributionCandidates(ctx, tx, pr.Repo, pr.URL, *pr.Attribution)
		if err != nil {
			return true, err
		}
		var picked *attributionCandidate
		if i := firstHeldCandidate(candidates); i >= 0 {
			picked = &candidates[i]
		}
		headRepo := pr.Repo
		if pr.Attribution.HeadRepo != nil {
			headRepo = *pr.Attribution.HeadRepo
		}
		verdict, _ := attributedTo(pr.Repo, headRepo, picked)
		stale = !sameText(verdict, headIssue)
	}
	if err := upsertPullRequestRow(ctx, tx, pr, stale); err != nil {
		return true, err
	}
	return true, tx.Commit(ctx)
}

// goneHeadRepository is the head repository the backfill stores for pull request repo#number
// where GitHub answers it or its repository gone and no read stored one
// (readAttributionInputs): no read can name its head now, so the head row decides it. A head
// row that credits nobody, whatever write left it, may be a fork's, which a read
// of GitHub credits to nobody whatever the text names (headAttribution), so the row stores no
// repository (""), which holds the walk's verdict to nobody too. That lasts only until a read of
// GitHub answers again, as it does once the App is installed again: the first complete read that
// credits the head row an issue copies it to the delivery row and marks the stored inputs stale
// (followHeadIssue), and the backfill's read then stores the head's own repository. A head row
// that credits an issue was credited by a read that found its head in the pull request's own
// repository, or holds an issue an earlier writer gave it, so the row stores that repository and
// the walk judges it by its stored inputs. So does a row with no head row, which no read of GitHub
// ever judged: the walk credits it from its inputs, as it did before this column, and nothing
// moves it back.
func goneHeadRepository(ctx context.Context, pool *store.Pool, repo string, number int) (string, error) {
	var creditsNobody bool
	if err := pool.QueryRow(ctx, `
		select coalesce(h.repo is not null and h.issue_key is null, false)
		from (select $1::text as repo, $2::int as number) pr
		`+followedHeadJoin("pr"), repo, number).Scan(&creditsNobody); err != nil {
		return "", fmt.Errorf("read the head row of %s#%d: %w", repo, number, err)
	}
	if creditsNobody {
		return "", nil
	}
	return repo, nil
}
