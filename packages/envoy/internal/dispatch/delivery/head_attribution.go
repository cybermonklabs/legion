package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type headAttributionCheck struct {
	attributor        *Attributor
	facts             attributionFacts
	headRepo          string
	readVia           string
	commitReadRefused bool
}

func (c *headAttributionCheck) judge(ctx context.Context, db store.Queryer, repo string, number int, issue *string, source string) (again headAttributionResult, overtaken bool, err error) {
	facts := c.facts
	facts.row = PullRequestKey{Repo: repo, Number: number}
	if again, err = c.attributor.headAttribution(ctx, silentLog, db, facts, c.headRepo); err != nil {
		return again, false, err
	}
	if c.commitReadRefused && again.commitMessagesCanDecide() {
		again.refuseCommitRead()
	}
	if !sameText(again.issueKey, issue) || again.source != source {
		return again, true, nil
	}
	if c.readVia == "" {
		return again, false, nil
	}
	readVia, _, err := pullRequestReadVia(ctx, db, repo, number)
	return again, readVia != c.readVia, err
}

// AttributionEventActor writes every issue.pull_request_attribution_changed: a system actor,
// since no person or session asked for the move — a link someone added, a branch GitHub
// reported, or this build's own ranking of the sources decided it. Broker.Notify is false for a
// system actor, which keeps the event out of inboxes and routed delivery; the outbox publishes
// it on the issue's subject as it does every unpublished event, and the event feed and the
// event log carry it.
var AttributionEventActor = model.Actor{Kind: "system", ID: "delivery-attribution"}

// attributionMoveEvents are the events a head write appends when a pull request's issue changes:
// one on the issue the pull request left and one on the issue it reached, each carrying the
// same payload, so either issue's timeline shows the whole move. A pull request that reaches an
// issue from nobody appends one event, on the issue it reached, and one that is uncredited
// appends one on the issue it left.
func attributionMoveEvents(repo string, number int, url string, from, to *string, source, reason string) []model.Event {
	payload := model.IssuePullRequestAttributionEventPayload{
		Repo: repo, Number: number, URL: url, From: from, To: to, Source: source, Reason: reason,
	}
	moves := make([]model.Event, 0, 2)
	for _, issue := range []*string{from, to} {
		if issue != nil {
			moves = append(moves, model.IssuePullRequestAttributionChanged.New(model.Event{IssueKey: issue}, AttributionEventActor, payload))
		}
	}
	return moves
}

func writeHeadAttributionAndLinkRead(
	ctx context.Context, tx pgx.Tx, broker *events.Broker, head PullRequestHead, left *string, upsert, recordMove bool, locked []string,
) ([]model.Event, error) {
	var changes []model.Event
	var joined []string
	if recordMove {
		changes = attributionMoveEvents(head.Repo, head.Number, head.URL, left, head.IssueKey, head.AttributionSource, head.AttributionReason)
	}
	if broker != nil && head.State != "open" {
		finalized, err := finalizedEvents(ctx, tx, []string{head.Repo}, []int{head.Number})
		if err != nil {
			return nil, err
		}
		finalized, joined, err = finalizedWithEligibilityNotices(ctx, tx, finalized)
		if err != nil {
			return nil, err
		}
		changes = append(changes, finalized...)
	}
	if locked != nil && slices.ContainsFunc(changes, func(change model.Event) bool { return !slices.Contains(locked, *change.IssueKey) }) {
		return nil, ErrIssueNotLocked
	}
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		if keys := head.commitKeys; keys != nil {
			batch.Queue("", storeCommitKeys, head.Repo, head.Number, keys.head, keys.base, keys.keys, keys.trailerKeys, attributiontext.Version, keys.baseSHA)
		}
		if upsert && head.keep == nil {
			batch.Queue("", storeReadInputs, head.Repo, head.Number, head.readInputs)
		}
		if recordMove {
			queueAttributionEffect(ctx, batch)
		}
		if len(changes) > 0 {
			if err := broker.QueueLockOwners(batch, fmt.Sprintf("record the attribution of %s#%d", head.Repo, head.Number), changes...); err != nil {
				return fmt.Errorf("record the attribution of %s#%d: %w", head.Repo, head.Number, err)
			}
		}
		for i, event := range changes {
			if err := broker.QueueAppend(batch, event, func(written model.Event) {
				changes[i] = written
			}); err != nil {
				return fmt.Errorf("record the attribution of %s#%d: %w", head.Repo, head.Number, err)
			}
		}
		queueJoinedDeliveryRankWakes(batch, joined)
		batch.Queue("unpark the linked read", unparkLinkedRead, head.Repo, head.Number)
		return nil
	}); err != nil {
		return nil, err
	}
	return changes, nil
}

