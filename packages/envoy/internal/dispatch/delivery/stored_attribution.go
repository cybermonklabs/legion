package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (a *Attributor) AttributePullRequests(ctx context.Context, pool *store.Pool, broker *events.Broker, limit int) (int64, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return 0, fmt.Errorf("attribute stored pull requests: %w", err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := store.LockDeliveryEvidence(ctx, tx); err != nil {
		return 0, fmt.Errorf("attribute stored pull requests: %w", err)
	}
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
	receipts := make([]headCredit, len(judged))
	origins := make([]creditOrigin, len(judged))
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for i, event := range moved {
			if err := broker.QueueAppend(batch, event, func(written model.Event) { moved[i] = written }); err != nil {
				return fmt.Errorf("record a stored pull request's attribution move: %w", err)
			}
		}
		for i, j := range judged {
			if j.write == writeMoveHead {
				issue, source := j.verdict()
				batch.Queue("move the head row", `update pull_request_heads set issue_key = $3, attribution_source = $4
					where repo = $1 and number = $2 returning `+headCreditColumns,
					j.head.repo, j.number, issue, string(source)).QueryRow(func(row pgx.Row) error {
					var err error
					receipts[i], err = scanHeadCredit(row)
					return err
				})
				if j.proven {
					origins[i] = creditWhole
				}
				if source == sourceTaskBinding {
					origins[i] = creditDirect
				}
			}
		}
		batch.Queue("write the stored rows", writeStoredRows,
			writes.repos, writes.numbers, writes.issues, writes.write, writes.readAt)
		return nil
	}); err != nil {
		return 0, fmt.Errorf("attribute stored pull requests: %w", err)
	}
	for i, receipt := range receipts {
		if receipt.found && receipt.complete && origins[i] != 0 {
			if err := certifyCreditOrigin(ctx, tx, judged[i].number, receipt, origins[i]); err != nil {
				return 0, err
			}
		}
	}
	finalized, err := appendStoredFinalized(ctx, tx, broker, judged)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("attribute stored pull requests: %w", err)
	}
	for _, event := range append(moved, finalized...) {
		broker.Publish(event)
	}
	return writes.changed, nil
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
	proven         bool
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
	unidentified   bool
	outdated       bool
}

// keepsIssue answers whether the row keeps the issue it stores because a GitHub repository id was
// unknown (AttributionRuleVersion). The batch query reads that with the verdict, so that an id
// recorded after it cannot give an old verdict the standing of one that knew both ids.
func (j storedJudgement) keepsIssue() bool {
	return j.unidentified && headInOwnRepository(j.repo, j.headRepository())
}

