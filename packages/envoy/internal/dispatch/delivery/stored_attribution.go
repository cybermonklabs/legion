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

const moveStoredHeadRow = `update pull_request_heads set issue_key = $3, attribution_source = $4 where repo = $1 and number = $2`

const storedAttributionHeld = "dispatch delivery: the walk of the stored pull requests found locks of pull requests held and left them for a later pass"

type walkHeld map[pullRequestKey]string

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

type storedWrite int

const (
	writeNothing storedWrite = iota
	writeMoveHead
	writeFollow
	writeMoveUnheaded
)

type storedJudgement struct {
	repo           string
	number         int
	url            string
	issue          *string
	unread         bool
	headRepo       *string
	cited          []string
	readAt         time.Time
	picked, passed *attributionCandidate
	head           *followedHead
	owner          ownerRow
	locked         bool
	write          storedWrite
	followed       *string
	mover          int
}

type followedHead struct {
	repo, state, ref string
	issue            *string
	complete         bool
}

type ownerRow struct {
	repo  string
	issue *string
}

func (j storedJudgement) verdict() (*string, attributionSource) {
	return attributedTo(j.repo, j.headRepository(), j.picked)
}

func (j storedJudgement) headRepository() string {
	if j.headRepo == nil {
		return ""
	}
	return *j.headRepo
}

func (j storedJudgement) isOwner() bool {
	return j.owner.repo == j.repo
}

func (j storedJudgement) followedRepo() *string {
	if j.head == nil {
		return nil
	}
	return &j.head.repo
}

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

func moverKey(j storedJudgement) pullRequestKey {
	if j.head != nil {
		return pullRequestKey{j.head.repo, j.number}
	}
	return pullRequestKey{strings.ToLower(j.repo), j.number}
}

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
	if len(try.Locked) == 0 {
		return nil
	}
	for i := range judged {
		for _, event := range judged[i].moveEvents() {
			owner := store.IssueOwner(*event.IssueKey)
			if slices.Contains(try.Locked, owner) {
				held.leave(judged, judged[i], "the owner of "+*event.IssueKey)
				break
			}
		}
	}
	return nil
}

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

// Rows are taken skip locked, so the write waits for no row; a held row is left for the next pass.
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
