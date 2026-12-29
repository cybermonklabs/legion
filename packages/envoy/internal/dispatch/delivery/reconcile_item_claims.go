package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	observedItemReadCalls   = 1 + 2*maxCommitPages
	pullRequestCommitsLimit = 250
)

type itemOwnInputs struct {
	Version int               `json:"version"`
	Head    string            `json:"head_sha"`
	Base    string            `json:"base_ref"`
	Branch  string            `json:"head_ref"`
	Title   string            `json:"title"`
	EventAt *time.Time        `json:"event_at"`
	URL     string            `json:"url"`
	Inputs  AttributionInputs `json:"inputs"`
}

func (r *Reconcile) reconcileObservedItemClaims(ctx context.Context, now time.Time) error {
	unread, err := ListObservedUnreadPullRequests(ctx, r.pool, attributionBackfillRows, now, r.readsEveryWord)
	if err != nil {
		return err
	}
	read := r.storeObservedPullRequest
	if r.readsEveryWord {
		read = r.readObservedItemClaims
	}
	budget := newCallBudget(attributionBackfillCalls)
	return boundedFanOut(ctx, reconcilePartialConcurrency, unread, func(ctx context.Context, pull PullRequestKey) error {
		if err := read(ctx, pull, now, budget); err != nil {
			if limited, ok := githubapp.AsRateLimit(err); ok {
				return limited
			}
			r.logger().Warn("dispatch delivery: read observed pull request words", "repo", pull.Repo, "number", pull.Number, "error", err)
			githubreads.NoteFailuref(ctx, "read the words of observed %s#%d: %w", pull.Repo, pull.Number, err)
			put := deferObservedItemRead
			if observedItemReadRefused(err) {
				put = refuseObservedItemRead
			}
			if deferErr := put(ctx, r.pool, pull, now); deferErr != nil {
				r.logger().Warn("dispatch delivery: defer unread pull request read", "repo", pull.Repo, "number", pull.Number, "error", deferErr)
			}
		}
		return nil
	})
}

// storeObservedPullRequest stores the head of a pull request that a reader asked about. It asks GitHub for the commits
// only where the attribution of any other head does.
func (r *Reconcile) storeObservedPullRequest(ctx context.Context, pull PullRequestKey, now time.Time, budget *callBudget) error {
	if !budget.reserve(maxAttributionCalls) {
		return nil
	}
	defer budget.settle(maxAttributionCalls, maxAttributionCalls)
	_, err := r.attributor.refreshPullRequestHead(ctx, r.clock, r.pool, r.github, r.events, pull.Repo, pull.Number, now, false)
	return err
}

var errCommitListCutOff = errors.New("the commit list ends before its head")

// observedItemReadRefused reports whether err is GitHub's answer that it does not give the words of a pull request: no
// App or none that may read them, no such pull request, or a commit list that is cut off. An outage, a head that moved
// under the read and Dispatch's own failures are reads to make again, and leave the last decision as it is.
func observedItemReadRefused(err error) bool {
	var pages githubapp.PageLimitError
	return commitReadRefusedForGood(err) || errors.Is(err, githubapp.ErrNoAppKey) || errors.Is(err, githubapp.ErrInstallationSuspended) ||
		errors.Is(err, ErrPullRequestNotFound) || errors.Is(err, errCommitListCutOff) || errors.As(err, &pages)
}

const deferItemRead = `
	update pull_request_items
	set item_claims_retry_after = $3::timestamptz + least(interval '1 day',
		greatest(interval '15 minutes', $3::timestamptz - coalesce(item_claims_gone_since, $3::timestamptz)))
	where repo = $1 and number = $2 and (item_claims_unread or item_words_unread or own_words_owed_head is not null)`

func deferObservedItemRead(ctx context.Context, pool *store.Pool, pull PullRequestKey, now time.Time) error {
	_, err := pool.Exec(ctx, deferItemRead, refs.RepoKey(pull.Repo), pull.Number, now)
	return err
}

