package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/attributiontext"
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
	unread, err := ListObservedUnreadPullRequests(ctx, r.pool, attributionBackfillRows, now)
	if err != nil {
		return err
	}
	budget := newCallBudget(attributionBackfillCalls)
	return boundedFanOut(ctx, reconcilePartialConcurrency, unread, func(ctx context.Context, pull PullRequestKey) error {
		if err := r.readObservedItemClaims(ctx, pull, now, budget); err != nil {
			if limited, ok := githubapp.AsRateLimit(err); ok {
				return limited
			}
			r.logger().Warn("dispatch delivery: read observed pull request words", "repo", pull.Repo, "number", pull.Number, "error", err)
			githubreads.NoteFailuref(ctx, "read the words of observed %s#%d: %w", pull.Repo, pull.Number, err)
			if deferErr := deferObservedItemRead(ctx, r.pool, pull, now); deferErr != nil {
				r.logger().Warn("dispatch delivery: defer unread pull request read", "repo", pull.Repo, "number", pull.Number, "error", deferErr)
			}
		}
		return nil
	})
}

func deferObservedItemRead(ctx context.Context, pool *store.Pool, pull PullRequestKey, now time.Time) error {
	_, err := pool.Exec(ctx, `
		update pull_request_items
		set item_claims_gone_since = coalesce(item_claims_gone_since, $3::timestamptz),
			item_claims_retry_after = $3::timestamptz + least(interval '1 day',
				greatest(interval '15 minutes', $3::timestamptz - coalesce(item_claims_gone_since, $3::timestamptz)))
		where repo = $1 and number = $2 and item_claims_unread`,
		refs.RepoKey(pull.Repo), pull.Number, now)
	return err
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
		return fmt.Errorf("the commit list of %s#%d ends before its head", pull.Repo, pull.Number)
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
	encoded, err := json.Marshal(itemOwnInputs{
		Version: attributiontext.Version, Head: payload.Head.SHA, Base: payload.Base.Ref,
		Branch: payload.Head.Ref, Title: payload.Title, EventAt: payload.UpdatedAt,
		URL: payload.HTMLURL, Inputs: inputs,
	})
	if err != nil {
		return err
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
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
		var current bool
		if err := tx.QueryRow(ctx, `
			select exists (select from pull_request_heads
				where repo = $1 and number = $2 and head_sha = $3 and base_ref = $4
					and head_ref = $5 and title = $6 and event_at is not distinct from $7::timestamptz)`,
			written.repo, pull.Number, payload.Head.SHA, payload.Base.Ref, payload.Head.Ref, payload.Title, payload.UpdatedAt).Scan(&current); err != nil {
			return err
		}
		if !current {
			return fmt.Errorf("the head of %s#%d overtook its input read", pull.Repo, pull.Number)
		}
		if _, err := tx.Exec(ctx, `update pull_request_items
			set own_inputs = $3::jsonb, item_claims_gone_since = null, item_claims_retry_after = null
			where repo = $1 and number = $2`, item, pull.Number, encoded); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `select refresh_pull_request_item_claims($1, $2)`, written.repo, pull.Number); err != nil {
			return err
		}
		if err := store.CopyKeys(ctx, tx, "pull_request_items", map[string]any{"repo": item, "number": pull.Number}); err != nil {
			return err
		}
		return store.CopyKeys(ctx, tx, "pull_request_heads", map[string]any{"repo": written.repo, "number": pull.Number})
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
