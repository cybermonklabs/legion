package delivery

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ErrEventOwnersChanged says that a transaction owes an event on an issue whose owner lock it did not
// take before its first write, since what the event depends on changed while the transaction waited.
// The transaction is rolled back, and its caller begins it anew.
var ErrEventOwnersChanged = errors.New("an event's issue changed after the owner locks were taken")

const maxEventOwnerRounds = 3

func retryEventOwners[T any](write func() (T, error)) (T, error) {
	for round := 1; ; round++ {
		written, err := write()
		if round == maxEventOwnerRounds || !errors.Is(err, ErrEventOwnersChanged) {
			return written, err
		}
	}
}

type issueEventOwners map[string]struct{}

func eventOwnersOf(issues []string) issueEventOwners {
	owners := make(issueEventOwners, len(issues))
	for _, issue := range issues {
		owners[issue] = struct{}{}
	}
	return owners
}

func (owners issueEventOwners) add(changes []model.Event) {
	for _, event := range changes {
		owners[*event.IssueKey] = struct{}{}
	}
}

func (owners issueEventOwners) addMove(from, to *string) {
	if sameText(from, to) {
		return
	}
	for _, issue := range []*string{from, to} {
		if issue != nil {
			owners[*issue] = struct{}{}
		}
	}
}

func (owners issueEventOwners) holds(changes []model.Event) bool {
	for _, event := range changes {
		if _, held := owners[*event.IssueKey]; !held {
			return false
		}
	}
	return true
}

func (owners issueEventOwners) lock(ctx context.Context, tx pgx.Tx) error {
	if len(owners) == 0 {
		return nil
	}
	keys := make([]string, 0, len(owners))
	for issue := range owners {
		keys = append(keys, issue)
	}
	rows, err := tx.Query(ctx, `select key from issues where key = any($1::text[])`, keys)
	if err != nil {
		return err
	}
	existing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	clear(owners)
	locks := make([]store.Owner, 0, len(existing))
	for _, issue := range existing {
		owners[issue] = struct{}{}
		locks = append(locks, store.IssueOwner(issue))
	}
	return store.LockOwners(ctx, tx, locks...)
}

const plannedHead = `
	select $1::text as repo, $2::int as number, issue_key, head_sha, merge_commit_sha, state, base_ref, true as attribution_complete
	from (select distinct unnest($3::text[])) issue(issue_key)
		cross join (select distinct unnest($4::text[])) head(head_sha)
		cross join (select distinct unnest($5::text[])) merge(merge_commit_sha)
		cross join (select distinct unnest($6::text[])) state(state)
		cross join (select distinct unnest($7::text[])) base(base_ref)`

const plannedMoves = `
	select h.repo, h.number, moved.issue_key, h.head_sha, h.merge_commit_sha, h.state, h.base_ref, h.attribution_complete
	from pull_request_heads h
	join unnest($1::text[], $2::int[], $3::text[]) moved(repo, number, issue_key) on h.repo = moved.repo and h.number = moved.number`

func (owners issueEventOwners) addFinalized(ctx context.Context, tx pgx.Tx, planned string, args ...any) error {
	finalized, err := readFinalizedEvents(ctx, tx, `with planned as (`+planned+`)`+finalizedRowsOf+`planned`+finalizedRowsJudged, args...)
	if err != nil || len(finalized) == 0 {
		return err
	}
	owners.add(finalized)
	rows, err := tx.Query(ctx, `
		with recursive planned as (`+planned+`), joined as (
			select 0 as depth, repo, number, head_sha, base_ref, null::text as issue_key
			from planned where state = 'merged' and merge_commit_sha <> ''
			union all
			select landed.depth + 1, h.repo, h.number, h.head_sha, h.base_ref, h.issue_key
			from joined landed
			join pull_request_heads h on lower(h.repo) = lower(landed.repo) and h.number <> landed.number
				and h.base_ref = landed.base_ref and h.merge_commit_sha = landed.head_sha and h.state = 'merged'
			where landed.depth < 8
		)
		select distinct issue_key from joined where issue_key is not null`, args...)
	if err != nil {
		return err
	}
	blockers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	return owners.addFreed(ctx, tx, finalized, blockers)
}

func (owners issueEventOwners) addFreed(ctx context.Context, tx pgx.Tx, finalized []model.Event, blockers []string) error {
	for _, event := range finalized {
		if event.Payload.(PullRequestFinalizedEventPayload).Protected {
			blockers = append(blockers, *event.IssueKey)
		}
	}
	freed, err := events.IssueEligibilityNotices(ctx, tx, blockers, FinalizedEventActor)
	if err != nil {
		return err
	}
	owners.add(freed)
	return nil
}

type storedHeadFacts struct {
	repo                     string
	issue                    *string
	head, merge, state, base string
}

func readStoredHeadFacts(ctx context.Context, tx pgx.Tx, number int, repos ...string) ([]storedHeadFacts, error) {
	lowered := make([]string, len(repos))
	for i, repo := range repos {
		lowered[i] = strings.ToLower(repo)
	}
	rows, err := tx.Query(ctx, `
		select repo, issue_key, head_sha, coalesce(merge_commit_sha, ''), state, coalesce(base_ref, '')
		from pull_request_heads where lower(repo) = any($1::text[]) and number = $2 order by repo`, lowered, number)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedHeadFacts, error) {
		var stored storedHeadFacts
		err := row.Scan(&stored.repo, &stored.issue, &stored.head, &stored.merge, &stored.state, &stored.base)
		return stored, err
	})
}