var followHeadIssue = `
	update delivery_pull_requests pr
	set issue_key = $3::text, attribution_inputs_stale = true, attribution_gone_since = null, attribution_retry_after = null,
		updated_at = greatest(clock_timestamp(), pr.updated_at + interval '1 microsecond')
	from (
		select stored.repo, stored.number, h.repo as head_repo
		from delivery_pull_requests stored
		` + followedHeadJoin("stored") + `
		where lower(stored.repo) = lower($1) and stored.number = $2
	) followed
	where pr.repo = followed.repo and pr.number = followed.number and followed.head_repo = $1
		and pr.issue_key is distinct from $3::text`

type creditBefore struct {
	issue  *string
	source string
	pullID int64
}

func attributionBefore(ctx context.Context, db store.Queryer, repoFull string, number int) (creditBefore, error) {
	var headed bool
	var headIssue, headSource, recordIssue, movedBy *string
	var pullID int64
	err := db.QueryRow(ctx, `
		select h.repo is not null, h.issue_key, h.attribution_source, coalesce(h.pull_request_id, 0), r.issue_key,
			(select e.payload->>'source' from events e
			where e.issue_key = r.issue_key and e.type = $3 and e.payload->>'to' = r.issue_key
				and lower(e.payload->>'repo') = lower(pr.repo) and e.payload->>'number' = pr.number::text
			order by e.seq desc limit 1)
		from (select $1::text as repo, $2::int as number) pr
		`+followedHeadJoin("pr")+`
		`+recordRowJoin("pr"), repoFull, number, model.IssuePullRequestAttributionChanged.Type()).Scan(&headed, &headIssue, &headSource, &pullID, &recordIssue, &movedBy)
	if err != nil {
		return creditBefore{}, fmt.Errorf("read what %s#%d is credited to: %w", repoFull, number, err)
	}
	switch {
	case headed:
		return creditBefore{issue: headIssue, source: *headSource, pullID: pullID}, nil
	case recordIssue != nil && movedBy != nil:
		return creditBefore{issue: recordIssue, source: *movedBy}, nil
	}
	return creditBefore{issue: recordIssue, source: string(sourceNone)}, nil
}

var silentLog = slog.New(slog.DiscardHandler)

func headInOwnRepository(repoFull, headRepo string) bool {
	return headRepo != "" && strings.EqualFold(headRepo, repoFull)
}

type headAttributionResult struct {
	issueKey             *string
	source               string
	reason               string
	rank                 int
	named                bool
	messages             []string
	comparedBase         string
	commits              *commitKeys
	ownHead              bool
	complete             bool
	commitReadRefused    bool
	commitReadUnanswered bool
	inputsDigest         string
	kept                 *keptRead
	keptForID            bool
	creditableByID       bool
}

// readIssueUnidentified reads whether the issue $1 the head row of $5#$8 is credited to is kept
// (storedIssueUnidentified), read with $2, the read's held repository id, $3 and $4, the stored and
// the read pull request ids, and the read's narrow keys $6 and citations $7. $5 is the head row's
// repository, whose merge window check shows the pull request, and the row's stored held id is the
// one the stored credit was judged with.
var readIssueUnidentified = `with recursive subjects as (select $1::text as key), ` + refs.IssueRepoTerms + `
	select exists (select from issues i ` + refs.IssueRepoJoin + ` where i.key = $1 and not ` + anotherPullRequest("$3::bigint", "$4::bigint") + `
		and ` + storedIssueUnidentified("$5::text", "$2::bigint", storedHeadHeldID, "$6::text[]", "$7::text[]") + `)`

const storedHeadHeldID = `coalesce((select max(coalesce(h.held_repository_id, h.pull_repository_id)) from pull_request_heads h
	where lower(h.repo) = lower($5::text) and h.number = $8::integer), 0)`

// unidentifiedCredit is the issue the pull request of facts is credited to where the pull request
// keeps it for a GitHub id still unknown (storedIssueUnidentified), judged with inputs, the read's.
func unidentifiedCredit(ctx context.Context, db store.Queryer, facts attributionFacts, inputs AttributionInputs) (*creditBefore, error) {
	before, err := attributionBefore(ctx, db, facts.row.Repo, facts.row.Number)
	if err != nil {
		return nil, err
	}
	if before.issue == nil {
		return nil, nil
	}
	var unidentified bool
	narrow := slices.Concat(inputs.TitleKeys, inputs.BodyTrailerKeys, inputs.CommitTrailerKeys, inputs.CommitKeys)
	if err := db.QueryRow(ctx, readIssueUnidentified, before.issue, facts.ids.heldID(), before.pullID, facts.ids.pullID,
		facts.checkRepo(), narrow, inputs.CitedIssues, facts.row.Number).Scan(&unidentified); err != nil {
		return nil, fmt.Errorf("read whether the stored issue of %s#%d has its GitHub repository ids: %w", facts.row.Repo, facts.row.Number, err)
	}
	if !unidentified {
		return nil, nil
	}
	return &before, nil
}

