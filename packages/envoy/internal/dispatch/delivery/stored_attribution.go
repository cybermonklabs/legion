package delivery

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const attributionPortion = 100

func (a *Attributor) AttributePullRequests(ctx context.Context, pool *store.Pool, broker *events.Broker, limit int) (changed int64, err error) {
	ctx = store.WithBackgroundPass(ctx)
	if err := pool.QueryRow(ctx, `
		select count(*) from (select from delivery_pull_requests where attribution_title_keys is not null limit $1) stored
	`, limit).Scan(&limit); err != nil {
		return 0, fmt.Errorf("count the stored pull requests of a pass: %w", err)
	}
	for limit > 0 {
		rounds, portion := 1, min(limit, attributionPortion)
		limit -= portion
		for ; rounds > 0; rounds-- {
			stored, left, err := a.attributeUpTo(ctx, pool, broker, portion)
			if err != nil {
				return changed, fmt.Errorf("attribute stored pull requests: %w", err)
			}
			changed += stored
			if left > 0 {
				rounds, portion = left+1, 1
			}
		}
	}
	return changed, nil
}

func (a *Attributor) attributeUpTo(ctx context.Context, pool *store.Pool, broker *events.Broker, limit int) (changed int64, left int, err error) {
	var moved, finalized []model.Event
	var writes storedRowWrites
	err = pool.InBackground(ctx, store.BackgroundStep{
		Name:    "stored-attribution",
		Options: pgx.TxOptions{IsoLevel: pgx.ReadCommitted},
		Opening: func(ctx context.Context, tx pgx.Tx, most int) (err error) {
			judged, err := a.judgeStoredPullRequests(ctx, tx, limit)
			if err != nil {
				return err
			}
			batch := len(judged)
			if most > 0 {
				judged = upToLocks(judged, most)
			}
			left = batch - len(judged)
			if err := lockStoredPullRequests(ctx, tx, judged); err != nil {
				return err
			}
			decideStoredWrites(judged)
			if broker != nil {
				if err := broker.LockOwners(ctx, tx, moveEventsOf(judged)...); err != nil {
					return err
				}
			}
			if err := lockWrittenDeliveryRows(ctx, tx, judged); err != nil {
				return err
			}
			moved = nil
			if broker != nil {
				moved = moveEventsOf(judged)
			}
			writes = storedWrites(judged)
			if err := writeStoredAttribution(ctx, tx, broker, judged, moved, writes); err != nil {
				return err
			}
			finalized, err = appendStoredFinalized(ctx, tx, broker, judged)
			return err
		},
		Work: func(context.Context, pgx.Tx) error { return nil },
	})
	if err != nil {
		return 0, 0, err
	}
	broker.Publish(append(moved, finalized...)...)
	return writes.changed, left, nil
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
		return nil
	})
}