func headEventOwners(ctx context.Context, tx pgx.Tx, broker *events.Broker, head PullRequestHead) (issueEventOwners, error) {
	owners := issueEventOwners{}
	if broker == nil {
		return owners, nil
	}
	stored, err := readStoredHeadFacts(ctx, tx, head.Number, head.Repo)
	if err != nil {
		return nil, err
	}
	for i, dropped := range stored {
		if i > 0 && dropped.repo == head.Repo {
			owners.addMove(dropped.issue, stored[0].issue)
		}
	}
	complete := head.AttributionComplete && head.keep == nil
	if !complete && head.keep == nil {
		return owners, nil
	}
	heads, merges, bases := []string{head.HeadSHA}, []string{""}, []string{head.BaseRef}
	if head.State == "merged" {
		merges[0] = head.MergeCommitSHA
	}
	var left *string
	if len(stored) != 0 {
		left = stored[0].issue
		heads, merges, bases = append(heads, stored[0].head), append(merges, stored[0].merge), append(bases, stored[0].base)
	} else {
		before, err := attributionBefore(ctx, tx, head.Repo, head.Number)
		if err != nil {
			return nil, err
		}
		left = before.issue
	}
	issue := left
	if complete {
		owners.addMove(left, head.IssueKey)
		issue = head.IssueKey
	}
	if head.State == "open" || issue == nil {
		return owners, nil
	}
	return owners, owners.addFinalized(ctx, tx, plannedHead, head.Repo, head.Number, []string{*issue}, heads, merges, []string{head.State}, bases)
}

func parentMoveOwners(ctx context.Context, tx pgx.Tx, broker *events.Broker, row parentRowCandidate) (issueEventOwners, error) {
	owners := issueEventOwners{}
	if broker == nil {
		return owners, nil
	}
	stored, err := readStoredHeadFacts(ctx, tx, row.number, row.repo, row.urlRepo)
	if err != nil {
		return nil, err
	}
	dropped := slices.IndexFunc(stored, func(head storedHeadFacts) bool { return head.repo == row.repo })
	kept := slices.IndexFunc(stored, func(head storedHeadFacts) bool { return strings.EqualFold(head.repo, row.urlRepo) })
	if dropped >= 0 && kept >= 0 {
		owners.addMove(stored[dropped].issue, stored[kept].issue)
	}
	return owners, nil
}

func storedMoveOwners(ctx context.Context, tx pgx.Tx, broker *events.Broker, judged []storedJudgement) (issueEventOwners, error) {
	owners := issueEventOwners{}
	if broker == nil {
		return owners, nil
	}
	var repos []string
	var numbers []int
	var issues []*string
	for _, j := range judged {
		owners.add(j.moveEvents())
		if j.write == writeMoveHead {
			issue, _ := j.verdict()
			repos, numbers, issues = append(repos, j.head.repo), append(numbers, j.number), append(issues, issue)
		}
	}
	if len(repos) == 0 {
		return owners, nil
	}
	return owners, owners.addFinalized(ctx, tx, plannedMoves, repos, numbers, issues)
}

func repositoryBranchOwners(ctx context.Context, tx pgx.Tx, broker *events.Broker, repo, branch string) (issueEventOwners, error) {
	owners := issueEventOwners{}
	if broker == nil {
		return owners, nil
	}
	var stored, window *string
	if err := tx.QueryRow(ctx, `select b.default_branch, r.default_branch
		from (values ($1::text)) h(repo) `+store.PullRequestDefaultBranchJoins, repo).Scan(&stored, &window); err != nil {
		return nil, err
	}
	if stored != nil && *stored == branch && (window == nil || *window == branch) {
		return owners, nil
	}
	branches := []string{branch}
	for _, held := range []*string{stored, window} {
		if held != nil && !slices.Contains(branches, *held) {
			branches = append(branches, *held)
		}
	}
	for _, effective := range branches {
		finalized, err := readFinalizedEvents(ctx, tx, finalizedCorrectionsTo, repo, effective)
		if err != nil {
			return nil, err
		}
		joined, err := joinedFinalizationBlockers(ctx, tx, finalized)
		if err != nil {
			return nil, err
		}
		owners.add(finalized)
		if err := owners.addFreed(ctx, tx, finalized, joined); err != nil {
			return nil, err
		}
	}
	return owners, nil
}

// TaskPullEventOwners reads, before the selecting transaction writes, the issues whose events the
// binding of repo's pull request number to issue owes: issue, and the issues that the pull request
// frees where it has merged. observed is the head that the transaction stores first, nil where it
// stores none. The transaction holds the locks of the repository and of the pull request, takes the
// owner lock of each answered issue in one set with its other owners, and passes them to
// RecordTaskPullAttribution.
func TaskPullEventOwners(ctx context.Context, tx pgx.Tx, repo string, number int, issue string, observed *PullRequestHead) ([]string, error) {
	stored, err := readStoredHeadFacts(ctx, tx, number, repo)
	if err != nil {
		return nil, err
	}
	if observed != nil {
		stored = append(stored, storedHeadFacts{head: observed.HeadSHA, merge: observed.MergeCommitSHA, state: observed.State, base: observed.BaseRef})
	}
	var heads, merges, states, bases []string
	for _, head := range stored {
		heads, merges = append(heads, head.head), append(merges, head.merge)
		states, bases = append(states, head.state), append(bases, head.base)
	}
	owners := eventOwnersOf([]string{issue})
	if err := owners.addFinalized(ctx, tx, plannedHead, repo, number, []string{issue}, heads, merges, states, bases); err != nil {
		return nil, err
	}
	issues := make([]string, 0, len(owners))
	for owner := range owners {
		issues = append(issues, owner)
	}
	slices.Sort(issues)
	return issues, nil
}