type followedHead struct {
	repo, state, ref string
	issue            *string
	complete         bool
	origin           creditOrigin
	source           attributionSource
	ids              string
	throughFork      bool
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
		var headIDs string
		var throughFork bool
		if err := rows.Scan(&j.repo, &j.number, &j.url, &j.issue, &j.readAt, &j.unread, &j.headRepo, &j.cited,
			&pickedKey, &pickedSource, &pickedRank, &pickedN, &passedKey, &passedRank, &passedN,
			&headRepo, &headIssue, &headState, &headRef, &headComplete, &headIDs, &throughFork, &j.owner.repo, &j.owner.issue, &j.unidentified, &j.proven); err != nil {
			return nil, fmt.Errorf("judge stored pull requests: %w", err)
		}
		if pickedKey != nil {
			j.picked = &attributionCandidate{key: *pickedKey, source: attributionSource(*pickedSource), rank: *pickedRank, n: *pickedN, held: true}
		}
		if passedKey != nil {
			j.passed = &attributionCandidate{key: *passedKey, rank: *passedRank, n: *passedN}
		}
		if headRepo != nil {
			j.head = &followedHead{repo: *headRepo, state: *headState, ref: *headRef, issue: headIssue, complete: *headComplete, ids: headIDs, throughFork: throughFork}
		}
		j.write, j.followed = j.wants()
		judged = append(judged, j)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("judge stored pull requests: %w", err)
	}
	return judged, nil
}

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
	if err := LockRepositoryHeadWrites(ctx, tx, repos); err != nil {
		return fmt.Errorf("serialize finalization of the stored pull requests the pass writes: %w", err)
	}
	if err := lockStoredPullRequestHeads(ctx, tx, repos, numbers); err != nil {
		return fmt.Errorf("lock the stored pull requests the pass writes: %w", err)
	}
	heads := map[pullRequestKey]followedHead{}
	if len(headRepos) > 0 {
		rows, err := tx.Query(ctx, `
			select h.repo, h.number, h.issue_key, h.state, h.attribution_complete, h.attribution_source, coalesce(h.credit_origin, 0), `+headRowIDs+`, h.read_via is not null from pull_request_heads h
			join unnest($1::text[], $2::int[]) as locked(repo, number) on h.repo = locked.repo and h.number = locked.number
			order by h.repo collate "C", h.number
			for no key update of h`, headRepos, headNumbers)
		if err != nil {
			return fmt.Errorf("lock the head rows stored pull requests follow: %w", err)
		}
		for rows.Next() {
			var k pullRequestKey
			var head followedHead
			if err := rows.Scan(&k.repo, &k.number, &head.issue, &head.state, &head.complete, &head.source, &head.origin, &head.ids, &head.throughFork); err != nil {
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
		proven          bool
		followed        *string
		readAt          time.Time
		owner           ownerRow
	}
	again := map[pullRequestKey]stored{}
	rows, err := tx.Query(ctx, `
		select pr.repo, pr.number, pr.issue_key, pr.attribution_head_repo, `+attributionInputsUnread+`, pr.updated_at,
			h.repo, r.repo, r.issue_key,
			coalesce(pr.attribution_keys_version = `+fmt.Sprint(wholeHistoryKeysVersion)+`
				and pr.attribution_keys_head = h.head_sha and pr.attribution_keys_base = h.base_ref
				and pr.attribution_keys_repository_id = h.pull_repository_id
				and pr.attribution_keys_pull_request_id = h.pull_request_id, false)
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
			&row.followed, &row.owner.repo, &row.owner.issue, &row.proven); err != nil {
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
		j.issue, j.headRepo, j.unread, j.owner, j.proven = row.issue, row.headRepo, row.unread, row.owner, row.proven
		if j.head != nil {
			head, found := heads[pullRequestKey{j.head.repo, j.number}]
			if !found {
				j.locked = false
				continue
			}
			j.outdated = !sameText(j.head.issue, head.issue) || j.head.ids != head.ids
			j.head.issue, j.head.state, j.head.complete, j.head.origin, j.head.throughFork = head.issue, head.state, head.complete, head.origin, head.throughFork
			if head.source == sourceTaskBinding && head.issue != nil {
				j.picked = &attributionCandidate{key: *head.issue, source: sourceTaskBinding, rank: rankTaskBinding, held: true}
			}
		}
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
		if !sameText(j.issue, to) && !j.keepsIssue() {
			return writeMoveUnheaded, nil
		}
	case j.isOwner() && !j.head.throughFork && j.head.state == "merged" && (j.head.origin != creditWhole || j.proven) && !j.outdated && !sameText(j.head.issue, to) && !j.keepsIssue():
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

const writeStoredRows = `
	update delivery_pull_requests pr
	set issue_key = case when given.write then given.issue else pr.issue_key end,
		updated_at = case when given.write and pr.issue_key is distinct from given.issue then now() else pr.updated_at end,
		attribution_checked_at = now()
	from unnest($1::text[], $2::int[], $3::text[], $4::boolean[], $5::timestamptz[]) as given(repo, number, issue, write, read_at)
	where pr.repo = given.repo and pr.number = given.number and pr.updated_at = given.read_at`

var errHistoryHeadDue = errors.New("the head needs its own identity or metadata refresh")

func historyTransaction(ctx context.Context, pool *store.Pool, broker *events.Broker, repo string, number int, prior headCredit, apply func(pgx.Tx, headCredit) (headWritten, error)) (headWritten, error) {
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return headWritten{}, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := store.LockDeliveryEvidence(ctx, tx); err != nil {
		return headWritten{}, err
	}
	if err := store.ExecLockWait(ctx, tx, pullRequestHeadWriteLocks, repo, number); err != nil {
		return headWritten{}, err
	}
	held, err := readHeadCredit(ctx, tx, repo, number)
	if err != nil {
		return headWritten{}, err
	}
	if held.found != prior.found || held.found && held.version != prior.version {
		return headWritten{}, errWholeReadNotApplied
	}
	written, applyErr := apply(tx, held)
	if applyErr != nil && !errors.Is(applyErr, errHistoryHeadDue) {
		return headWritten{}, applyErr
	}
	if err := tx.Commit(ctx); err != nil {
		return headWritten{}, err
	}
	for _, event := range written.moved {
		broker.Publish(event)
	}
	if applyErr != nil {
		return written, errWholeReadNotApplied
	}
	return written, nil
}

func (a *Attributor) applyVerifiedHistory(ctx context.Context, pool *store.Pool, broker *events.Broker, read *verifiedHistory, completion *DeliveryPullRequest, listed []DeliveryPullRequest, mergeEventAt *time.Time) (written headWritten, err error) {
	defer func() { noteHistoryApplication(ctx, read, written, err) }()
	if !standAsListed(read.deliveries, listed) {
		return written, errWholeReadNotApplied
	}
	return historyTransaction(ctx, pool, broker, read.repo, read.number, read.prior, func(tx pgx.Tx, held headCredit) (headWritten, error) {
		if completion != nil {
			if reopened, err := reopenedAfter(ctx, tx, *completion, mergeEventAt); err != nil || reopened {
				return headWritten{}, err
			}
		}
		if held.readVia == "" && (held.state == "merged" || held.ids.heldToHead) {
			_, due := read.legacyRecovery(held, false)
			moved := held.head != read.at.sha || held.base != read.at.base
			if held.ids.repositoryID <= 0 || held.ids.pullID <= 0 || !samePullIdentity(held.ids, read.ids) || moved || due {
				if _, err := tx.Exec(ctx, leaveHeadUnread, held.repo, read.number); err != nil {
					return headWritten{}, err
				}
				return headWritten{repo: held.repo, due: true}, errHistoryHeadDue
			}
		}
		if completion != nil {
			if claimed, err := effectClaimed(ctx, tx, effectPullRequest); err != nil || claimed {
				return headWritten{}, err
			}
		}
		written, credit, inputs, err := a.applyHistoryHead(ctx, tx, broker, read, held)
		if err != nil {
			return written, err
		}
		if completion != nil {
			if _, err := claimEffect(ctx, tx, effectPullRequest); err != nil {
				return headWritten{}, err
			}
		}
		won, err := writeHistoryRows(ctx, tx, read, completion, inputs, credit, mergeEventAt)
		if err != nil {
			return headWritten{}, err
		}
		if err := markWholeKeys(ctx, tx, won, read); err != nil {
			return headWritten{}, err
		}
		written.delivered = len(won) > 0
		return written, nil
	})
}

func standAsListed(rows, listed []DeliveryPullRequest) bool {
	return !slices.ContainsFunc(listed, func(expected DeliveryPullRequest) bool {
		return !slices.ContainsFunc(rows, func(row DeliveryPullRequest) bool {
			return row.Repo == expected.Repo && row.UpdatedAt.Equal(expected.UpdatedAt)
		})
	})
}

func reopenedAfter(ctx context.Context, tx pgx.Tx, completion DeliveryPullRequest, mergeEventAt *time.Time) (reopened bool, err error) {
	orderedAt := mergeEventAt
	if orderedAt == nil {
		orderedAt = completion.MergedAt
	}
	err = tx.QueryRow(ctx, `select coalesce(bool_or(reopen_event_at > $3::timestamptz), false)
		from pull_request_heads where lower(repo) = lower($1) and number = $2`, completion.Repo, completion.Number, orderedAt).Scan(&reopened)
	return reopened, err
}

func (a *Attributor) applyHistoryHead(ctx context.Context, tx pgx.Tx, broker *events.Broker, read *verifiedHistory, held headCredit) (headWritten, deliveryCredit, AttributionInputs, error) {
	if held.readVia != "" {
		return followForkHead(ctx, tx, read, held)
	}
	facts := heldFacts(read.repo, read.repo, *read.payload)
	facts.commits, facts.CommitMessages = &read.keys, read.messages
	headRepo := heldHeadRepository(*read.payload, read.repo, read.repo)
	attributed, err := a.headAttribution(ctx, silentLog, tx, facts, headRepo)
	if err != nil {
		return headWritten{}, deliveryCredit{}, AttributionInputs{}, err
	}
	inputs := attributionInputsFrom(facts)
	inputs.HeadRepo = &headRepo
	credit := deliveryCredit{issue: attributed.issueKey}
	written := headWritten{repo: read.repo, credit: held}
	if !held.found {
		var before *string
		for _, row := range read.deliveries {
			if row.Attribution != nil {
				before = row.IssueKey
				break
			}
		}
		if broker != nil && !attributed.keptForID && !sameText(before, credit.issue) {
			moved := attributionMoveEvents(read.repo, read.number, read.payload.HTMLURL, before, credit.issue, attributed.source, attributed.reason)
			if written.moved, err = appendAttributionMoves(ctx, tx, broker, moved); err != nil {
				return headWritten{}, credit, inputs, err
			}
		}
		return written, credit, inputs, nil
	}
	if held.state != "merged" || held.origin != creditWhole || !held.complete || !sameText(held.issue, attributed.issueKey) {
		now := time.Now()
		attributed.history, attributed.commits, attributed.messages = read, &read.keys, read.messages
		head := headRow(held.repo, "", *read.payload, attributed, &now)
		head.commitKeys = &headCommitKeys{head: read.at.sha, base: read.at.base, commitKeys: read.keys}
		head.wholeHistory = true
		head.unreadMarks = read.unreadMarks
		head.attributionCheck = &headAttributionCheck{attributor: a, facts: facts, headRepo: headRepo, clearedForID: attributed.clearedForID}
		written, err = upsertPullRequestHeadInTx(withoutDeliveryID(ctx), tx, broker, head)
		if err != nil {
			return headWritten{}, credit, inputs, err
		}
		if written.due {
			return written, credit, inputs, errHistoryHeadDue
		}
		if written.overtaken || !written.applied && (read.long || held.state != "merged") {
			return headWritten{}, credit, inputs, errWholeReadNotApplied
		}
		if written.applied {
			held = written.credit
		}
	}
	credit.issue = held.issue
	credit.stale = !held.complete && !attributed.clearedForID || !sameText(held.issue, attributed.issueKey)
	if held.source == string(sourceTaskBinding) && held.issue != nil {
		credit.stale = !held.complete
	}
	credit.stale = credit.stale || written.commitsOnly
	return written, credit, inputs, nil
}

func followForkHead(ctx context.Context, tx pgx.Tx, read *verifiedHistory, held headCredit) (headWritten, deliveryCredit, AttributionInputs, error) {
	facts := heldFacts(held.readVia, read.repo, *read.payload)
	facts.commits, facts.CommitMessages = &read.keys, read.messages
	inputs := attributionInputsFrom(facts)
	headRepo := headRepositoryOf(*read.payload, read.repo)
	inputs.HeadRepo = &headRepo
	written := headWritten{repo: held.repo, credit: held}
	if held.state == "open" || held.state == "merged" && read.long && held.origin != creditWhole {
		if _, err := tx.Exec(ctx, leaveHeadUnread, held.repo, read.number); err != nil {
			return headWritten{}, deliveryCredit{}, inputs, err
		}
	}
	return written, deliveryCredit{issue: held.issue}, inputs, nil
}

func writeHistoryRows(ctx context.Context, tx pgx.Tx, read *verifiedHistory, completion *DeliveryPullRequest, inputs AttributionInputs, credit deliveryCredit, mergeEventAt *time.Time) ([]string, error) {
	var sessions []string
	if read.source != historyCached {
		sessions = nonNil(sessionTrailers(read.messages))
	}
	won := make([]string, 0, len(read.deliveries)+1)
	completed := false
	for _, prior := range read.deliveries {
		var spelling string
		var err error
		if completion != nil && (prior.Partial || prior.Repo == completion.Repo) {
			spelling, err = writeHistoryCompletion(ctx, tx, *completion, &prior, inputs, sessions, credit, mergeEventAt)
			completed = completed || prior.Repo == completion.Repo
		} else {
			spelling, err = storeAttributionInputs(ctx, tx, prior.Repo, prior.Number, prior.UpdatedAt, inputs, sessions, &credit, "")
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errWholeReadNotApplied
		}
		if err != nil {
			return nil, err
		}
		won = append(won, spelling)
	}
	if completion != nil && !completed {
		spelling, err := writeHistoryCompletion(ctx, tx, *completion, nil, inputs, sessions, credit, mergeEventAt)
		if err != nil {
			return nil, err
		}
		won = append(won, spelling)
	}
	if len(won) == 0 {
		return nil, errWholeReadNotApplied
	}
	return won, nil
}

func writeHistoryCompletion(ctx context.Context, tx pgx.Tx, row DeliveryPullRequest, prior *DeliveryPullRequest, inputs AttributionInputs, sessions []string, credit deliveryCredit, mergeEventAt *time.Time) (string, error) {
	var expected *time.Time
	if prior != nil {
		row.Repo = prior.Repo
		expected = &prior.UpdatedAt
		if sessions == nil {
			sessions = prior.Sessions
		}
	}
	row.IssueKey, row.Attribution, row.Sessions, row.Partial = credit.issue, &inputs, sessions, false
	spelling, inserted, err := upsertPullRequestRow(ctx, tx, row, credit.stale, mergeEventAt, expected, true)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && inserted != (prior == nil) {
		return "", errWholeReadNotApplied
	}
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `update delivery_pull_requests set attribution_inputs_stale = $3, attribution_title_only_keys = $4 where repo = $1 and number = $2`,
		spelling, row.Number, credit.stale, nonNil(inputs.TitleOnlyKeys)); err != nil {
		return "", err
	}
	return spelling, nil
}

type refusedCompletion struct {
	row          DeliveryPullRequest
	listed       []DeliveryPullRequest
	mergeEventAt *time.Time
}

func (a *Attributor) writeRefusedCompletion(ctx context.Context, tx pgx.Tx, completion refusedCompletion, held headCredit, payload pullRequestPayload) (bool, error) {
	row := completion.row
	if reopened, err := reopenedAfter(ctx, tx, row, completion.mergeEventAt); err != nil || reopened {
		return false, err
	}
	if claimed, err := claimEffect(ctx, tx, effectPullRequest); err != nil || !claimed {
		return false, err
	}
	heldTo, headRepo := row.Repo, heldHeadRepository(payload, row.Repo, row.Repo)
	if held.readVia != "" {
		heldTo, headRepo = held.readVia, headRepositoryOf(payload, row.Repo)
	}
	facts := heldFacts(heldTo, row.Repo, payload)
	before, err := attributionBefore(ctx, tx, row.Repo, row.Number)
	if err != nil {
		return false, err
	}
	credit := deliveryCredit{issue: before.issue, stale: true}
	inputs := attributionInputsFrom(facts)
	inputs.HeadRepo = &headRepo
	rows, err := historyDeliveryRows(ctx, tx, row.Repo, row.Number)
	if err != nil {
		return false, err
	}
	stored := false
	for _, prior := range rows {
		own := prior.Repo == row.Repo
		stored = stored || own
		switch {
		case prior.Partial || own && prior.Attribution == nil:
			_, err = writeHistoryCompletion(ctx, tx, row, &prior, inputs, nil, credit, completion.mergeEventAt)
		case own:
			_, err = tx.Exec(ctx, refreshCompleteRow, row.Repo, row.Number, row.Title, row.URL, row.Author, row.CreatedAt, row.MergedAt,
				row.FirstCommitAt, row.MergeCommitSHA, row.Additions, row.Deletions, row.Rework, completion.mergeEventAt)
		}
		if err != nil {
			return false, err
		}
	}
	if !stored {
		if _, err := writeHistoryCompletion(ctx, tx, row, nil, inputs, nil, credit, completion.mergeEventAt); err != nil {
			return false, err
		}
	}
	return true, nil
}

const refreshCompleteRow = `
	update delivery_pull_requests
	set title = $3, url = $4, author = $5, created_at = $6, merged_at = $7, first_commit_at = $8, merge_commit_sha = $9,
		additions = $10, deletions = $11, rework = $12, merge_event_at = greatest($13::timestamptz, merge_event_at),
		unfetchable_at = null, unfetchable_reason = null,
		updated_at = greatest(clock_timestamp(), updated_at + interval '1 microsecond')
	where repo = $1 and number = $2`

func appendAttributionMoves(ctx context.Context, tx pgx.Tx, broker *events.Broker, moves []model.Event) ([]model.Event, error) {
	if err := broker.LockOwners(ctx, tx, moves...); err != nil {
		return nil, err
	}
	err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for i, event := range moves {
			if err := broker.QueueAppend(batch, event, func(written model.Event) { moves[i] = written }); err != nil {
				return err
			}
		}
		return nil
	})
	return moves, err
}

func historyDeliveryRows(ctx context.Context, db store.Queryer, repo string, number int) ([]DeliveryPullRequest, error) {
	rows, err := db.Query(ctx, `select `+PullRequestColumns+`
		from delivery_pull_requests where lower(repo) = lower($1) and number = $2 order by repo collate "C"`, repo, number)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var aliases []DeliveryPullRequest
	for rows.Next() {
		row, err := ScanPullRequest(rows)
		if err != nil {
			return nil, err
		}
		aliases = append(aliases, row)
	}
	return aliases, rows.Err()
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

func lockStoredPullRequestHeads(ctx context.Context, tx pgx.Tx, repos []string, numbers []int) error {
	return store.ExecLockWait(ctx, tx, `
		select pg_advisory_xact_lock(key)
		from (select distinct `+refs.PullRequestHeadLockKeyOf("pr.repo")+` as key
			from unnest($1::text[], $2::bigint[]) as pr(repo, number) order by key offset 0) keys`,
		repos, numbers)
}