func upToLocks(judged []storedJudgement, most int) []storedJudgement {
	pulls, issues := map[pullRequestKey]bool{}, map[string]bool{}
	for index, j := range judged {
		before := len(issues)
		if j.write != writeNothing {
			pulls[pullRequestKey{strings.ToLower(j.repo), j.number}] = true
		}
		for _, event := range j.moveEvents() {
			issues[*event.IssueKey] = true
		}
		if len(pulls) > most || before > 0 && len(issues) > max(most, before) {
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
	heldID         int64
	picked, passed *attributionCandidate
	head           *followedHead
	owner          ownerRow
	locked         bool
	write          storedWrite
	followed       *string
	mover          int
	identified     bool
	in             identityIn
	out            identityOut
	unidentified   bool
	outdated       bool
}

func (j storedJudgement) keepsIssue() bool {
	heldID := j.heldID
	if j.out.fork && heldID != j.out.writeID {
		heldID = 0
	}
	return j.unidentified && canKeepUnidentifiedCredit(j.identified && j.out.answer == identitySame, j.out.fork, heldID) && !declaresIssue(j.picked)
}

type followedHead struct {
	repo, state, ref string
	issue            *string
	complete         bool
	stored           storedHead
	source           attributionSource
	ids              string
}

type ownerRow struct {
	repo  string
	issue *string
}

func (j storedJudgement) verdict() (*string, attributionSource) {
	if !j.identified || j.out.answer != identitySame {
		return nil, sourceNone
	}
	return attributedTo(j.out.heldName, j.out.heldName, j.picked)
}

func (j storedJudgement) reasonRepositories() (string, string) {
	if j.identified && j.out.answer == identitySame {
		return j.out.heldName, j.out.heldName
	}
	return j.repo, j.headRepository()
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

type storedIdentity struct {
	identified bool
	in         identityIn
	out        identityOut
}

func (a *Attributor) readStoredIdentities(ctx context.Context, tx pgx.Tx, limit int) ([]pullRequestKey, map[pullRequestKey]storedIdentity, error) {
	rows, err := tx.Query(ctx, a.batchInputsQuery, limit)
	if err != nil {
		return nil, nil, fmt.Errorf("read the stored pull requests' head repositories: %w", err)
	}
	defer rows.Close()
	var keys []pullRequestKey
	identities := map[pullRequestKey]storedIdentity{}
	for rows.Next() {
		var k pullRequestKey
		var attributionHeadRepo *string
		var headed bool
		var head storedHead
		if err := rows.Scan(&k.repo, &k.number, &attributionHeadRepo, &headed, &head.name, &head.readVia, &head.id, &head.issueKey, &head.refusedID); err != nil {
			return nil, nil, fmt.Errorf("read the stored pull requests' head repositories: %w", err)
		}
		in, identified := storedPassIdentity(k.repo, attributionHeadRepo, head)
		identity := storedIdentity{identified: identified, in: in}
		if identified {
			identity.out = headIdentity(in)
		}
		keys, identities[k] = append(keys, k), identity
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the stored pull requests' head repositories: %w", err)
	}
	return keys, identities, nil
}

func (a *Attributor) judgeStoredPullRequests(ctx context.Context, tx pgx.Tx, limit int) ([]storedJudgement, error) {
	keys, identities, err := a.readStoredIdentities(ctx, tx, limit)
	if err != nil || len(keys) == 0 {
		return nil, err
	}
	repos, numbers := make([]string, len(keys)), make([]int, len(keys))
	fork := make([]bool, len(keys))
	for index, k := range keys {
		identity := identities[k]
		repos[index], numbers[index] = k.repo, k.number
		fork[index] = identity.identified && identity.out.fork
	}
	rows, err := tx.Query(ctx, a.batchQuery, repos, numbers, fork)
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
			&headRepo, &headIssue, &headState, &headRef, &headComplete, &headIDs, &j.owner.repo, &j.owner.issue,
			&j.heldID, &j.unidentified); err != nil {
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
		identity := identities[pullRequestKey{j.repo, j.number}]
		j.identified, j.in, j.out = identity.identified, identity.in, identity.out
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
		if err := store.ReadLockedRows(ctx, tx, func(row pgx.CollectableRow) error {
			var k pullRequestKey
			var head followedHead
			err := row.Scan(&k.repo, &k.number, &head.issue, &head.state, &head.complete, &head.source, &head.ids,
				&head.stored.name, &head.stored.readVia, &head.stored.id, &head.stored.refusedID)
			heads[k] = head
			return err
		}, `
			select h.repo, h.number, h.issue_key, h.state, h.attribution_complete, h.attribution_source, `+headRowIDs+`,
				coalesce(nullif(h.head_repo, ''), nullif(h.read_via, ''), ''), coalesce(h.read_via, ''), `+storedHeadIdentityID("h")+`,
				coalesce(h.head_repository_refused_id, 0)
			from pull_request_heads h
			join unnest($1::text[], $2::int[]) as locked(repo, number) on h.repo = locked.repo and h.number = locked.number
			order by h.repo collate "C", h.number
			for no key update of h`, headRepos, headNumbers); err != nil {
			return fmt.Errorf("lock the head rows stored pull requests follow: %w", err)
		}
	}
	type stored struct {
		issue, headRepo *string
		heldID          int64
		unread          bool
		followed        *string
		readAt          time.Time
		owner           ownerRow
	}
	again := map[pullRequestKey]stored{}
	rows, err := tx.Query(ctx, `
		select pr.repo, pr.number, pr.issue_key, pr.attribution_head_repo, `+attributionInputsUnread+`, pr.updated_at,
			h.repo, r.repo, r.issue_key, `+storedHeldRepositoryID("s", "pr.attribution_head_repo")+`
		from delivery_pull_requests pr
			join unnest($1::text[], $2::int[]) as judged(repo, number) on pr.repo = judged.repo and pr.number = judged.number
			`+followedHeadJoin("pr")+`
			`+ownerRowJoin("pr")+`
			left join pull_request_heads s on s.repo = h.repo and s.number = pr.number`, repos, numbers)
	if err != nil {
		return fmt.Errorf("read the stored pull requests the pass writes again: %w", err)
	}
	for rows.Next() {
		var k pullRequestKey
		var row stored
		if err := rows.Scan(&k.repo, &k.number, &row.issue, &row.headRepo, &row.unread, &row.readAt,
			&row.followed, &row.owner.repo, &row.owner.issue, &row.heldID); err != nil {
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
		if !found || !row.readAt.Equal(j.readAt) || !sameText(row.followed, j.followedRepo()) || row.heldID != j.heldID {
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
			lockedHead := head.stored
			if head.issue != nil {
				lockedHead.issueKey = *head.issue
			}
			in, identified := storedPassIdentity(j.repo, row.headRepo, lockedHead)
			if identified != j.identified || identified && (!strings.EqualFold(in.headName, j.in.headName) || headIdentity(in) != j.out) {
				j.locked = false
				continue
			}
			if head.source == sourceTaskBinding && head.issue != nil {
				// A binding's credit stands, as on main, except for a fork's pull request held to its
				// head repository: that keeps it only where the head repository's ID holds the issue.
				held := !identified || !j.out.fork
				if !held && j.out.answer == identitySame && row.heldID > 0 {
					var err error
					if held, _, err = RepositoryIDHeld(ctx, tx, *head.issue, row.heldID); err != nil {
						return err
					}
				}
				if held {
					j.picked = &attributionCandidate{key: *head.issue, source: sourceTaskBinding, rank: rankTaskBinding, held: true}
				}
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
	if err := store.ReadLockedRows(ctx, tx, func(row pgx.CollectableRow) error {
		var k pullRequestKey
		var at time.Time
		err := row.Scan(&k.repo, &k.number, &at)
		readAt[k] = at
		return err
	}, `
		select pr.repo, pr.number, pr.updated_at from delivery_pull_requests pr
		join unnest($1::text[], $2::int[]) as written(repo, number) on pr.repo = written.repo and pr.number = written.number
		order by pr.repo collate "C", pr.number
		for no key update of pr`, repos, numbers); err != nil {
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
	case j.isOwner() && j.head.state == "merged" && !j.outdated && j.out.answer != identityUnknown && !sameText(j.head.issue, to) && !j.keepsIssue():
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
	reasonRepo, reasonHead := j.reasonRepositories()
	reason := attributionReasonOf(reasonRepo, reasonHead, j.picked, j.passed, func(candidate attributionCandidate) string {
		return candidate.decidingInput(j.url, ref, j.cited, nil)
	})
	if reason == noAttributionReason && j.identified && j.out.fork {
		reason = "no source names an issue of " + j.out.heldName + ", the repository of the pull request's head"
	}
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

func (a *Attributor) storeCompletedPullRequest(ctx context.Context, pool *store.Pool, pr DeliveryPullRequest, mergeEventAt *time.Time, brokers ...*events.Broker) (bool, error) {
	tx, err := pool.BeginInTurn(store.WithoutTurnRequest(ctx), func(ctx context.Context, tx pgx.Tx) error {
		if err := duty.CheckFence(ctx, tx); err != nil {
			return err
		}
		if err := LockRepositoryHeadWrites(ctx, tx, []string{pr.Repo}); err != nil {
			return err
		}
		if err := lockHeadLinkReadOf(ctx, tx, pr.Repo, pr.Number); err != nil {
			return err
		}
		if len(brokers) == 0 || brokers[0] == nil {
			return nil
		}
		// A head repository refusal tells the head row's issue (writeHeadRepositoryRefusal), and a
		// write in its turn takes each owner's lock in its opening, so the opening locks that issue.
		var issue *string
		if err := tx.QueryRow(ctx, `select h.issue_key from (select $1::text as repo, $2::int as number) pr
			`+followedHeadJoin("pr"), pr.Repo, pr.Number).Scan(&issue); err != nil {
			return fmt.Errorf("read the issue of the head of %s#%d: %w", pr.Repo, pr.Number, err)
		}
		if issue == nil {
			return nil
		}
		return store.LockOwners(ctx, tx, store.IssueOwner(*issue))
	})
	if err != nil {
		return false, fmt.Errorf("complete %s#%d: %w", pr.Repo, pr.Number, err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	// A receipt records an earlier write. The current classification can restore or update the row.
	if _, err := claimEffect(ctx, tx, effectPullRequest); err != nil {
		return false, err
	}
	orderedAt := mergeEventAt
	if orderedAt == nil {
		orderedAt = pr.MergedAt
	}
	var headRepo, headIssue, ownerIssue, headSource *string
	var head storedHead
	var headEventAt *time.Time
	var heldID int64
	var attributionHeadRepo *string
	if pr.Attribution != nil {
		attributionHeadRepo = pr.Attribution.HeadRepo
	}
	var reopened bool
	if err := tx.QueryRow(ctx, `
		select h.repo, s.issue_key, r.issue_key,
			coalesce(s.reopen_event_at > $3::timestamptz, false), s.attribution_source, s.event_at,
			pull_request_head_repository('', s.head_repo, s.read_via), `+storedHeadIdentityID("s")+`,
			coalesce(`+heldRepositoryIDSQL("s", "$4::text")+`, 0), coalesce(s.head_repository_refused_id, 0),
			coalesce(s.pull_request_id, 0)
		from (select $1::text as repo, $2::int as number) pr
		`+followedHeadJoin("pr")+`
		`+ownerRowJoin("pr")+`
		left join lateral (
			select s.* from pull_request_heads s where s.repo = h.repo and s.number = pr.number
			for no key update
		) s on true`, pr.Repo, pr.Number, orderedAt, attributionHeadRepo).Scan(&headRepo, &headIssue, &ownerIssue, &reopened,
		&headSource, &headEventAt, &head.name, &head.id, &heldID, &head.refusedID, &head.pullID); err != nil {
		return false, fmt.Errorf("read the head row of %s#%d: %w", pr.Repo, pr.Number, err)
	}
	if reopened {
		return false, nil
	}
	var moved []model.Event
	var broker *events.Broker
	if len(brokers) > 0 {
		broker = brokers[0]
	}
	stale, refused, replaced := false, false, false
	pr.IssueKey = ownerIssue
	if headRepo != nil {
		pr.IssueKey = headIssue
		observed := pr.completionHead
		overtaken := (observed.before != nil && !observed.before.sameRow(head)) ||
			(observed.eventAt != nil && headEventAt != nil && observed.eventAt.Before(*headEventAt))
		// GitHub answered another pull request at this number (an id the head row does not hold):
		// its head repository and inputs say nothing of the row's pull request. The completion
		// neither stamps nor clears the row's refusal and judges no credit; the delivery row takes
		// the answer, as on main, whose completion wrote no head row. Its inputs are not marked
		// stale: a read of them asks GitHub for the head row's pull request, which the number no
		// longer serves (fetchAttributionFacts answers errAnotherPullRequest), and only stores the
		// row's inputs back (storeReplacedAttributionInputs), so the mark would cost that read for
		// nothing.
		replaced = differentPullRequestIDs(observed.pullID, head.pullID)
		if attributionHeadRepo == nil {
			attributionHeadRepo = &pr.Repo
		}
		in, _ := storedPassIdentity(pr.Repo, attributionHeadRepo, head)
		refusedID := head.refusedID
		if observed.repositoryID > 0 && !overtaken && !replaced {
			in.headID = observed.repositoryID
		}
		out := observedHeadIdentity(in)
		if in.headID > 0 {
			refusedID = out.refusedID
		}
		refused = refusedID > 0
		if !replaced && (refusedID != head.refusedID || refused && headIssue != nil) {
			moved, err = writeHeadRepositoryRefusal(ctx, tx, broker, *headRepo,
				PullRequestKey{Repo: *headRepo, Number: pr.Number}, pr.URL, refusedID, headIssue)
			if err != nil {
				return false, err
			}
		}
		if refused {
			pr.IssueKey = nil
		}
		stale = !replaced && (overtaken || refused)
		if !stale && !replaced && pr.Attribution != nil {
			verdict, err := a.completedAttribution(ctx, tx, pr, out, heldID, headSource, headIssue)
			if err != nil {
				return false, err
			}
			stale = !sameText(verdict, headIssue)
		}
	}
	if err := upsertPullRequestRow(ctx, tx, pr, stale, mergeEventAt); err != nil {
		return false, err
	}
	if refused && !replaced {
		if _, err := tx.Exec(ctx, followHeadIssue, *headRepo, pr.Number, nil); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	for _, event := range moved {
		broker.Publish(event)
	}
	return true, nil
}

func (a *Attributor) completedAttribution(ctx context.Context, tx pgx.Tx, pr DeliveryPullRequest, out identityOut, heldID int64, headSource, headIssue *string) (*string, error) {
	taskBound := headSource != nil && *headSource == string(sourceTaskBinding) && headIssue != nil
	// A binding's credit of a pull request whose head is its own repository's stands, as on main.
	if taskBound && !out.fork {
		return headIssue, nil
	}
	if out.answer != identitySame {
		return nil, nil
	}
	inputs := *pr.Attribution
	inputs.pull = PullRequestKey{Repo: pr.Repo, Number: pr.Number}
	if out.fork {
		inputs = inputs.HeldTo()
	}
	inputs.ids.heldToHead, inputs.ids.headRepositoryID = true, heldID
	candidates, err := a.resolveAttributionCandidates(ctx, tx, pr.Repo, pr.Repo, pr.URL, inputs)
	if err != nil {
		return nil, err
	}
	// A fork's pull request held to its head repository keeps a binding's credit only where that
	// repository's ID holds the issue.
	if taskBound && heldID > 0 {
		held, _, err := RepositoryIDHeld(ctx, tx, *headIssue, heldID)
		if err != nil {
			return nil, err
		}
		if held {
			return headIssue, nil
		}
	}
	if i := firstHeldCandidate(candidates); i >= 0 {
		issue, _ := attributedTo(out.heldName, out.heldName, &candidates[i])
		return issue, nil
	}
	return nil, nil
}

func observedHeadIdentity(in identityIn) identityOut {
	// Compare the IDs even if the observed name is now the pull request's repository.
	if !differentPullRequestIDs(in.pullID, in.stored.pullID) &&
		in.headID > 0 && in.stored.id > 0 && in.headID != in.stored.id {
		return identityOut{answer: identityOther, fork: true, writeName: in.stored.name, writeID: in.stored.id, refusedID: in.headID}
	}
	return headIdentity(in)
}

func writeHeadRepositoryRefusal(ctx context.Context, tx pgx.Tx, broker *events.Broker, storedRepo string, pull PullRequestKey, url string, refusedID int64, issues ...*string) ([]model.Event, error) {
	var moved []model.Event
	if broker != nil && refusedID > 0 {
		seen := make(map[string]bool, len(issues))
		for _, issue := range issues {
			if issue == nil || seen[*issue] {
				continue
			}
			seen[*issue] = true
			moved = append(moved, attributionMoveEvents(pull.Repo, pull.Number, url, issue, nil, string(sourceNone),
				"GitHub reported a different ID for the pull request's head repository")...)
		}
		if len(moved) > 0 {
			if err := broker.LockOwners(ctx, tx, moved...); err != nil {
				return nil, err
			}
		}
	}
	err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for i, event := range moved {
			if err := broker.QueueAppend(batch, event, func(written model.Event) { moved[i] = written }); err != nil {
				return err
			}
		}
		batch.Queue("write the head repository refusal", `
			update pull_request_heads set head_repository_refused_id = nullif($3::bigint, 0),
				issue_key = case when $3 > 0 then null else issue_key end,
				attribution_source = case when $3 > 0 then $4::text else attribution_source end,
				attribution_complete = $3 > 0 or attribution_complete
			where repo = $1 and number = $2`, storedRepo, pull.Number, refusedID, string(sourceNone))
		return nil
	})
	return moved, err
}

// goneHeadRepository is the head repository the delivery row of repo#number stores where GitHub
// answered the pull request gone: an empty name where its head row credits nobody, so the walk of the
// stored rows credits nobody until a later read; else the head repository the head row records
// (head_repo, else read_via), so a fork's pull request is judged by its fork; else repo.
func goneHeadRepository(ctx context.Context, pool *store.Pool, repo string, number int) (string, error) {
	var creditsNobody bool
	var recorded string
	if err := pool.QueryRow(ctx, `
		select coalesce(h.repo is not null and h.issue_key is null, false),
			coalesce((select coalesce(nullif(s.head_repo, ''), nullif(s.read_via, ''), '') from pull_request_heads s
				where s.repo = h.repo and s.number = $2), '')
		from (select $1::text as repo, $2::int as number) pr
		`+followedHeadJoin("pr"), repo, number).Scan(&creditsNobody, &recorded); err != nil {
		return "", fmt.Errorf("read the head row of %s#%d: %w", repo, number, err)
	}
	if creditsNobody {
		return "", nil
	}
	if recorded != "" {
		return recorded, nil
	}
	return repo, nil
}

func lockStoredPullRequestHeads(ctx context.Context, tx pgx.Tx, repos []string, numbers []int) error {
	args := make([]string, len(repos))
	for index, repo := range repos {
		args[index] = store.PullRequestHeadLockArg(repo, numbers[index])
	}
	return store.LockAdvisories(ctx, tx, store.PullRequestHeadAdvisoryKey, args)
}
