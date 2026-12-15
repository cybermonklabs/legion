package delivery

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
// rows and appends nothing, as it does there. A pass that changes no issue appends nothing. Of a
// stored row whose inputs are read (attributionInputsUnread: no read owed after an edit, and the
// trailer keys and the head repository stored):
//
//   - with a merged head row, the pass moves the head row and the delivery row to the judgement
//     where the head row holds another issue. An open pull request's head row is judged by its own
//     events. The judgement holds a fork's head to nobody by the stored head repository
//     (headInOwnRepository), as a read of GitHub does, so the two never move one pull request back
//     and forth;
//   - with any other head row a read of every source decided (attribution_complete), the delivery
//     row takes the head row's issue: the delivery row is the copy that fell behind, and the
//     pull request's issue does not change, so no event;
//   - with no head row (one stored before pull_request_heads existed, or one of a pull request
//     none of whose events reached Dispatch), the delivery row is the pull request's only record:
//     the pass moves it to the judgement and appends the move. When a head row is written later,
//     its move is from the delivery row's issue (deliveryIssueBefore);
//   - with a head row an incomplete write left, nothing: the head row keeps an issue no read of
//     every source chose, and its next complete read, or a move of this pass once it is merged,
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
// AttributionResolveBatch of them a pass. Then, for each row the pass may write, it takes the
// pull request's advisory lock (headLinkReadLockKeyOf, which a head write takes first), locks the
// head rows in key order, and reads the delivery rows again; a delivery row written since the
// judgement read it (its updated_at moved: an edit's stale mark, a head write's copy, a re-read of
// its inputs) is judged at a later pass instead. Then it locks the owners of the moves' events
// (events.Broker.LockOwners), then the delivery rows it writes, which it reads once more, appends
// the events, moves the head rows, and writes the delivery rows in its last statement, whose change
// trigger takes the change log's lock (lockChangesStatement). A head write takes the advisory lock,
// its head row, the owners and then its delivery row in that order too, and RecordDeployedEvents
// its owner and then its delivery row.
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
	if broker != nil {
		for i := range judged {
			moved = append(moved, judged[i].moveEvents()...)
		}
		if len(moved) > 0 {
			if err := broker.LockOwners(ctx, tx, moved...); err != nil {
				return 0, fmt.Errorf("attribute stored pull requests: %w", err)
			}
		}
	}
	if err := lockWrittenDeliveryRows(ctx, tx, judged); err != nil {
		return 0, err
	}
	if broker != nil {
		moved = moved[:0]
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
				batch.Queue("move the head row", `update pull_request_heads set issue_key = $3, attribution_source = $4 where repo = $1 and number = $2`,
					j.head.repo, j.number, j.judgement(), string(j.source()))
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
	for _, event := range moved {
		broker.Publish(event)
	}
	return writes.changed, nil
}

// storedWrite is what the pass writes of one stored row (AttributePullRequests).
type storedWrite int

const (
	// writeNothing stamps the row checked and writes nothing else.
	writeNothing storedWrite = iota
	// writeMoveHead moves the head row and the delivery row to the judgement, with the move.
	writeMoveHead
	// writeFollowHead writes the head row's issue to the delivery row, with no event.
	writeFollowHead
	// writeMoveUnheaded moves a delivery row with no head row to the judgement, with the move.
	writeMoveUnheaded
)

// storedJudgement is one stored row as attributionBatchQuery answers it, the head row it follows
// as lockStoredPullRequests read it again under its lock, and what the pass writes of it.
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
	// write is what the pass writes of the row, as decideStoredWrites decides it under the locks;
	// before that it is what the judgement alone would write, which says which rows to lock.
	write storedWrite
	// followed is the issue writeFollowHead writes: the head row's, or the judgement another row
	// of the same head row moves it to.
	followed *string
}

