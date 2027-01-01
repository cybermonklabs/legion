package delivery

import (
	"context"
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

const attributionMovesTogether = 25

// AttributePullRequests resolves the credit of up to limit stored rows again, those checked longest ago first, and returns
// how many it changed. It commits after every attributionMovesTogether rows that it credits anew, because until then it holds
// the locks on the issues and links that they name, and a person's save waits for those no longer than store.SaveLockWait.
// The rows of one pull request share a transaction, since one of them moves the head that the others follow. After an error, the
// changes of its transactions before stay.
func (a *Attributor) AttributePullRequests(ctx context.Context, pool *store.Pool, broker *events.Broker, limit int) (int64, error) {
	var changed int64
	for more := true; more && limit > 0; {
		var taken int
		var moved int64
		var err error
		if taken, moved, more, err = a.attributeTogether(ctx, pool, broker, limit); err != nil {
			return changed, fmt.Errorf("attribute stored pull requests: %w", err)
		}
		changed += moved
		limit -= taken
	}
	return changed, nil
}

func (a *Attributor) attributeTogether(ctx context.Context, pool *store.Pool, broker *events.Broker, limit int) (taken int, changed int64, more bool, err error) {
	var judged []storedJudgement
	var recorded []model.Event
	err = retryFinalizationOwners(ctx, func(ahead []store.Owner) error {
		var owners []store.Owner
		return pool.InBackground(ctx, store.BackgroundStep{
			Name:    "stored-attribution",
			Options: pgx.TxOptions{IsoLevel: pgx.ReadCommitted},
			Opening: func(ctx context.Context, tx pgx.Tx, most int) error {
				if err := duty.CheckFence(ctx, tx); err != nil {
					return err
				}
				found, err := a.judgeStoredPullRequests(ctx, tx, limit)
				if err != nil {
					return err
				}
				if judged = movesTogether(found); most > 0 {
					judged = pullRequestsUpToMoves(judged, most)
				}
				more = len(judged) < len(found)
				if err := lockStoredPullRequests(ctx, tx, judged); err != nil {
					return err
				}
				if broker != nil {
					predicted, err := predictedStoredFinalizationOwners(ctx, tx, judged)
					if err != nil {
						return err
					}
					owners = slices.Concat(ahead, predicted, finalizedEventOwners(moveEventsOf(judged)))
					if err := store.LockOwners(ctx, tx, owners...); err != nil {
						return err
					}
				}
				return readLockedPullRequests(ctx, tx, judged)
			},
			Work: func(ctx context.Context, tx pgx.Tx) (err error) {
				changed, recorded, err = writeStoredPullRequests(ctx, tx, broker, judged, owners)
				return err
			},
		})
	})
	if err != nil {
		return 0, 0, false, err
	}
	for _, event := range recorded {
		broker.Publish(event)
	}
	return len(judged), changed, more, nil
}

func writeStoredPullRequests(ctx context.Context, tx pgx.Tx, broker *events.Broker, judged []storedJudgement, owners []store.Owner) (changed int64, recorded []model.Event, err error) {
	decideStoredWrites(judged)
	if broker != nil {
		if err := requireFinalizationOwners(owners, moveEventsOf(judged)); err != nil {
			return 0, nil, err
		}
	}
	if err := lockWrittenDeliveryRows(ctx, tx, judged); err != nil {
		return 0, nil, err
	}
	var moved []model.Event
	if broker != nil {
		moved = moveEventsOf(judged)
	}
	writes := storedWrites(judged)
	if err := writeStoredAttribution(ctx, tx, broker, judged, moved, writes); err != nil {
		return 0, nil, err
	}
	finalized, err := appendStoredFinalized(ctx, tx, broker, judged, owners)
	return writes.changed, append(moved, finalized...), err
}

func writeStoredAttribution(ctx context.Context, tx pgx.Tx, broker *events.Broker, judged []storedJudgement, moved []model.Event, writes storedRowWrites) error {
	return store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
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
		batch.Queue("write the stored rows", writeStoredRows,
			writes.repos, writes.numbers, writes.issues, writes.write, writes.readAt)
		batch.Queue("mark unchanged stored rows checked", markStoredRowsChecked,
			writes.repos, writes.numbers, writes.issues, writes.write, writes.readAt)
		return nil
	})
}

func (j storedJudgement) pullRequest() PullRequestKey {
	return PullRequestKey{Repo: refs.RepoKey(j.repo), Number: j.number}
}

