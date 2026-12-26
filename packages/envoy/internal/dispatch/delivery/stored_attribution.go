package delivery

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
				issue, source := j.verdict()
				deliverystore.QueueMoveStoredHead(batch, j.head.repo, j.number, issue, string(source))
			}
		}
		deliverystore.QueueWriteStoredRows(batch, writes.repos, writes.numbers, writes.issues, writes.write, writes.readAt)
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

func (j storedJudgement) verdict() (*string, deliverydata.AttributionSource) {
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
	rows, err := deliverystore.JudgeStoredPullRequests(ctx, tx, limit)
	if err != nil {
		return nil, err
	}
	judged := make([]storedJudgement, len(rows))
	for i, row := range rows {
		j := storedJudgement{repo: row.Repo, number: row.Number, url: row.URL, issue: row.Issue,
			readAt: row.ReadAt, unread: row.Unread, headRepo: row.HeadRepo, cited: row.Cited,
			owner: ownerRow{repo: row.Owner.Repo, issue: row.Owner.Issue}, mover: -1}
		if p := row.Picked; p != nil {
			j.picked = &attributionCandidate{key: p.Key, source: p.Source, rank: p.Rank, n: p.N, held: p.Held}
		}
		if p := row.Passed; p != nil {
			j.passed = &attributionCandidate{key: p.Key, source: p.Source, rank: p.Rank, n: p.N, held: p.Held}
		}
		if h := row.Head; h != nil {
			j.head = &followedHead{repo: h.Repo, state: h.State, ref: h.Ref, issue: h.Issue, complete: h.Complete}
		}
		j.write, j.followed = j.wants()
		judged[i] = j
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
	if err := lockStoredPullRequestHeads(ctx, tx, repos, numbers); err != nil {
		return fmt.Errorf("lock the stored pull requests the pass writes: %w", err)
	}
	heads := map[deliverydata.PullRequestKey]deliverystore.FollowedHead{}
	if len(headRepos) > 0 {
		var err error
		heads, err = deliverystore.LockFollowedHeads(ctx, tx, headRepos, headNumbers)
		if err != nil {
			return err
		}
	}
	again, err := deliverystore.ReadStoredAttributionsAgain(ctx, tx, repos, numbers)
	if err != nil {
		return err
	}
	for i := range judged {
		j := &judged[i]
		if !j.locked {
			continue
		}
		row, found := again[deliverydata.PullRequestKey{Repo: j.repo, Number: j.number}]
		if !found || !row.ReadAt.Equal(j.readAt) || !sameText(row.Followed, j.followedRepo()) {
			j.locked = false
			continue
		}
		j.issue, j.headRepo, j.unread, j.owner = row.Issue, row.HeadRepo, row.Unread, ownerRow{repo: row.Owner.Repo, issue: row.Owner.Issue}
		if j.head != nil {
			head, found := heads[deliverydata.PullRequestKey{Repo: j.head.repo, Number: j.number}]
			if !found {
				j.locked = false
				continue
			}
			j.head.issue, j.head.state, j.head.complete = head.Issue, head.State, head.Complete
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
	readAt, err := deliverystore.LockWrittenDeliveryRows(ctx, tx, repos, numbers)
	if err != nil {
		return err
	}
	for i := range judged {
		j := &judged[i]
		if j.write == writeNothing {
			continue
		}
		if at, found := readAt[deliverydata.PullRequestKey{Repo: j.repo, Number: j.number}]; !found || !at.Equal(j.readAt) {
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

func (a *Attributor) storeCompletedPullRequest(ctx context.Context, pool *store.Pool, pr deliverydata.DeliveryPullRequest, mergeEventAt *time.Time) (bool, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, fmt.Errorf("complete %s#%d: %w", pr.Repo, pr.Number, err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := lockHeadLinkReadOf(ctx, tx, pr.Repo, pr.Number); err != nil {
		return false, fmt.Errorf("lock %s#%d: %w", pr.Repo, pr.Number, err)
	}
	if claimed, err := claimEffect(ctx, tx, effectPullRequest); err != nil || !claimed {
		return false, err
	}
	orderedAt := mergeEventAt
	if orderedAt == nil {
		orderedAt = pr.MergedAt
	}
	headed, headIssue, ownerIssue, reopened, err := deliverystore.CompletedHeadCredit(ctx, tx, pr.Repo, pr.Number, orderedAt)
	if err != nil {
		return false, err
	}
	if reopened {
		return false, nil
	}
	stale := false
	pr.IssueKey = ownerIssue
	if headed {
		pr.IssueKey = headIssue
		candidates, err := a.resolveAttributionCandidates(ctx, tx, pr.Repo, pr.URL, *pr.Attribution)
		if err != nil {
			return false, err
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
	if err := upsertPullRequestRow(ctx, tx, pr, stale, mergeEventAt); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

func goneHeadRepository(ctx context.Context, pool *store.Pool, repo string, number int) (string, error) {
	return deliverystore.GoneHeadRepository(ctx, pool, repo, number)
}

func lockStoredPullRequestHeads(ctx context.Context, tx pgx.Tx, repos []string, numbers []int) error {
	return deliverystore.LockStoredPullRequestHeads(ctx, tx, repos, numbers)
}