func refuseObservedItemRead(ctx context.Context, pool *store.Pool, pull PullRequestKey, now time.Time) error {
	tx, err := pool.Begin(store.WithoutBeforeCommit(ctx))
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := store.AsOwner(ctx, tx, store.OwnerStoresPullRequestHeads, func(tx pgx.Tx) error {
		if err := lockHeadLinkReadOf(ctx, tx, pull.Repo, pull.Number); err != nil {
			return err
		}
		return refuseItemWords(ctx, tx, refs.RepoKey(pull.Repo), pull.Number, now)
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// refuseItemWords makes an item whose words are still to be read unread, from the first refusal to the next whole read.
func refuseItemWords(ctx context.Context, tx pgx.Tx, item string, number int, now time.Time) error {
	tag, err := tx.Exec(ctx, `
		update pull_request_items set item_claims_gone_since = coalesce(item_claims_gone_since, $3::timestamptz)
		where repo = $1 and number = $2 and (item_claims_unread or item_words_unread or own_words_owed_head is not null)`, item, number, now)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	if _, err := tx.Exec(ctx, deferItemRead, item, number, now); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, refreshItemClaims, item, number)
	return err
}

const refreshItemClaims = `select refresh_pull_request_item_claims($1, $2)`

// storeReadWords gives the item the words that the attribution of head read, where it read them all. A list that GitHub
// ends before the head proves nothing of a merged pull request, whose commits the attribution takes from it all the same.
func storeReadWords(ctx context.Context, tx pgx.Tx, head PullRequestHead) error {
	item, evidence := refs.RepoKey(head.Repo), head.itemEvidence
	read := evidence != nil && evidence.commitsRead
	if head.itemWordsRefused || read && head.State == "merged" && evidence.messages >= pullRequestCommitsLimit {
		return refuseItemWords(ctx, tx, item, head.Number, time.Now())
	}
	if !read || !strings.EqualFold(evidence.check.facts.Repo, head.Repo) {
		return nil
	}
	stored, err := storeItemWords(ctx, tx, head.Repo, head.Number, evidence.ownInputs(itemAnswerOf(head, false).head))
	if err != nil || !stored {
		return err
	}
	_, err = tx.Exec(ctx, refreshItemClaims, item, head.Number)
	return err
}

// storeItemWords replaces the last whole read of an item by words, only while the head stored under repo is the one that
// they were read of, and reports whether it did.
func storeItemWords(ctx context.Context, tx pgx.Tx, repo string, number int, words itemOwnInputs) (bool, error) {
	encoded, err := json.Marshal(words)
	if err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `
		update pull_request_items i
		set own_inputs = $4::jsonb || jsonb_build_object('read_inputs_digest', h.read_inputs_digest),
			own_words_owed_head = null, item_claims_gone_since = null, item_claims_retry_after = null
		from pull_request_heads h
		where i.repo = $1 and i.number = $3 and h.repo = $2 and h.number = $3
			and h.head_sha = $5 and h.base_ref = $6 and h.head_ref = $7 and h.title = $8 and h.event_at is not distinct from $9::timestamptz`,
		refs.RepoKey(repo), repo, number, encoded, words.Head, words.Base, words.Branch, words.Title, words.EventAt)
	return tag.RowsAffected() == 1, err
}

func (r *Reconcile) readObservedItemClaims(ctx context.Context, pull PullRequestKey, now time.Time, budget *callBudget) error {
	owner, name, err := refs.SplitGitHubRepo(pull.Repo)
	if err != nil {
		return err
	}
	if !budget.reserve(observedItemReadCalls) {
		return nil
	}
	used := 0
	defer func() { budget.settle(observedItemReadCalls, used) }()
	tokenSource := func() (string, error) { return r.github.RepositoryToken(ctx, owner, name) }
	token, err := tokenSource()
	if err != nil {
		return err
	}
	item := refs.RepoKey(pull.Repo)
	if err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if err := lockHeadLinkReadOf(ctx, tx, item, pull.Number); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `select settle_pull_request_item_claim_marks($1, $2)`, item, pull.Number)
		return err
	}); err != nil {
		return fmt.Errorf("settle the item claims of %s#%d before its input read: %w", pull.Repo, pull.Number, err)
	}
	var itemBefore string
	if err := r.pool.QueryRow(ctx, `select xmin::text from pull_request_items where repo = $1 and number = $2`, item, pull.Number).Scan(&itemBefore); err != nil {
		return fmt.Errorf("read the item %s#%d before its input read: %w", pull.Repo, pull.Number, err)
	}
	used++
	payload, err := fetchPullRequestPayload(ctx, r.clock, r.github, token, owner, name, pull.Number)
	if err != nil {
		return err
	}
	if payload.Number != pull.Number || payload.Head.SHA == "" || payload.Base.Ref == "" || payload.UpdatedAt == nil {
		return fmt.Errorf("the read of %s#%d names no complete head and base", pull.Repo, pull.Number)
	}
	list, err := fetchCommitList(ctx, r.clock, r.github, tokenSource, owner, name, pull.Number)
	used += list.Pages
	if err != nil {
		return err
	}
	if !payloadCommitHead(payload).proves(list) {
		list, err = r.github.CompareCommits(ctx, owner, name, payload.Base.Ref, payload.Head.SHA, maxCommitPages, commitPageLimit, tokenSource, pageRetry(r.clock))
		used += list.Pages
		if err != nil {
			return err
		}
	}
	if len(list.Messages) >= pullRequestCommitsLimit && list.Last != payload.Head.SHA {
		return fmt.Errorf("read the commits of %s#%d: %w", pull.Repo, pull.Number, errCommitListCutOff)
	}
	facts := payloadFacts(pull.Repo, payload)
	facts.CommitMessages = nonNil(list.Messages)
	inputs := attributionInputsFrom(facts)
	headRepo := headRepositoryOf(payload, pull.Repo)
	inputs.HeadRepo = &headRepo
	inputs.TitleOnlyKeys = nonNil(inputs.TitleOnlyKeys)
	inputs.TitleKeys = nonNil(inputs.TitleKeys)
	inputs.CitedIssues = nonNil(inputs.CitedIssues)
	inputs.BranchKeys = nonNil(inputs.BranchKeys)
	inputs.CommitKeys = nonNil(inputs.CommitKeys)
	inputs.BodyTrailerKeys = nonNil(inputs.BodyTrailerKeys)
	inputs.CommitTrailerKeys = nonNil(inputs.CommitTrailerKeys)
	words := itemOwnInputs{
		Version: attributiontext.Version, Head: payload.Head.SHA, Base: payload.Base.Ref,
		Branch: payload.Head.Ref, Title: payload.Title, EventAt: payload.UpdatedAt,
		URL: payload.HTMLURL, Inputs: inputs,
	}
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	var written headWritten
	err = store.AsOwner(ctx, tx, store.OwnerStoresPullRequestHeads, func(tx pgx.Tx) error {
		if err := LockPullRequestHead(ctx, tx, pull.Repo, pull.Number); err != nil {
			return err
		}
		var overtaken bool
		if err := tx.QueryRow(ctx, `
			select exists (select from pull_request_heads
				where lower(repo) = lower($1) and number = $2
					and (event_at > $3::timestamptz
						or (event_at = $3::timestamptz and
							(head_sha, base_ref, head_ref, title) is distinct from ($4::text, $5::text, $6::text, $7::text))))`,
			pull.Repo, pull.Number, payload.UpdatedAt, payload.Head.SHA, payload.Base.Ref, payload.Head.Ref, payload.Title).Scan(&overtaken); err != nil {
			return err
		}
		if overtaken {
			return fmt.Errorf("the head of %s#%d overtook its input read", pull.Repo, pull.Number)
		}
		if _, err := tx.Exec(ctx, `
			update pull_request_items set own_claims_unread = false, own_words_unread = false
			where repo = $1 and number = $2 and (own_claims_unread or own_words_unread is distinct from false) and xmin::text = $3`, item, pull.Number, itemBefore); err != nil {
			return err
		}
		attributed, err := r.attributor.headAttribution(ctx, silentLog, tx, facts, headRepo)
		if err != nil {
			return err
		}
		attributed.messages = facts.CommitMessages
		head := headRow(pull.Repo, "", payload, attributed, &now)
		head.attributionCheck = &headAttributionCheck{attributor: r.attributor, facts: facts, headRepo: headRepo}
		written, err = upsertPullRequestHeadInTx(ctx, tx, r.events, head)
		if err != nil {
			return err
		}
		stored, err := storeItemWords(ctx, tx, written.repo, pull.Number, words)
		if err != nil {
			return err
		}
		if !stored {
			return fmt.Errorf("the head of %s#%d overtook its input read", pull.Repo, pull.Number)
		}
		_, err = tx.Exec(ctx, refreshItemClaims, item, pull.Number)
		return err
	})
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	for _, event := range written.moved {
		r.events.Publish(event)
	}
	return nil
}