// followedHead is the head row a delivery row follows: its key's repository, its issue, its state,
// its head branch, and whether a read of every source decided its issue (attribution_complete).
type followedHead struct {
	repo, state, ref string
	issue            *string
	complete         bool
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
		var j storedJudgement
		var pickedKey, pickedSource, passedKey, headRepo, headState, headRef *string
		var pickedRank, pickedN, passedRank, passedN *int
		var headIssue *string
		var headComplete *bool
		if err := rows.Scan(&j.repo, &j.number, &j.url, &j.issue, &j.readAt, &j.unread, &j.headRepo, &j.cited,
			&pickedKey, &pickedSource, &pickedRank, &pickedN, &passedKey, &passedRank, &passedN,
			&headRepo, &headIssue, &headState, &headRef, &headComplete); err != nil {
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

// lockStoredPullRequests takes, for each judged row that would write, the pull request's advisory
// lock, in key order; then locks its head row for no key update, in key order, and reads its
// issue, state and completeness again; then reads the delivery row's issue, inputs mark, head
// repository and updated_at again, in a statement of its own, so it sees every write that
// committed before the head locks were granted. A row whose head row is gone, or whose delivery
// row was written since the judgement, writes nothing this pass.
func lockStoredPullRequests(ctx context.Context, tx pgx.Tx, judged []storedJudgement) error {
	var repos, headRepos []string
	var numbers, headNumbers []int
	for _, j := range judged {
		if j.write == writeNothing {
			continue
		}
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
		from (select distinct `+headLinkReadLockKeyOf("pr.repo")+` as key
			from unnest($1::text[], $2::bigint[]) as pr(repo, number) order by key offset 0) keys`,
		repos, numbers); err != nil {
		return fmt.Errorf("lock the stored pull requests the pass writes: %w", err)
	}
	type key struct {
		repo   string
		number int
	}
	heads := map[key]followedHead{}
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
			var k key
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
		readAt          time.Time
	}
	again := map[key]stored{}
	rows, err := tx.Query(ctx, `
		select pr.repo, pr.number, pr.issue_key, pr.attribution_head_repo, `+attributionInputsUnread+`, pr.updated_at
		from delivery_pull_requests pr
		join unnest($1::text[], $2::int[]) as judged(repo, number) on pr.repo = judged.repo and pr.number = judged.number`,
		repos, numbers)
	if err != nil {
		return fmt.Errorf("read the stored pull requests the pass writes again: %w", err)
	}
	for rows.Next() {
		var k key
		var row stored
		if err := rows.Scan(&k.repo, &k.number, &row.issue, &row.headRepo, &row.unread, &row.readAt); err != nil {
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
		if j.write == writeNothing {
			continue
		}
		row, found := again[key{j.repo, j.number}]
		if !found || !row.readAt.Equal(j.readAt) {
			j.write = writeNothing
			continue
		}
		j.issue, j.headRepo, j.unread = row.issue, row.headRepo, row.unread
		if j.head != nil {
			head, found := heads[key{j.head.repo, j.number}]
			if !found {
				j.write = writeNothing
				continue
			}
			j.head.issue, j.head.state, j.head.complete = head.issue, head.state, head.complete
		}
	}
	return nil
}

// decideStoredWrites decides again, from what lockStoredPullRequests read under its locks, what
// each locked row writes (wants), and holds each head row to one move: where two delivery rows
// follow one head row (two spellings of its repository), the first in the batch's order moves it
// and the other takes the issue it moves to. A row the judgement alone wrote nothing of was not
// locked, and writes nothing whatever it would decide now; the next pass judges it again.
func decideStoredWrites(judged []storedJudgement) {
	type key struct {
		repo   string
		number int
	}
	movedTo := map[key]*string{}
	unheaded := map[key]bool{}
	for i := range judged {
		j := &judged[i]
		if j.write == writeNothing {
			continue
		}
		j.write, j.followed = j.wants()
		switch j.write {
		case writeMoveHead:
			k := key{j.head.repo, j.number}
			if to, seen := movedTo[k]; seen {
				j.write, j.followed = writeFollowHead, to
				if sameText(j.issue, to) {
					j.write = writeNothing
				}
				continue
			}
			movedTo[k] = j.judgement()
		case writeMoveUnheaded:
			k := key{strings.ToLower(j.repo), j.number}
			if unheaded[k] {
				j.write = writeNothing
				continue
			}
			unheaded[k] = true
		}
	}
}

// lockWrittenDeliveryRows locks, for no key update and in key order, the delivery row of each
// row the pass writes, after the owners of its events, and reads its updated_at once more: a row a
// writer that takes neither the advisory lock nor the head row (a re-read of its inputs, an edit's
// stale mark) wrote since writes nothing this pass, and its move, whose events are not appended
// yet, is not made.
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
	type key struct {
		repo   string
		number int
	}
	readAt := map[key]time.Time{}
	rows, err := tx.Query(ctx, `
		select pr.repo, pr.number, pr.updated_at from delivery_pull_requests pr
		join unnest($1::text[], $2::int[]) as written(repo, number) on pr.repo = written.repo and pr.number = written.number
		order by pr.repo collate "C", pr.number
		for no key update of pr`, repos, numbers)
	if err != nil {
		return fmt.Errorf("lock the delivery rows the pass writes: %w", err)
	}
	for rows.Next() {
		var k key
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
		if at, found := readAt[key{j.repo, j.number}]; !found || !at.Equal(j.readAt) {
			j.write = writeNothing
		}
	}
	return nil
}

// wants is what the row writes by the values it holds (AttributePullRequests), and the issue a
// writeFollowHead writes. A row whose inputs wait for a read (attributionInputsUnread) writes
// nothing: the read stores what the walk after it judges.
func (j storedJudgement) wants() (storedWrite, *string) {
	if j.unread {
		return writeNothing, nil
	}
	switch {
	case j.head == nil:
		if !sameText(j.issue, j.judgement()) {
			return writeMoveUnheaded, nil
		}
	case j.head.state == "merged" && !sameText(j.head.issue, j.judgement()):
		return writeMoveHead, nil
	case j.head.complete && !sameText(j.issue, j.head.issue):
		return writeFollowHead, j.head.issue
	}
	return writeNothing, nil
}

// fork is whether the stored inputs name a head repository that is not the pull request's own,
// which a read of GitHub credits to nobody whatever the pull request names (headAttribution).
func (j storedJudgement) fork() bool {
	return j.headRepo != nil && !headInOwnRepository(j.repo, *j.headRepo)
}

// judgement is the issue the stored inputs credit, nil for nobody.
func (j storedJudgement) judgement() *string {
	if j.picked == nil || j.fork() {
		return nil
	}
	return &j.picked.key
}

// source is the source of the judgement, sourceNone where it credits nobody.
func (j storedJudgement) source() attributionSource {
	if j.picked == nil || j.fork() {
		return sourceNone
	}
	return j.picked.source
}

// moveEvents is the move the row's write makes, appended on the issue the pull request leaves and
// on the issue it reaches, each carrying the same payload, as writeHeadAttributionAndLinkRead
// appends a head write's; none where the row moves nothing. A head row's move names the head
// row's repository, as a head write's does, and a move with no head row the delivery row's.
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
	payload := IssuePullRequestAttributionEventPayload{
		Repo: repo, Number: j.number, URL: j.url,
		From: from, To: j.judgement(), Source: string(j.source()), Reason: j.reason(),
	}
	moves := make([]model.Event, 0, 2)
	for _, issue := range []*string{from, j.judgement()} {
		if issue != nil {
			moves = append(moves, model.Event{IssueKey: issue, Type: AttributionEventType, Actor: AttributionEventActor, Payload: payload})
		}
	}
	return moves
}

// reason is the deciding input of the judgement as the stored row names it, as headAttribution
// writes a head write's: a fork's head repository, the deciding candidate's input, and where no
// candidate is held, the first candidate's input and that its issue is not one of the pull
// request's repository.
func (j storedJudgement) reason() string {
	if j.fork() {
		if *j.headRepo == "" {
			return "the head branch names no repository"
		}
		return "the head branch is in " + *j.headRepo + ", not " + j.repo
	}
	ref := ""
	if j.head != nil {
		ref = j.head.ref
	}
	switch {
	case j.picked != nil:
		return j.picked.storedReason(j.url, ref, j.cited)
	case j.passed != nil:
		return j.passed.storedReason(j.url, ref, j.cited) + ", but " + j.passed.key + " is not an issue of " + j.repo
	}
	return noAttributionReason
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
			issue = j.judgement()
		case writeFollowHead:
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

// storedPullIssue is the issue the merge's completion (completePullRequest) stores for pull
// request repo#number, read at url, beside the inputs it read: the issue of the head row the
// delivery row follows (followedHeadJoin), where a read of every source decided it, since a pull
// request's issue is its head row's (AttributePullRequests); where a head row an incomplete write
// left stands, the issue the inputs name (resolveStoredIssueKey), nobody for a fork's head, as
// headAttribution judges it; and where no head row stands, the issue the delivery row already
// holds, nobody for a row not stored yet, since only the walk of the stored rows moves such a row,
// with the move's event. The backfill stores no issue at all (reconcileAttributionInputs).
func (a *Attributor) storedPullIssue(ctx context.Context, pool *store.Pool, repo string, number int, url string, inputs AttributionInputs) (*string, error) {
	var headed, decided bool
	var headIssue, stored *string
	if err := pool.QueryRow(ctx, `
		select h.repo is not null, coalesce(h.attribution_complete, false), h.issue_key,
			(select d.issue_key from delivery_pull_requests d where d.repo = pr.repo and d.number = pr.number)
		from (select $1::text as repo, $2::int as number) pr
		`+followedHeadJoin("pr"), repo, number).Scan(&headed, &decided, &headIssue, &stored); err != nil {
		return nil, fmt.Errorf("read the head row of %s#%d: %w", repo, number, err)
	}
	switch {
	case decided:
		return headIssue, nil
	case !headed:
		return stored, nil
	case inputs.HeadRepo != nil && !headInOwnRepository(repo, *inputs.HeadRepo):
		return nil, nil
	}
	issue, _, err := a.resolveStoredIssueKey(ctx, pool, repo, url, inputs)
	return issue, err
}
