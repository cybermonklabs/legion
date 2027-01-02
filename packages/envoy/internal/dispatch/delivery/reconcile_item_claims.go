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
	"github.com/sjawhar/envoy/dispatchwire/report"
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

// ListObservedUnreadPullRequests returns up to limit observed pull requests whose words are still
// to be read: never read whole, or changed since by a push or an edit. One that waits for a retry
// comes after every other. Without everyWord it returns only those that no head row
// is stored of, since any other head is read by its events and the pass over the stale heads.
func ListObservedUnreadPullRequests(ctx context.Context, pool *store.Pool, limit int, now time.Time, everyWord bool) ([]PullRequestKey, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := pool.Query(ctx, `
		select i.repo, i.number
		from pull_request_items i
		where (i.item_claims_unread or i.own_words_owed_head is not null or $3 and i.item_words_unread)
			and ($3 or not exists (select from pull_request_heads h
				where regexp_replace(lower(h.repo), '\.git$', '') = i.repo and h.number = i.number))
			and (i.item_claims_retry_after is null or i.item_claims_retry_after <= $2)
		order by i.item_claims_retry_after nulls first, i.repo collate "C", i.number
		limit $1`, limit, now, everyWord)
	if err != nil {
		return nil, fmt.Errorf("list observed unread pull requests: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[PullRequestKey])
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

func itemSpelling(item string) string {
	if strings.HasSuffix(item, ".git") {
		return item + ".git"
	}
	return item
}

const storedSpelling = `
	select repo from pull_request_heads
	where regexp_replace(lower(repo), '\.git$', '') = $1 and number = $2
	order by lower(repo) = $1 desc, repo limit 1`

const lockItemHeads = `
	select from pull_request_heads h
	where regexp_replace(lower(h.repo), '\.git$', '') = $1 and h.number = $2
	order by h.repo collate "C" for no key update`

func (r *Reconcile) storeObservedPullRequest(ctx context.Context, pull PullRequestKey, now time.Time, budget *callBudget) error {
	if !budget.reserve(observedItemReadCalls) {
		return nil
	}
	defer budget.settle(observedItemReadCalls, observedItemReadCalls)
	_, err := r.attributor.freshPullRequestHead(ctx, r.clock, r.pool, r.github, r.events, nil, itemSpelling(pull.Repo), pull.Number, now, headReadMode{})
	return err
}

var errCommitListCutOff = errors.New("GitHub gives not every commit of the pull request")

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
	_, err := pool.Exec(ctx, deferItemRead, pull.Repo, pull.Number, now)
	return err
}

func refuseObservedItemRead(ctx context.Context, pool *store.Pool, pull PullRequestKey, now time.Time) error {
	tx, err := pool.Begin(store.AsideFromRequest(ctx))
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := store.AsOwner(ctx, tx, store.OwnerStoresPullRequestHeads, func(tx pgx.Tx) error {
		if err := lockHeadLinkReadOf(ctx, tx, pull.Repo, pull.Number); err != nil {
			return err
		}
		if err := store.ExecLockWait(ctx, tx, lockItemHeads, pull.Repo, pull.Number); err != nil {
			return err
		}
		return refuseItemWords(ctx, tx, pull.Repo, refreshItemClaims, pull.Number, now)
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func refuseItemWords(ctx context.Context, tx pgx.Tx, item, settle string, number int, now time.Time) error {
	tag, err := tx.Exec(ctx, `
		update pull_request_items set item_claims_gone_since = coalesce(item_claims_gone_since, $3::timestamptz)
		where repo = $1 and number = $2 and (item_claims_unread or item_words_unread or own_words_owed_head is not null)`, item, number, now)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	if _, err := tx.Exec(ctx, deferItemRead, item, number, now); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, settle, item, number)
	return err
}

const (
	refreshItemClaims = `select refresh_pull_request_item_claims($1, $2)`
	markItemClaims    = `insert into pull_request_item_claim_marks (repo, number) values ($1, $2)`
	keepItemWords     = `
		select maintain_pull_request_item_claims(jsonb_build_array(jsonb_build_object(
			'repo', $1::text, 'number', $2::integer, 'head_sha', '', 'own_issue_keys', $3::text[], 'own_cited_issues', $4::text[])), true)
		where $5 or not exists (select from pull_request_items
			where repo = $1 and number = $2 and own_issue_keys @> $3 and own_cited_issues @> $4)`
	itemWordsEdited = `
		select exists (select from pull_request_items
			where repo = $1 and number = $2 and own_inputs->>'read_inputs_digest' is distinct from '` + editedWordsDigest + `'
				and (lower(((own_inputs->'inputs') - '{BranchKeys,CommitKeys,CommitTrailerKeys,HeadRepo}'::text[])::text)
						<> lower(($3::jsonb - '{BranchKeys,CommitKeys,CommitTrailerKeys,HeadRepo}'::text[])::text)
					or exists (select from unnest($4::text[]) named(key)
						where not (own_inputs->'inputs'->'CommitKeys' ? named.key or own_inputs->'inputs'->'CommitTrailerKeys' ? named.key))))`
	oweEditedWords = `
		update pull_request_items set own_inputs = own_inputs || '{"read_inputs_digest": "` + editedWordsDigest + `"}'
		where repo = $1 and number = $2 and own_inputs is not null`
	editedWordsDigest = "edited"
)

func keepReadWords(ctx context.Context, tx pgx.Tx, item string, head PullRequestHead) error {
	inputs := head.itemEvidence.ownInputs(head).Inputs
	encoded, err := json.Marshal(inputs)
	if err != nil {
		return err
	}
	var edited bool
	commitKeys := slices.Concat(inputs.CommitKeys, inputs.CommitTrailerKeys)
	if err := tx.QueryRow(ctx, itemWordsEdited, item, head.Number, encoded, nonNil(commitKeys)).Scan(&edited); err != nil {
		return err
	}
	if edited {
		if strings.ToLower(head.Repo) == item {
			if err := store.ExecLockWait(ctx, tx, lockItemHeads, item, head.Number); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, oweEditedWords, item, head.Number); err != nil {
			return err
		}
	}
	keys := inputs.wordKeys()
	if len(keys) == 0 && len(inputs.CitedIssues) == 0 && !edited {
		return nil
	}
	_, err = tx.Exec(ctx, keepItemWords, item, head.Number, nonNil(keys), inputs.CitedIssues, edited)
	return err
}

func storeReadWords(ctx context.Context, tx pgx.Tx, head PullRequestHead) error {
	item, evidence := refs.RepoKey(head.Repo), head.itemEvidence
	whole := evidence != nil && evidence.whole
	if evidence != nil && !whole {
		if err := keepReadWords(ctx, tx, item, head); err != nil {
			return err
		}
	}
	if !head.itemWordsRefused && !whole {
		return nil
	}
	settle := markItemClaims
	if strings.ToLower(head.Repo) == item {
		settle = refreshItemClaims
		if err := store.ExecLockWait(ctx, tx, lockItemHeads, item, head.Number); err != nil {
			return err
		}
	}
	if head.itemWordsRefused {
		return refuseItemWords(ctx, tx, item, settle, head.Number, time.Now())
	}
	stored, err := storeItemWords(ctx, tx, head.Repo, head.Number, evidence.ownInputs(head))
	if err != nil || !stored {
		return err
	}
	_, err = tx.Exec(ctx, settle, item, head.Number)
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
			own_words_owed_head = null, item_claims_gone_since = null, item_claims_retry_after = null,
			own_issue_keys = case when i.own_claims_unread or i.own_words_unread is true then i.own_issue_keys else '{}' end,
			own_cited_issues = case when i.own_claims_unread or i.own_words_unread is true then i.own_cited_issues else '{}' end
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
	if err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if err := lockHeadLinkReadOf(ctx, tx, pull.Repo, pull.Number); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `select settle_pull_request_item_claim_marks($1, $2)`, pull.Repo, pull.Number)
		return err
	}); err != nil {
		return fmt.Errorf("settle the item claims of %s#%d before its input read: %w", pull.Repo, pull.Number, err)
	}
	var itemBefore string
	if err := r.pool.QueryRow(ctx, `select xmin::text from pull_request_items where repo = $1 and number = $2`, pull.Repo, pull.Number).Scan(&itemBefore); err != nil {
		return fmt.Errorf("read the item %s#%d before its input read: %w", pull.Repo, pull.Number, err)
	}
	marks, err := unreadMarksMade(ctx, r.pool)
	if err != nil {
		return err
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
	at := payloadCommitHead(payload)
	whole := at.whole(list, false)
	if !whole {
		list, err = r.github.CompareCommits(ctx, owner, name, payload.Base.Ref, payload.Head.SHA, maxCommitPages, commitPageLimit, tokenSource, pageRetry(r.clock))
		used += list.Pages
		if err != nil {
			return err
		}
		whole = at.whole(list, true)
	}
	if !whole {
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
	return retryFinalizationOwners(ctx, func(ahead []store.Owner) error {
		return r.storeObservedItemClaims(ctx, pull, now, itemBefore, payload, facts, headRepo, words, marks, ahead)
	})
}

func (r *Reconcile) storeObservedItemClaims(ctx context.Context, pull PullRequestKey, now time.Time, itemBefore string,
	payload pullRequestPayload, facts attributionFacts, headRepo string, words itemOwnInputs, unreadMarks int64, ahead []store.Owner,
) error {
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	var written headWritten
	err = store.AsOwner(ctx, tx, store.OwnerStoresPullRequestHeads, func(tx pgx.Tx) error {
		spelling := itemSpelling(pull.Repo)
		if err := tx.QueryRow(ctx, storedSpelling, pull.Repo, pull.Number).Scan(&spelling); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read the spelling %s#%d is stored under: %w", pull.Repo, pull.Number, err)
		}
		if err := lockWrittenPullHeads(ctx, tx, []report.ResultPullRequest{
			{Repository: pull.Repo, Number: pull.Number, RepositoryID: payload.Base.Repo.ID, PullID: payload.ID},
			{Repository: spelling, Number: pull.Number},
		}); err != nil {
			return fmt.Errorf("lock the head of %s#%d: %w", pull.Repo, pull.Number, err)
		}
		facts.row.Repo = spelling
		if err := endCommitPullReads(ctx, tx, spelling, payload.Head.SHA); err != nil {
			return err
		}
		attributed, err := r.attributor.headAttribution(ctx, silentLog, tx, facts, headRepo)
		if err != nil {
			return err
		}
		attributed.messages = facts.CommitMessages
		head := headRow(spelling, "", payload, attributed, &now)
		head.unreadMarks = unreadMarks
		head.attributionCheck = &headAttributionCheck{attributor: r.attributor, facts: facts, headRepo: headRepo}
		prepared, err := prepareHead(ctx, tx, r.events, head)
		if err != nil {
			return err
		}
		heldOwners := slices.Concat(ahead, prepared.owners, issueOwners(prepared.credited, head.IssueKey))
		if err := store.LockOwners(ctx, tx, heldOwners...); err != nil {
			return err
		}
		if err := store.ExecLockWait(ctx, tx, lockItemHeads, pull.Repo, pull.Number); err != nil {
			return fmt.Errorf("lock the head rows of %s#%d: %w", pull.Repo, pull.Number, err)
		}
		var overtaken bool
		if err := tx.QueryRow(ctx, `
			select exists (select from pull_request_heads
				where lower(repo) = lower($1) and number = $2
					and (event_at > $3::timestamptz
						or (event_at = $3::timestamptz and
							(head_sha, base_ref, head_ref, title) is distinct from ($4::text, $5::text, $6::text, $7::text))))`,
			spelling, pull.Number, payload.UpdatedAt, payload.Head.SHA, payload.Base.Ref, payload.Head.Ref, payload.Title).Scan(&overtaken); err != nil {
			return err
		}
		if overtaken {
			return fmt.Errorf("the head of %s#%d overtook its input read", pull.Repo, pull.Number)
		}
		if _, err := tx.Exec(ctx, `
			update pull_request_items set own_claims_unread = false, own_words_unread = false
			where repo = $1 and number = $2 and (own_claims_unread or own_words_unread is distinct from false) and xmin::text = $3`, pull.Repo, pull.Number, itemBefore); err != nil {
			return err
		}
		written, err = upsertPreparedHeadInTx(ctx, tx, r.events, head, heldOwners)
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
		_, err = tx.Exec(ctx, refreshItemClaims, pull.Repo, pull.Number)
		return err
	})
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	r.events.Publish(written.moved...)
	return nil
}
