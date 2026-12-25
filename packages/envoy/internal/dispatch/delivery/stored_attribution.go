package delivery

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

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
				batch.Queue("move the head row", moveHeadRow, j.head.repo, j.number, issue, string(source))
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

// moveHeadRow is the walk's move of head row $1#$2 to issue $3 by source $4, with a fresh marker, a
// moment past the row's own. It keeps the row's stored completeness, and its credit, judged from
// the delivery row's stored inputs rather than from a history read at the row's head, is not
// history decided.
const moveHeadRow = `
	update pull_request_heads set issue_key = $3, attribution_source = $4,
		attribution_whole_read_at = greatest(clock_timestamp(), attribution_whole_read_at + interval '1 microsecond'),
		attribution_history_decided = false
	where repo = $1 and number = $2`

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
	// identified is that the delivery row names its head repository, so headIdentity judged it
	// (in, out, source storedPass); a row that names none is the backfill's (S10).
	identified bool
	in         identityIn
	out        identityOut
}

type followedHead struct {
	repo, state, ref string
	issue            *string
	complete         bool
	// stored is the identity function's stored inputs of the head row as the pass locked it.
	stored storedHead
}

type ownerRow struct {
	repo  string
	issue *string
}

// verdict is the issue the stored inputs credit, held to the name headIdentity answered (the
// tables' "Sites" row storedJudgement.verdict): nobody where the head is another repository's or
// cannot be told, and nobody for a row headIdentity did not judge (S10, which writes nothing).
func (j storedJudgement) verdict() (*string, attributionSource) {
	if !j.identified || j.out.answer != identitySame {
		return nil, sourceNone
	}
	return attributedTo(j.out.heldName, j.out.heldName, j.picked)
}

// reasonRepositories is the pull request's repository and its head's as a move's reason names
// them: the held name twice where the head is identified, so a parent row's move names the held fork
// (red-team finding 5), and the row's own and its stored head repository otherwise.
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

// storedIdentity is headIdentity's input and answer for each delivery row of the batch, by key.
type storedIdentity struct {
	identified bool
	in         identityIn
	out        identityOut
}