func movesTogether(judged []storedJudgement) []storedJudgement {
	moves := map[PullRequestKey]int{}
	for _, j := range judged {
		if j.write != writeNothing {
			moves[j.pullRequest()]++
		}
	}
	together, taken, count := make([]storedJudgement, 0, len(judged)), map[PullRequestKey]bool{}, 0
	for _, j := range judged {
		if pull := j.pullRequest(); moves[pull] > 0 && !taken[pull] {
			if count >= attributionMovesTogether {
				continue
			}
			taken[pull], count = true, count+moves[pull]
		}
		together = append(together, j)
	}
	return together
}

func pullRequestsUpToMoves(judged []storedJudgement, most int) []storedJudgement {
	kept := upToMoves(judged, most)
	taken := map[PullRequestKey]bool{}
	for _, j := range kept {
		taken[j.pullRequest()] = true
	}
	for _, j := range judged[len(kept):] {
		if taken[j.pullRequest()] {
			kept = append(slices.Clip(kept), j)
		}
	}
	return kept
}

func upToMoves(judged []storedJudgement, most int) []storedJudgement {
	issues := map[string]bool{}
	for index := range judged {
		before := len(issues)
		for _, event := range judged[index].moveEvents() {
			issues[*event.IssueKey] = true
		}
		if before > 0 && len(issues) > max(most, before) {
			return judged[:index]
		}
	}
	return judged
}