func (r *headAttributionResult) keepUnidentified(credit *creditBefore) {
	if credit == nil || sameText(r.issueKey, credit.issue) {
		return
	}
	r.issueKey, r.source, r.keptForID = credit.issue, credit.source, true
	r.reason = "it keeps " + *credit.issue + " until GitHub's repository ids of the pull request and of the issue's project are known"
}

func (r *headAttributionResult) commitMessagesCanDecide() bool {
	return r.ownHead && !(r.named && r.rank < rankCommitTrailer)
}

func (r *headAttributionResult) refuseCommitRead() {
	r.issueKey, r.source, r.complete = nil, string(sourceNone), false
	r.commitReadRefused = true
}

func commitReadRefusedForGood(err error) bool {
	var refused *githubapp.StatusError
	var tooLarge *githubapp.ResponseTooLargeError
	switch {
	case RepositoryUnreadable(err), errors.Is(err, githubapp.ErrCommitPageUndecodable), errors.As(err, &tooLarge):
		return true
	case errors.As(err, &refused):
		return !httpoutage.Is(refused.Status)
	}
	return false
}

func (a *Attributor) headAttribution(ctx context.Context, logger *slog.Logger, db store.Queryer, facts attributionFacts, headRepo string) (headAttributionResult, error) {
	attributed := headAttributionResult{
		ownHead:  headInOwnRepository(facts.Repo, headRepo),
		complete: headRepo != "",
	}
	inputs := attributionInputsFrom(facts)
	attributed.inputsDigest = readInputsDigest(inputs)
	var kept *creditBefore
	if attributed.ownHead {
		var err error
		if kept, err = unidentifiedCredit(ctx, db, facts, inputs); err != nil {
			return attributed, err
		}
	}
	candidates, err := a.resolveAttributionCandidates(ctx, db, facts.Repo, facts.checkRepo(), facts.URL, inputs)
	var picked, passed *attributionCandidate
	held := -1
	if len(candidates) > 0 {
		passed = &candidates[0]
		if held = firstHeldCandidate(candidates); held >= 0 {
			picked = &candidates[held]
		}
	}
	issue, source := attributedTo(facts.Repo, headRepo, picked)
	attributed.issueKey, attributed.source = issue, string(source)
	attributed.reason = attributionReasonOf(facts.Repo, headRepo, picked, passed, func(candidate attributionCandidate) string {
		return candidate.decidingInput(facts.URL, facts.HeadRef, inputs.CitedIssues, &facts)
	})
	if err == nil && !declaresIssue(picked) {
		attributed.keepUnidentified(kept)
	}
	if err == nil && attributed.ownHead && attributed.issueKey == nil {
		if attributed.creditableByID = len(candidates) > 0 || inputs.nameAnIssue(); !attributed.creditableByID {
			attributed.creditableByID, err = repositoryIDUnrecorded(ctx, db, facts.ids.heldID())
		}
	}
	if err != nil || len(candidates) == 0 {
		return attributed, err
	}
	attributed.named = true
	attributed.rank = candidates[0].rank
	if source == sourceTaskBinding {
		attributed.complete = true
		return attributed, nil
	}
	if !attributed.ownHead {
		logger.Info("dispatch delivery: a pull request whose head is in another repository names an issue",
			"repo", facts.Repo, "head_repo", headRepo, "issue", candidates[0].key, "source", string(candidates[0].source))
		return attributed, nil
	}
	passedOver := candidates
	if held >= 0 {
		passedOver = candidates[:held]
	}
	if len(passedOver) > 0 {
		keys := make([]string, 0, len(passedOver))
		for _, candidate := range passedOver {
			keys = append(keys, candidate.key)
		}
		settled := ""
		if attributed.issueKey != nil {
			settled = *attributed.issueKey
		}
		logger.Info("dispatch delivery: a pull request names an issue of another repository",
			"repo", facts.Repo, "passed_over", strings.Join(keys, " "), "issue", settled, "source", attributed.source)
	}
	return attributed, nil
}

type headCommitRead struct {
	at     commitHead
	stored func() (*commitKeys, error)
	trunk  func() (bool, error)
	kept   func(keptRead) (bool, error)
	bound  func(context.Context) (context.Context, context.CancelFunc)
}