// readStoredIdentities is the stored pass's first statement (attributionBatchInputsQuery): the
// batch's rows and the identity function's stored inputs of the head row each follows, judged by
// headIdentity (source storedPass), in the pass's order.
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
		if err := rows.Scan(&k.repo, &k.number, &attributionHeadRepo, &headed, &head.name, &head.readVia, &head.id, &head.issueKey); err != nil {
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
	held, kept, fork := make([]string, len(keys)), make([]string, len(keys)), make([]bool, len(keys))
	for index, k := range keys {
		identity := identities[k]
		repos[index], numbers[index], held[index] = k.repo, k.number, k.repo
		if identity.identified && identity.out.answer == identitySame {
			held[index], kept[index] = identity.out.heldName, identity.out.keptIssue
		}
		fork[index] = identity.identified && identity.out.fork
	}
	rows, err := tx.Query(ctx, a.batchQuery, repos, numbers, held, kept, fork)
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
	if err := lockStoredPullRequestHeads(ctx, tx, repos, numbers); err != nil {
		return fmt.Errorf("lock the stored pull requests the pass writes: %w", err)
	}
	heads := map[pullRequestKey]followedHead{}
	if len(headRepos) > 0 {
		rows, err := tx.Query(ctx, `
			select h.repo, h.number, h.issue_key, h.state, h.attribution_complete,
				coalesce(nullif(h.head_repo, ''), nullif(h.read_via, ''), ''), coalesce(h.read_via, ''), coalesce(h.head_repo_id, 0)
			from pull_request_heads h
			join unnest($1::text[], $2::int[]) as locked(repo, number) on h.repo = locked.repo and h.number = locked.number
			order by h.repo collate "C", h.number
			for no key update of h`, headRepos, headNumbers)
		if err != nil {
			return fmt.Errorf("lock the head rows stored pull requests follow: %w", err)
		}
		for rows.Next() {
			var k pullRequestKey
			var head followedHead
			if err := rows.Scan(&k.repo, &k.number, &head.issue, &head.state, &head.complete,
				&head.stored.name, &head.stored.readVia, &head.stored.id); err != nil {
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
			// The pass calls headIdentity again on the locked rows, with the input storedPassIdentity
			// builds from them, so a head row that records a fork only under the lock (S11's override)
			// is judged by it; where the input or the answer differs from the first call's, it writes
			// nothing for the row this time.
			lockedHead := head.stored
			if head.issue != nil {
				lockedHead.issueKey = *head.issue
			}
			in, identified := storedPassIdentity(j.repo, row.headRepo, lockedHead)
			if identified != j.identified || identified && (!strings.EqualFold(in.headName, j.in.headName) || headIdentity(in) != j.out) {
				j.locked = false
				continue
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
	// A head headIdentity cannot tell moves nothing on the head row; the delivery row still follows
	// the head row's issue where the two differ (S5).
	if j.identified && j.out.answer == identityUnknown {
		if j.head != nil && !sameText(j.issue, j.head.issue) {
			return writeFollow, j.head.issue
		}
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
	reasonRepo, reasonHead := j.reasonRepositories()
	reason := attributionReasonOf(reasonRepo, reasonHead, j.picked, j.passed, func(candidate attributionCandidate) string {
		return candidate.decidingInput(j.url, ref, j.cited, nil)
	})
	if reason == noAttributionReason && j.identified && j.out.fork {
		// A parent row's move names the fork its credit is held to (red-team finding 5).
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

func (a *Attributor) storeCompletedPullRequest(ctx context.Context, pool *store.Pool, pr DeliveryPullRequest, mergeEventAt *time.Time) (bool, error) {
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
	var headed, reopened bool
	var headIssue, ownerIssue *string
	var head storedHead
	if err := tx.QueryRow(ctx, `
		select h.repo is not null, h.issue_key, r.issue_key,
			coalesce(h.reopen_event_at > $3::timestamptz, false),
			coalesce((select coalesce(nullif(s.head_repo, ''), nullif(s.read_via, ''), '') from pull_request_heads s
				where s.repo = h.repo and s.number = $2), ''),
			coalesce((select s.head_repo_id from pull_request_heads s where s.repo = h.repo and s.number = $2), 0)
		from (select $1::text as repo, $2::int as number) pr
		`+followedHeadJoin("pr")+`
		`+ownerRowJoin("pr"), pr.Repo, pr.Number, orderedAt).Scan(&headed, &headIssue, &ownerIssue, &reopened, &head.name, &head.id); err != nil {
		return false, fmt.Errorf("read the head row of %s#%d: %w", pr.Repo, pr.Number, err)
	}
	if reopened {
		return false, nil
	}
	stale := false
	pr.IssueKey = ownerIssue
	if headed {
		pr.IssueKey = headIssue
		if headIssue != nil {
			head.issueKey = *headIssue
		}
		// The head row is judged by headIdentity (source storedPass, rows S1 to S11): a head it
		// cannot tell writes nothing but the delivery row, with its inputs fresh (S5).
		attributionHeadRepo := pr.Attribution.HeadRepo
		if attributionHeadRepo == nil {
			attributionHeadRepo = &pr.Repo
		}
		in, _ := storedPassIdentity(pr.Repo, attributionHeadRepo, head)
		out := headIdentity(in)
		if out.answer != identityUnknown {
			inputs := *pr.Attribution
			if out.fork {
				inputs = inputs.HeldTo()
			}
			var verdict *string
			if out.answer == identitySame {
				candidates, err := a.resolveAttributionCandidates(ctx, tx, out.heldName, out.keptIssue, pr.URL, inputs)
				if err != nil {
					return false, err
				}
				var picked *attributionCandidate
				if i := firstHeldCandidate(candidates); i >= 0 {
					picked = &candidates[i]
				}
				verdict, _ = attributedTo(out.heldName, out.heldName, picked)
			}
			stale = !sameText(verdict, headIssue)
		}
	}
	if err := upsertPullRequestRow(ctx, tx, pr, stale, mergeEventAt); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// goneHeadRepository is the head repository a delivery row of repo#number stores where GitHub
// answered its pull request gone: the head row's recorded name (head_repo, else read_via), so the
// stored pass judges a fork row as a fork's; where the head row records none, the delivery row's
// own repository, or "" where the head row credits nobody, as before (the tables' "Sites" row
// goneHeadRepository; rows the release before wrote are S11).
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
	if recorded != "" {
		return recorded, nil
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