func moveEventsOf(judged []storedJudgement) []model.Event {
	var moved []model.Event
	for i := range judged {
		moved = append(moved, judged[i].moveEvents()...)
	}
	return moved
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
	source           attributionSource
	ids              string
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
		if err := rows.Scan(&j.repo, &j.number, &j.url, &j.issue, &j.readAt, &j.unread, &j.headRepo, &j.cited,
			&pickedKey, &pickedSource, &pickedRank, &pickedN, &passedKey, &passedRank, &passedN,
			&headRepo, &headIssue, &headState, &headRef, &headComplete, &headIDs, &j.owner.repo, &j.owner.issue, &j.unidentified); err != nil {
			return nil, fmt.Errorf("judge stored pull requests: %w", err)
		}
		if pickedKey != nil {
			j.picked = &attributionCandidate{key: *pickedKey, source: attributionSource(*pickedSource), rank: *pickedRank, n: *pickedN, held: true}
		}
		if passedKey != nil {
			j.passed = &attributionCandidate{key: *passedKey, rank: *passedRank, n: *passedN}
		}
		if headRepo != nil {
			j.head = &followedHead{repo: *headRepo, state: *headState, ref: *headRef, issue: headIssue, complete: *headComplete, ids: headIDs}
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
	var repos []string
	var numbers []int
	for i := range judged {
		j := &judged[i]
		if j.locked = writing[pullRequestKey{strings.ToLower(j.repo), j.number}]; j.locked {
			repos, numbers = append(repos, j.repo), append(numbers, j.number)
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
	return nil
}

func readLockedPullRequests(ctx context.Context, tx pgx.Tx, judged []storedJudgement) error {
	var repos, headRepos []string
	var numbers, headNumbers []int
	for _, j := range judged {
		if !j.locked {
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
	heads := map[pullRequestKey]followedHead{}
	if len(headRepos) > 0 {
		if err := store.ReadLockedRows(ctx, tx, func(row pgx.CollectableRow) error {
			var k pullRequestKey
			var head followedHead
			err := row.Scan(&k.repo, &k.number, &head.issue, &head.state, &head.complete, &head.source, &head.ids)
			heads[k] = head
			return err
		}, `
			select h.repo, h.number, h.issue_key, h.state, h.attribution_complete, h.attribution_source, `+headRowIDs+` from pull_request_heads h
			join unnest($1::text[], $2::int[]) as locked(repo, number) on h.repo = locked.repo and h.number = locked.number
			order by h.repo collate "C", h.number
			for no key update of h`, headRepos, headNumbers); err != nil {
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
			j.outdated = !sameText(j.head.issue, head.issue) || j.head.ids != head.ids
			j.head.issue, j.head.state, j.head.complete = head.issue, head.state, head.complete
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
	var pulls []PullRequestKey
	var repos []string
	var numbers []int
	for _, j := range judged {
		if j.write != writeNothing {
			pulls = append(pulls, PullRequestKey{Repo: j.repo, Number: j.number})
			repos, numbers = append(repos, j.repo), append(numbers, j.number)
		}
	}
	if len(pulls) == 0 {
		return nil
	}
	if err := lockPullRequestRows(ctx, tx, pulls...); err != nil {
		return err
	}
	if err := lockUnfoundItemSources(ctx, tx, repos, numbers); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `
		select pr.repo, pr.number, pr.updated_at from delivery_pull_requests pr
		join unnest($1::text[], $2::int[]) as written(repo, number) on pr.repo = written.repo and pr.number = written.number`, repos, numbers)
	if err != nil {
		return fmt.Errorf("read the delivery rows that the pass holds: %w", err)
	}
	readAt := map[PullRequestKey]time.Time{}
	var pull PullRequestKey
	var at time.Time
	if _, err := pgx.ForEachRow(rows, []any{&pull.Repo, &pull.Number, &at}, func() error { readAt[pull] = at; return nil }); err != nil {
		return fmt.Errorf("read the delivery rows that the pass holds: %w", err)
	}
	for i := range judged {
		j := &judged[i]
		if j.write == writeNothing {
			continue
		}
		if at, found := readAt[PullRequestKey{Repo: j.repo, Number: j.number}]; !found || !at.Equal(j.readAt) {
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
	case j.isOwner() && j.head.state == "merged" && !j.outdated && !sameText(j.head.issue, to) && !j.keepsIssue():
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
		write := j.write != writeNothing && !sameText(j.issue, issue)
		if write {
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
	set issue_key = given.issue, updated_at = now(), attribution_checked_at = now()
	from unnest($1::text[], $2::int[], $3::text[], $4::boolean[], $5::timestamptz[]) as given(repo, number, issue, write, read_at)
	where given.write and pr.repo = given.repo and pr.number = given.number and pr.updated_at = given.read_at`

const markStoredRowsChecked = `
	update delivery_pull_requests pr
	set attribution_checked_at = now()
	from unnest($1::text[], $2::int[], $3::text[], $4::boolean[], $5::timestamptz[]) as given(repo, number, issue, write, read_at)
	where not given.write and pr.repo = given.repo and pr.number = given.number and pr.updated_at = given.read_at`

func (a *Attributor) storeCompletedPullRequest(ctx context.Context, pool *store.Pool, pr DeliveryPullRequest, mergeEventAt *time.Time) (bool, error) {
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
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
	var headed, reopened bool
	var headIssue, ownerIssue, headSource *string
	var heldRepositoryID int64
	if err := tx.QueryRow(ctx, `
		select h.repo is not null, h.issue_key, r.issue_key,
			coalesce(h.reopen_event_at > $3::timestamptz, false), h.attribution_source,
			coalesce(h.held_repository_id, h.pull_repository_id, 0)
		from (select $1::text as repo, $2::int as number) pr
		`+followedHeadJoin("pr")+`
		`+ownerRowJoin("pr"), pr.Repo, pr.Number, orderedAt).Scan(&headed, &headIssue, &ownerIssue, &reopened, &headSource, &heldRepositoryID); err != nil {
		return false, fmt.Errorf("read the head row of %s#%d: %w", pr.Repo, pr.Number, err)
	}
	if reopened {
		return false, nil
	}
	stale := false
	pr.IssueKey = ownerIssue
	if headed {
		pr.IssueKey = headIssue
		inputs := *pr.Attribution
		inputs.pull, inputs.ids.repositoryID = PullRequestKey{Repo: pr.Repo, Number: pr.Number}, heldRepositoryID
		candidates, err := a.resolveAttributionCandidates(ctx, tx, pr.Repo, pr.URL, inputs)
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
		// The row carries no pull request ids of its own, so a binding's credit, which a write gave
		// the head by its ids, stands as the pass over stored rows keeps it (readLockedPullRequests).
		if headSource != nil && *headSource == string(sourceTaskBinding) && headIssue != nil {
			verdict = headIssue
		}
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

var lockItemSources = `
	select public.lock_unfound_item_sources($1::text[], $2::bigint[], $3::text[],
		array(select ` + store.GitHubItemNamed("cited.url") + ` from unnest($4::text[]) cited(url) where ` + store.GitHubItemOfLink("cited.url") + ` is not null))`

func lockUnfoundItemSources(ctx context.Context, tx pgx.Tx, repos []string, numbers []int, storing ...PullRequestHead) error {
	keys, cited := []string{}, []string{}
	for _, head := range storing {
		named, addresses := head.itemSources()
		keys, cited = append(keys, named...), append(cited, addresses...)
	}
	if len(numbers) < 2 && len(keys) == 0 && len(cited) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, lockItemSources, repos, numbers, keys, cited); err != nil {
		return fmt.Errorf("lock the issues and links that %d pull requests name before they are stored: %w", len(numbers), err)
	}
	return nil
}

func lockStoredPullRequestHeads(ctx context.Context, tx pgx.Tx, repos []string, numbers []int) error {
	args := make([]string, len(repos))
	for index, repo := range repos {
		args[index] = store.PullRequestHeadLockArg(repo, numbers[index])
	}
	if err := store.LockAdvisories(ctx, tx, store.PullRequestHeadAdvisoryKey, args); err != nil {
		return err
	}
	return markPullRequestWriter(ctx, tx, repos, numbers)
}
