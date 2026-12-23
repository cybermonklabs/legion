package delivery

import (
	"context"
	"fmt"
	"slices"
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
// One statement judges the batch (attributionBatchQuery): the candidates of every row are
// collected first, then one repository walk resolves all of their issues together
// (refs.IssueRepoTerms over the batch's whole candidate list), then each row takes its own best
// held candidate. Resolving inside the lateral instead would pay for a recursive walk per row —
// AttributionResolveBatch of them a pass. Then, for each row the pass may write and every row of
// the same pull request, it takes the pull request's advisory lock (refs.PullRequestHeadLockKeyOf,
// which a head write takes first), locks the head rows in key order, and reads the delivery rows again,
// with whether each follows a head row now; a delivery row written since the judgement read it
// (its updated_at moved: an edit's stale mark, a head write's copy, a re-read of its inputs), and
// one judged with no head row that follows one now, is judged at a later pass instead. Then it
// locks the owners of the moves' events (events.Broker.LockOwners), then the delivery rows it
// writes, which it reads once more, appends the events, moves the head rows, and writes the
// delivery rows in its last statement, whose change trigger takes the change log's lock
// (lockChangesStatement). A head write takes the advisory lock, its head row, the owners and then
// its delivery row in that order too, and RecordDeployedEvents its owner and then its delivery row.
func (a *Attributor) AttributePullRequests(ctx context.Context, pool *store.Pool, broker *events.Broker, limit int) (int64, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return 0, fmt.Errorf("attribute stored pull requests: %w", err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	judged, err := a.judgeStoredPullRequests(ctx, tx, limit)
	if err != nil {
		return 0, err
	}
	if err := lockStoredPullRequests(ctx, tx, judged); err != nil {
		return 0, err
	}
	decideStoredWrites(judged)
	var moved []model.Event
	var receiptOwners []string
	if broker != nil {
		receiptOwners, err = lockStoredFinalizations(ctx, tx, judged)
		if err != nil {
			return 0, err
		}
	}
	if err := lockWrittenDeliveryRows(ctx, tx, judged); err != nil {
		return 0, err
	}
	if broker != nil {
		for i := range judged {
			moved = append(moved, judged[i].moveEvents()...)
		}
		if err := lockFinalizationProjects(ctx, tx, receiptOwners); err != nil {
			return 0, err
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
				batch.Queue("move the head row", `update pull_request_heads set issue_key = $3, attribution_source = $4 where repo = $1 and number = $2`,
					j.head.repo, j.number, issue, string(source))
			}
		}
		return nil
	}); err != nil {
		return 0, fmt.Errorf("attribute stored pull requests: %w", err)
	}
	if broker != nil {
		for _, j := range judged {
			if j.write != writeMoveHead {
				continue
			}
			resolved, err := readFinalization(ctx, tx, j.head.repo, j.number)
			if err != nil {
				return 0, err
			}
			finalized, err := writeFinalization(ctx, tx, broker, strings.ToLower(j.head.repo), j.number, resolved)
			if err != nil {
				return 0, err
			}
			moved = append(moved, finalized...)
		}
	}
	if _, err := tx.Exec(ctx, writeStoredRows,
		writes.repos, writes.numbers, writes.issues, writes.write, writes.readAt); err != nil {
		return 0, fmt.Errorf("attribute stored pull requests: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("attribute stored pull requests: %w", err)
	}
	for _, event := range moved {
		broker.Publish(event)
	}
	return writes.changed, nil
}

func lockStoredFinalizations(ctx context.Context, tx pgx.Tx, judged []storedJudgement) ([]string, error) {
	type candidate struct {
		repo   string
		number int
		to     *string
	}
	var candidates []candidate
	var repositories, attributed []string
	for _, j := range judged {
		if j.write != writeMoveHead && j.write != writeMoveUnheaded {
			continue
		}
		from := j.issue
		to, _ := j.verdict()
		if j.write == writeMoveHead {
			from = j.head.issue
			repo := strings.ToLower(j.head.repo)
			candidates = append(candidates, candidate{repo, j.number, to})
			repositories = append(repositories, repo)
		}
		if from != nil {
			attributed = append(attributed, *from)
		}
		if to != nil {
			attributed = append(attributed, *to)
		}
	}
	if len(attributed) == 0 && len(candidates) == 0 {
		return nil, nil
	}
	slices.Sort(repositories)
	repositories = slices.Compact(repositories)
	readOwners := func(tx pgx.Tx) ([]string, error) {
		keys := slices.Clone(attributed)
		for _, c := range candidates {
			f, err := readFinalizationForAttribution(ctx, tx, c.repo, c.number, c.to, true)
			if err != nil {
				return nil, err
			}
			for _, owner := range []*string{f.previousIssue, f.issue} {
				if owner != nil {
					keys = append(keys, *owner)
				}
			}
		}
		slices.Sort(keys)
		return slices.Compact(keys), nil
	}
	for {
		keys, err := readOwners(tx)
		if err != nil {
			return nil, err
		}
		save, err := tx.Begin(ctx)
		if err != nil {
			return nil, err
		}
		owners := make([]store.Owner, len(keys))
		for i, key := range keys {
			owners[i] = store.IssueOwner(key)
		}
		err = store.LockOwners(ctx, save, owners...)
		for _, repo := range repositories {
			if err == nil {
				err = lockRepositoryProtection(ctx, save, repo)
			}
		}
		var current []string
		if err == nil {
			current, err = readOwners(save)
		}
		if err != nil {
			_ = save.Rollback(ctx)
			return nil, err
		}
		if slices.Equal(keys, current) {
			return keys, save.Commit(ctx)
		}
		if err := save.Rollback(ctx); err != nil {
			return nil, err
		}
	}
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

// judgeStoredPullRequests runs attributionBatchQuery over up to limit stored rows, and decides
// what each would write by the judgement alone.
func (a *Attributor) judgeStoredPullRequests(ctx context.Context, tx pgx.Tx, limit int) ([]storedJudgement, error) {
	rows, err := tx.Query(ctx, a.batchQuery, limit)
	if err != nil {
		return nil, fmt.Errorf("judge stored pull requests: %w", err)
	}
	defer rows.Close()
	var judged []storedJudgement
	for rows.Next() {
		j := storedJudgement{mover: -1}
		var pickedKey, pickedSource, passedKey, headRepo, headState, headRef *string
		var pickedRank, pickedN, passedRank, passedN *int
		var headIssue *string
		var headComplete *bool
		if err := rows.Scan(&j.repo, &j.number, &j.url, &j.issue, &j.readAt, &j.unread, &j.headRepo, &j.cited,
			&pickedKey, &pickedSource, &pickedRank, &pickedN, &passedKey, &passedRank, &passedN,
			&headRepo, &headIssue, &headState, &headRef, &headComplete, &j.owner.repo, &j.owner.issue); err != nil {
			return nil, fmt.Errorf("judge stored pull requests: %w", err)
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
		return nil, fmt.Errorf("judge stored pull requests: %w", err)
	}
	return judged, nil
}

// lockStoredPullRequests locks the rows the pass may write: each judged row that would write, and
// every judged row of the same pull request, which may have to follow its move. It takes their
// pull requests' advisory locks, in key order (refs.PullRequestHeadLockKeyOf, which a head write
// takes first); then locks their head rows for no key update, in key order, and reads their issue,
// state and completeness again; then reads the delivery rows again, in a statement of its own, so
// it sees every write that committed before those locks were granted: the issue, the inputs mark,
// the head repository, updated_at, which head row the row follows now (followedHeadJoin) and its
// pull request's owner row (ownerRowJoin). A row whose head row is gone, whose delivery row was
// written since the judgement, or which follows another head row than the judgement found, or
// none where it found one, or one where it found none (a head write that committed between the
// judgement and the advisory lock: a first head row, or a head row under the row's own spelling),
// is not locked and writes nothing this pass but its checked stamp, which a row written since the
// judgement does not take; a later pass judges it with what it holds then.
func lockStoredPullRequests(ctx context.Context, tx pgx.Tx, judged []storedJudgement) error {
	writing := map[pullRequestKey]bool{}
	for _, j := range judged {
		if j.write != writeNothing {
			writing[pullRequestKey{strings.ToLower(j.repo), j.number}] = true
		}
	}
	var repos, headRepos []string
	var numbers, headNumbers []int
	for i := range judged {
		j := &judged[i]
		if !writing[pullRequestKey{strings.ToLower(j.repo), j.number}] {
			continue
		}
		j.locked = true
		repos, numbers = append(repos, j.repo), append(numbers, j.number)
		if j.head != nil {
			headRepos, headNumbers = append(headRepos, j.head.repo), append(headNumbers, j.number)
		}
	}
	if len(repos) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		select pg_advisory_xact_lock(key)
		from (select distinct `+refs.PullRequestHeadLockKeyOf("pr.repo")+` as key
			from unnest($1::text[], $2::bigint[]) as pr(repo, number) order by key offset 0) keys`,
		repos, numbers); err != nil {
		return fmt.Errorf("lock the stored pull requests the pass writes: %w", err)
	}
	heads := map[pullRequestKey]followedHead{}
	if len(headRepos) > 0 {
		rows, err := tx.Query(ctx, `
			select h.repo, h.number, h.issue_key, h.state, h.attribution_complete from pull_request_heads h
			join unnest($1::text[], $2::int[]) as locked(repo, number) on h.repo = locked.repo and h.number = locked.number
			order by h.repo collate "C", h.number
			for no key update of h`, headRepos, headNumbers)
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
	rows, err := tx.Query(ctx, `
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
		row, found := again[pullRequestKey{j.repo, j.number}]
		if !found || !row.readAt.Equal(j.readAt) || !sameText(row.followed, j.followedRepo()) {
			j.locked = false
			continue
		}
		j.issue, j.headRepo, j.unread, j.owner = row.issue, row.headRepo, row.unread, row.owner
		if j.head != nil {
			head, found := heads[pullRequestKey{j.head.repo, j.number}]
			if !found {
				j.locked = false
				continue
			}
			j.head.issue, j.head.state, j.head.complete = head.issue, head.state, head.complete
		}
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

// lockWrittenDeliveryRows locks, for no key update and in key order, the delivery row of each
// row the pass writes, after the owners of its events, and reads its updated_at once more: a row a
// writer that takes neither the advisory lock nor the head row (a re-read of its inputs, an edit's
// stale mark) wrote since writes nothing this pass, and its move, whose events are not appended
// yet, is not made; nor is the follow of every row that would have taken that move's issue.
func lockWrittenDeliveryRows(ctx context.Context, tx pgx.Tx, judged []storedJudgement) error {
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
		for no key update of pr`, repos, numbers)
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
		if at, found := readAt[pullRequestKey{j.repo, j.number}]; !found || !at.Equal(j.readAt) {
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

// writeStoredRows writes the judged rows (storedWrites), the pass's last statement: the issue of
// each row it writes, whose delivery row lockWrittenDeliveryRows holds, and the checked stamp of
// every row still at the updated_at the judgement read, so a row whose inputs were read again
// meanwhile, which that read left unchecked (StoreAttributionInputs), is judged at the next pass.
const writeStoredRows = `
	update delivery_pull_requests pr
	set issue_key = case when given.write then given.issue else pr.issue_key end,
		updated_at = case when given.write and pr.issue_key is distinct from given.issue then now() else pr.updated_at end,
		attribution_checked_at = now()
	from unnest($1::text[], $2::int[], $3::text[], $4::boolean[], $5::timestamptz[]) as given(repo, number, issue, write, read_at)
	where pr.repo = given.repo and pr.number = given.number and pr.updated_at = given.read_at`

// storeCompletedPullRequest is the merge's completion's write of pull request pr.Repo#pr.Number's
// complete delivery row (completePullRequest), with the inputs it read from GitHub
// (pr.Attribution). It stores the issue of the head row the delivery row follows
// (followedHeadJoin), whatever write left it, since a pull request's issue is its head row's; and
// where no head row stands, its owner row's (ownerRowJoin), nobody where it has none yet. It
// decides no issue from the inputs: the walk of the stored rows judges them at its next pass and
// makes any move they call for, with its events (AttributePullRequests).
//
// The read of the head row and the write run in one transaction under the pull request's lock
// (refs.PullRequestHeadLock), which a head write takes first and holds through its copy to the
// delivery row (followHeadIssue). So a head write either committed before the read, and the
// completion sees its issue, or waits for the completion's commit, and its copy then finds the row
// and marks it. Where the head row holds another issue than the completion's own inputs credit
// (attributedTo), one of the two read older text than the other, so the write marks the stored
// inputs stale, and the backfill's read of GitHub, newer than both, settles it: without the mark,
// a completion that fetched before an edit would store the older text as read inputs, and the walk
// would move the head row back to the issue that text names.
func (a *Attributor) storeCompletedPullRequest(ctx context.Context, pool *store.Pool, pr DeliveryPullRequest) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("complete %s#%d: %w", pr.Repo, pr.Number, err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if _, err := tx.Exec(ctx, refs.PullRequestHeadLock, pr.Repo, pr.Number); err != nil {
		return fmt.Errorf("lock %s#%d: %w", pr.Repo, pr.Number, err)
	}
	if claimed, err := claimEffect(ctx, tx, effectPullRequest); err != nil || !claimed {
		return err
	}
	var headed bool
	var headIssue, ownerIssue *string
	if err := tx.QueryRow(ctx, `
		select h.repo is not null, h.issue_key, r.issue_key
		from (select $1::text as repo, $2::int as number) pr
		`+followedHeadJoin("pr")+`
		`+ownerRowJoin("pr"), pr.Repo, pr.Number).Scan(&headed, &headIssue, &ownerIssue); err != nil {
		return fmt.Errorf("read the head row of %s#%d: %w", pr.Repo, pr.Number, err)
	}
	stale := false
	pr.IssueKey = ownerIssue
	if headed {
		pr.IssueKey = headIssue
		candidates, err := a.resolveAttributionCandidates(ctx, tx, pr.Repo, pr.URL, *pr.Attribution)
		if err != nil {
			return err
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
		return err
	}
	return tx.Commit(ctx)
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