func (a *Attributor) attributeHead(ctx context.Context, waits pageClock, logger *slog.Logger, pool *store.Pool, client *githubapp.Client, token func(context.Context) (string, error), messages *CommitMessageReads, read headCommitRead, facts attributionFacts, headRepo, pullRepo string, number int) (headAttributionResult, error) {
	attributed, err := a.headAttribution(ctx, logger, pool, facts, headRepo)
	if err != nil || !attributed.commitMessagesCanDecide() {
		return attributed, err
	}
	// attributionHeld holds a key only for the repository id a project recorded, so where the pull
	// names a repository id no project recorded, no commit message can credit an issue: the read
	// stays complete, crediting nobody, and reads no commit list. A pull naming no id reads it. The
	// id is the one attributionHeld holds the pull by (pullIdentity.heldID), a parent's pull
	// request's head repository's.
	unrecorded, err := repositoryIDUnrecorded(ctx, pool, facts.ids.heldID())
	if err != nil {
		return headAttributionResult{source: string(sourceNone)}, err
	}
	if unrecorded {
		return attributed, nil
	}
	if read.stored != nil {
		keys, err := read.stored()
		if err != nil {
			return headAttributionResult{source: string(sourceNone)}, err
		}
		if keys != nil {
			facts.commits = keys
			attributed, err = a.headAttribution(ctx, logger, pool, facts, headRepo)
			attributed.commits = keys
			return attributed, err
		}
	}
	if read.kept != nil {
		kept := keptRead{digest: attributed.inputsDigest, named: attributed.named, heldID: facts.ids.heldID(), pullID: facts.ids.pullID}
		holds, err := read.kept(kept)
		if err != nil {
			return headAttributionResult{source: string(sourceNone)}, err
		}
		if holds {
			attributed.kept, attributed.keptForID, attributed.creditableByID = &kept, false, false
			return attributed, nil
		}
	}
	if client == nil {
		attributed.refuseCommitRead()
		attributed.commitReadUnanswered = true
		return attributed, nil
	}
	owner, repo, err := refs.SplitGitHubRepo(pullRepo)
	if err != nil {
		return headAttributionResult{source: string(sourceNone)}, err
	}
	if read.trunk != nil {
		if read.at.trunk, err = read.trunk(); err != nil {
			return headAttributionResult{source: string(sourceNone)}, err
		}
	}
	readCtx := ctx
	if read.bound != nil {
		var cancel context.CancelFunc
		readCtx, cancel = read.bound(ctx)
		defer cancel()
	}
	messagesRead, comparedBase, readErr := messages.readAt(readCtx, waits, client, func() (string, error) { return token(readCtx) }, owner, repo, number, read.at)
	if readErr != nil {
		if limited, ok := githubapp.AsRateLimit(readErr); ok {
			return headAttributionResult{source: string(sourceNone)}, limited
		}
		logger.Debug("dispatch delivery: a pull request head is attributed without its commit messages",
			"repo", pullRepo, "number", number, "error", readErr)
		githubreads.NoteFailuref(ctx, "attribute the head of %s PR #%d without its commit messages: %w", pullRepo, number, readErr)
		attributed.refuseCommitRead()
		attributed.commitReadUnanswered = !commitReadRefusedForGood(readErr)
		return attributed, nil
	}
	facts.CommitMessages = messagesRead
	attributed, err = a.headAttribution(ctx, logger, pool, facts, headRepo)
	attributed.messages, attributed.comparedBase = messagesRead, comparedBase
	return attributed, err
}

// repositoryIDUnrecorded answers whether repositoryID is a GitHub repository id that no project
// recorded as its repository's (project_repository_ids, recordProjectRepositoryIDs); 0 or less is
// no id, and answers false.
func repositoryIDUnrecorded(ctx context.Context, db store.Queryer, repositoryID int64) (bool, error) {
	if repositoryID <= 0 {
		return false, nil
	}
	var recorded bool
	if err := db.QueryRow(ctx, `select exists (select from project_repository_ids where repository_id = $1)`,
		repositoryID).Scan(&recorded); err != nil {
		return false, fmt.Errorf("read whether a project recorded GitHub repository id %d: %w", repositoryID, err)
	}
	return !recorded, nil
}

func readInputsOf(attributed headAttributionResult, checkedAt *time.Time, named bool) *string {
	if checkedAt == nil || !attributed.complete {
		return nil
	}
	if (attributed.messages != nil || attributed.commits != nil) && !named {
		return &standsForNoInputs
	}
	return &attributed.inputsDigest
}
