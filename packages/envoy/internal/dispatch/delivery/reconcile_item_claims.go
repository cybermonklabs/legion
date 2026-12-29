package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	observedItemReadCalls   = 1 + 2*maxCommitPages
	pullRequestCommitsLimit = 250
	comparedCommitPages     = 100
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

var (
	errCommitListCutOff = errors.New("GitHub gives not every commit of the pull request")
	errHeadOvertookRead = errors.New("the stored head overtook the read of its words")
	errParentHeadMoved  = errors.New("the stored head of a parent's pull request is not GitHub's")
)

type itemRefusal string

const (
	itemRefused       itemRefusal = "refused"
	itemNotFound      itemRefusal = "not_found"
	itemNotInstalled  itemRefusal = "not_installed"
	itemCommitsCutOff itemRefusal = "commits_cut_off"
)

func itemRefusalOf(err error) itemRefusal {
	var pages githubapp.PageLimitError
	switch {
	case errors.Is(err, githubapp.ErrNoAppKey), errors.Is(err, githubapp.ErrNoInstallation), errors.Is(err, githubapp.ErrInstallationSuspended):
		return itemNotInstalled
	case errors.Is(err, ErrPullRequestNotFound):
		return itemNotFound
	case errors.Is(err, errCommitListCutOff), errors.As(err, &pages):
		return itemCommitsCutOff
	case commitReadRefusedForGood(err):
		return itemRefused
	}
	return ""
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

func refuseObservedItemRead(ctx context.Context, pool *store.Pool, pull PullRequestKey, refusal itemRefusal, now time.Time) error {
	tx, err := pool.Begin(store.WithoutBeforeCommit(ctx))
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := store.AsOwner(ctx, tx, store.OwnerStoresPullRequestHeads, func(tx pgx.Tx) error {
		if err := lockHeadLinkReadOf(ctx, tx, pull.Repo, pull.Number); err != nil {
			return err
		}
		return refuseItemWords(ctx, tx, refs.RepoKey(pull.Repo), pull.Number, refusal, now)
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func refuseItemWords(ctx context.Context, tx pgx.Tx, item string, number int, refusal itemRefusal, now time.Time) error {
	tag, err := tx.Exec(ctx, `
		update pull_request_items
		set item_claims_gone_since = coalesce(item_claims_gone_since, $3::timestamptz), item_refused_at = $3::timestamptz, item_refusal = $4
		where repo = $1 and number = $2 and (item_claims_unread or item_words_unread or own_words_owed_head is not null)`, item, number, now, string(refusal))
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

func (head PullRequestHead) readsWords() bool {
	return head.itemEvidence != nil && head.itemEvidence.whole
}

func storeReadWords(ctx context.Context, tx pgx.Tx, head PullRequestHead) error {
	item, evidence := refs.RepoKey(head.Repo), head.itemEvidence
	if head.itemRefusal != "" {
		return refuseItemWords(ctx, tx, item, head.Number, head.itemRefusal, time.Now())
	}
	if !head.readsWords() || !strings.EqualFold(evidence.check.facts.Repo, head.Repo) {
		return nil
	}
	stored, err := storeItemWords(ctx, tx, head.Repo, head.Number, evidence.ownInputs(itemAnswerOf(head, false).head))
	if err != nil || !stored {
		return err
	}
	_, err = tx.Exec(ctx, refreshItemClaims, item, head.Number)
	return err
}

func storeItemWords(ctx context.Context, tx pgx.Tx, repo string, number int, words itemOwnInputs) (bool, error) {
	encoded, err := json.Marshal(words)
	if err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `
		update pull_request_items i
		set own_inputs = $4::jsonb || jsonb_build_object('read_inputs_digest', h.read_inputs_digest),
			own_words_owed_head = null, item_claims_gone_since = null, item_claims_retry_after = null, item_refused_at = null, item_refusal = null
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
	readVia, _, err := pullRequestReadVia(ctx, r.pool, pull.Repo, pull.Number)
	if err != nil {
		return err
	}
	tokenOwner, tokenName := owner, name
	if readVia != "" {
		if tokenOwner, tokenName, err = refs.SplitGitHubRepo(readVia); err != nil {
			return err
		}
	}
	tokenSource := func() (string, error) { return r.github.RepositoryToken(ctx, tokenOwner, tokenName) }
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
	at := payloadCommitHead(payload)
	var list githubapp.CommitList
	var whole bool
	if payload.Commits <= pullRequestCommitsLimit {
		list, err = fetchCommitList(ctx, r.clock, r.github, tokenSource, owner, name, pull.Number)
		used += list.Pages
		if err != nil {
			return err
		}
		whole = at.whole(list, false)
	}
	if pages := max(maxCommitPages, (payload.Commits+99)/100); !whole && pages <= comparedCommitPages {
		list, err = r.github.CompareCommits(ctx, owner, name, payload.Base.Ref, payload.Head.SHA, pages, commitPageLimit, tokenSource, pageRetry(r.clock))
		used += list.Pages
		if err != nil {
			return err
		}
		whole = at.whole(list, true)
	}
	if !whole {
		return fmt.Errorf("read the commits of %s#%d: %w", pull.Repo, pull.Number, errCommitListCutOff)
	}
	err = r.storeItemRead(ctx, pull, itemBefore, payload, list.Messages, now)
	if errors.Is(err, errParentHeadMoved) {
		_, err = r.attributor.refreshPullRequestHead(ctx, r.clock, r.pool, r.github, r.events, pull.Repo, pull.Number, now, false)
		if err == nil {
			err = fmt.Errorf("%w: %s#%d", errHeadOvertookRead, pull.Repo, pull.Number)
		}
	}
	return err
}

func itemReadWords(repo string, payload pullRequestPayload, messages []string) (attributionFacts, itemOwnInputs) {
	facts := payloadFacts(repo, payload)
	facts.CommitMessages = nonNil(messages)
	inputs := attributionInputsFrom(facts)
	headRepo := headRepositoryOf(payload, repo)
	inputs.HeadRepo = &headRepo
	inputs.TitleOnlyKeys = nonNil(inputs.TitleOnlyKeys)
	inputs.TitleKeys = nonNil(inputs.TitleKeys)
	inputs.CitedIssues = nonNil(inputs.CitedIssues)
	inputs.BranchKeys = nonNil(inputs.BranchKeys)
	inputs.CommitKeys = nonNil(inputs.CommitKeys)
	inputs.BodyTrailerKeys = nonNil(inputs.BodyTrailerKeys)
	inputs.CommitTrailerKeys = nonNil(inputs.CommitTrailerKeys)
	return facts, itemOwnInputs{
		Version: attributiontext.Version, Head: payload.Head.SHA, Base: payload.Base.Ref,
		Branch: payload.Head.Ref, Title: payload.Title, EventAt: payload.UpdatedAt,
		URL: payload.HTMLURL, Inputs: inputs,
	}
}

func (r *Reconcile) storeItemRead(ctx context.Context, pull PullRequestKey, itemBefore string, payload pullRequestPayload, messages []string, now time.Time) error {
	item := refs.RepoKey(pull.Repo)
	facts, words := itemReadWords(pull.Repo, payload, messages)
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
		rows, err := tx.Query(ctx, `
			select repo, event_at, coalesce(read_via, '') <> '',
				(head_sha, base_ref, head_ref, title) is not distinct from ($3::text, $4::text, $5::text, $6::text)
			from pull_request_heads where regexp_replace(lower(repo), '\.git$', '') = $1 and number = $2 order by repo`,
			item, pull.Number, payload.Head.SHA, payload.Base.Ref, payload.Head.Ref, payload.Title)
		if err != nil {
			return err
		}
		type storedHead struct {
			Repo           string
			EventAt        *time.Time
			OfParent, Same bool
		}
		heads, err := pgx.CollectRows(rows, pgx.RowToStructByPos[storedHead])
		if err != nil {
			return err
		}
		same := !slices.ContainsFunc(heads, func(head storedHead) bool { return !head.Same })
		if slices.ContainsFunc(heads, func(head storedHead) bool {
			switch {
			case head.EventAt == nil:
				return false
			case head.Same:
				return head.EventAt.After(*payload.UpdatedAt) && head.EventAt.After(now.Add(-unreadWordsMore))
			}
			return !head.EventAt.Before(*payload.UpdatedAt)
		}) {
			return fmt.Errorf("%w: %s#%d", errHeadOvertookRead, pull.Repo, pull.Number)
		}
		if _, err := tx.Exec(ctx, `
			update pull_request_items set own_claims_unread = false, own_words_unread = false
			where repo = $1 and number = $2 and (own_claims_unread or own_words_unread is distinct from false) and xmin::text = $3`, item, pull.Number, itemBefore); err != nil {
			return err
		}
		if len(heads) == 0 {
			return storeUnknownItemWords(ctx, tx, item, pull.Number, words)
		}
		at := heads[0].Repo
		if same {
			words.EventAt = heads[0].EventAt
		} else {
			if heads[0].OfParent {
				return fmt.Errorf("%w: %s#%d", errParentHeadMoved, pull.Repo, pull.Number)
			}
			attributed, err := r.attributor.headAttribution(ctx, silentLog, tx, facts, *words.Inputs.HeadRepo)
			if err != nil {
				return err
			}
			attributed.messages = facts.CommitMessages
			head := headRow(pull.Repo, "", payload, attributed, &now)
			head.attributionCheck = &headAttributionCheck{attributor: r.attributor, facts: facts, headRepo: *words.Inputs.HeadRepo}
			if written, err = upsertPullRequestHeadInTx(ctx, tx, r.events, head); err != nil {
				return err
			}
			at = written.repo
		}
		stored, err := storeItemWords(ctx, tx, at, pull.Number, words)
		if err != nil {
			return err
		}
		if !stored {
			return fmt.Errorf("%w: %s#%d", errHeadOvertookRead, pull.Repo, pull.Number)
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

func storeUnknownItemWords(ctx context.Context, tx pgx.Tx, item string, number int, words itemOwnInputs) error {
	encoded, err := json.Marshal(words)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		update pull_request_items set own_inputs = $3::jsonb, own_words_owed_head = null, item_claims_gone_since = null, item_claims_retry_after = null
		where repo = $1 and number = $2`, item, number, encoded); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `select settle_pull_request_item_claim_marks($1, $2, jsonb_build_array(jsonb_build_object('head_sha', $3::text, 'head_ref', $4::text)))`,
		item, number, words.Head, words.Branch)
	return err
}
