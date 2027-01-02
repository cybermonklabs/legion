package delivery

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

type windowReadinessReviewRef struct {
	Node   string `json:"node"`
	Commit string `json:"commit"`
}

type windowReadinessReviewProof struct {
	windowReadinessReviewRef
	state string
}

type windowReadinessApproval struct {
	windowReadinessReviewRef
	ID int64     `json:"id"`
	At time.Time `json:"at"`
}

func (a *windowReadinessApproval) proof() windowReadinessReviewProof {
	return windowReadinessReviewProof{a.windowReadinessReviewRef, "APPROVED"}
}

type windowReadinessChangeRequest struct {
	windowReadinessReviewRef
	ID          int64                    `json:"id"`
	Reviewer    string                   `json:"reviewer"`
	ReviewerID  string                   `json:"reviewer_id,omitempty"`
	At          time.Time                `json:"at"`
	Replacement *windowReadinessApproval `json:"replacement,omitempty"`
}

func (w windowReadinessChangeRequest) replacedBy(reviews []windowReview) bool {
	return slices.ContainsFunc(reviews, func(v windowReview) bool {
		if !v.opinion() || v.State != "APPROVED" || v.DatabaseID == w.ID || !w.before(v.SubmittedAt, v.DatabaseID) {
			return false
		}
		if w.ReviewerID != "" {
			return v.Author.ID == w.ReviewerID
		}
		return strings.EqualFold(v.Author.Login, w.Reviewer)
	})
}

func (w windowReadinessChangeRequest) before(at time.Time, id int64) bool {
	return w.At.Before(at) || w.At.Equal(at) && w.ID < id
}

type windowReadinessReviewFences struct {
	dismissals []windowReadinessReviewRef
	requests   []windowReadinessChangeRequest
}

type windowReadinessStatus struct {
	SHA         string    `json:"sha"`
	Context     string    `json:"context"`
	State       string    `json:"state"`
	App         int64     `json:"app,omitempty"`
	Run         int64     `json:"run,omitempty"`
	Conclusion  string    `json:"conclusion,omitempty"`
	Rerequested bool      `json:"rerequested,omitempty"`
	At          time.Time `json:"created_at"`
}

type windowReadinessCheckKey struct {
	sha, name string
	app       int64
}

func (s windowReadinessStatus) key() windowReadinessCheckKey {
	return windowReadinessCheckKey{s.SHA, s.Context, s.App}
}

func (s windowReadinessStatus) supersedes(old windowReadinessStatus) bool {
	if s.Run != old.Run {
		return s.Run > old.Run
	}
	if s.Run == 0 {
		return s.At.After(old.At) || s.At.Equal(old.At) && !strings.EqualFold(s.State, old.State)
	}
	if old.Rerequested || s.Rerequested {
		return s.At.After(old.At) || s.Rerequested && !old.Rerequested && s.At.Equal(old.At)
	}
	if s.At.Before(old.At) {
		return false
	}
	phase, oldPhase := readinessRunPhase(s.State), readinessRunPhase(old.State)
	return phase > oldPhase || phase == oldPhase && (s.At.After(old.At) || old.Conclusion == "" && s.Conclusion != "")
}

func readinessRunPhase(state string) int {
	switch {
	case strings.EqualFold(state, "completed"):
		return 3
	case strings.EqualFold(state, "in_progress"):
		return 2
	case strings.EqualFold(state, "queued"):
		return 1
	}
	return 0
}

func lockReadinessChecks(ctx context.Context, tx pgx.Tx, repo, sha string) error {
	_, err := advisorystore.LockMergeWindowReadinessCheck(repo, sha).Exec(ctx, tx)
	return err
}

func writeRecentReadinessChecks(ctx context.Context, tx pgx.Tx, repo string, checks []windowReadinessStatus) error {
	if len(checks) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `
		insert into merge_window_readiness_check_runs (repo, sha, name, app, recorded_at, witness)
		select $1, item->>'sha', item->>'context', coalesce((item->>'app')::bigint, 0), clock_timestamp(), item
		from jsonb_array_elements($2::jsonb) as checks(item)
		on conflict (repo, sha, name, app) do update
		set recorded_at = excluded.recorded_at, witness = excluded.witness`, repo, checks)
	return err
}

func recordRecentReadinessCheck(ctx context.Context, tx pgx.Tx, repo string, s windowReadinessStatus) error {
	if err := lockReadinessChecks(ctx, tx, repo, s.SHA); err != nil {
		return err
	}
	var old windowReadinessStatus
	err := tx.QueryRow(ctx, `select witness from merge_window_readiness_check_runs
		where repo = $1 and sha = $2 and name = $3 and app = $4`, repo, s.SHA, s.Context, s.App).Scan(&old)
	switch {
	case err == pgx.ErrNoRows || err == nil && s.supersedes(old):
		return writeRecentReadinessChecks(ctx, tx, repo, []windowReadinessStatus{s})
	default:
		return err
	}
}

func recentReadinessChecks(ctx context.Context, tx pgx.Tx, repo string, o *mergewindow.GitHubReadiness) ([]windowReadinessStatus, error) {
	if o == nil || o.Rules == nil {
		return nil, nil
	}
	a, b := o.Head, o.MergeCommit
	if b != "" && b < a {
		a, b = b, a
	}
	if err := lockReadinessChecks(ctx, tx, repo, a); err != nil {
		return nil, err
	}
	if b != "" && b != a {
		if err := lockReadinessChecks(ctx, tx, repo, b); err != nil {
			return nil, err
		}
	}
	rows, err := tx.Query(ctx, `select witness from merge_window_readiness_check_runs
		where repo = $1 and sha in ($2, $3) order by sha, name, app`, repo, a, b)
	if err != nil {
		return nil, err
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[windowReadinessStatus])
	if err != nil {
		return nil, err
	}
	index := make(map[windowReadinessCheckKey]int, len(held))
	for i, s := range held {
		index[s.key()] = i
	}
	var changed map[windowReadinessCheckKey]windowReadinessStatus
	for _, set := range []*mergewindow.GitHubReadinessChecks{o.HeadChecks, o.MergeChecks} {
		if set == nil {
			continue
		}
		for _, g := range set.Contexts {
			if g.Run == 0 {
				continue
			}
			s := windowReadinessStatus{SHA: set.Commit, Context: g.Name, App: g.App, Run: g.Run,
				State: g.State, Conclusion: g.Conclusion, At: g.At}
			key := s.key()
			if i, ok := index[key]; ok {
				if !s.supersedes(held[i]) {
					continue
				}
				held[i] = s
			} else {
				index[key] = len(held)
				held = append(held, s)
			}
			if changed == nil {
				changed = make(map[windowReadinessCheckKey]windowReadinessStatus)
			}
			changed[key] = s
		}
	}
	if len(changed) != 0 {
		writes := make([]windowReadinessStatus, 0, len(changed))
		for _, s := range changed {
			writes = append(writes, s)
		}
		if err := writeRecentReadinessChecks(ctx, tx, repo, writes); err != nil {
			return nil, err
		}
	}
	return held, nil
}

func (f *windowReadinessFence) rememberStatus(s windowReadinessStatus) bool {
	at := slices.IndexFunc(f.Statuses, func(h windowReadinessStatus) bool { return h.key() == s.key() })
	switch {
	case at < 0:
		f.Statuses = append(f.Statuses, s)
	case s.supersedes(f.Statuses[at]):
		f.Statuses[at] = s
	default:
		return false
	}
	return true
}

// windowReadinessFence holds what review and status events said about a pull request until a
// GitHub read proves it. Retry marks facts that a read left uncovered after an invalidation, or with
// no conflict result, which the readiness repair reads again with no event to come: Retries counts
// such reads in a row, RetryFrom, on the database clock, is when the last of them stored its wait,
// and RetryAt is the earliest time the repair reads them again (windowReadinessRetryBackoff,
// windowConflictRetry).
type windowReadinessFence struct {
	Head              string                         `json:"head,omitempty"`
	Review            bool                           `json:"review,omitempty"`
	Dismissals        []windowReadinessReviewRef     `json:"dismissals,omitempty"`
	Requests          []windowReadinessChangeRequest `json:"change_requests,omitempty"`
	Statuses          []windowReadinessStatus        `json:"statuses,omitempty"`
	Retry             bool                           `json:"retry,omitempty"`
	Retries           int                            `json:"retries,omitempty"`
	RetryFrom         time.Time                      `json:"retry_from,omitzero"`
	RetryAt           time.Time                      `json:"retry_at,omitzero"`
	Incomplete        bool                           `json:"incomplete,omitempty"`
	HeadRepairAt      *time.Time                     `json:"head_repair_at,omitempty"`
	HeadRepairHead    string                         `json:"head_repair_head,omitempty"`
	HeadRepairBaseRef string                         `json:"head_repair_base_ref,omitempty"`
	HeadRepairBaseSHA *string                        `json:"head_repair_base_sha,omitempty"`
	HeadRepairSent    bool                           `json:"head_repair_sent,omitempty"`
	HeadRepairHeldAt  *time.Time                     `json:"head_repair_held_at,omitempty"`
	RefusedAt         *time.Time                     `json:"refused_at,omitempty"`
	RefusedHead       string                         `json:"refused_head,omitempty"`
	RefusedBase       string                         `json:"refused_base,omitempty"`
	RefusedQuick      int                            `json:"refused_quick,omitempty"`
}

func (f *windowReadinessFence) atHead(head string) {
	if f.Head != head {
		f.Head, f.Review, f.Statuses, f.Retries, f.RetryFrom, f.RetryAt = head, false, nil, 0, time.Time{}, time.Time{}
	}
}

func (f *windowReadinessFence) apply(o *mergewindow.GitHubReadiness, p windowGitHubPull, verified map[windowReadinessReviewProof]bool) {
	f.atHead(o.Head)
	if f.Review {
		switch o.Review {
		case "CHANGES_REQUESTED", "REVIEW_REQUIRED":
			f.Review = false
		default:
			o.Review = ""
		}
	}
	f.Dismissals = slices.DeleteFunc(f.Dismissals, func(d windowReadinessReviewRef) bool {
		return verified[windowReadinessReviewProof{d, "DISMISSED"}]
	})
	if o.Review != "APPROVED" && o.Review != "NONE" {
		return
	}
	if len(f.Dismissals) != 0 || slices.ContainsFunc(f.Requests, func(w windowReadinessChangeRequest) bool {
		return p.ReviewsUnread || (!verified[windowReadinessReviewProof{w.windowReadinessReviewRef, "DISMISSED"}] &&
			(w.Replacement == nil || !verified[w.Replacement.proof()]) && !w.replacedBy(p.Reviews.Nodes))
	}) {
		o.Review = ""
	}
}

func (f *windowReadinessFence) recordReview(p map[string]string) {
	id, _ := strconv.ParseInt(p["review_id"], 10, 64)
	proof := windowReadinessReviewRef{Node: p["review_node_id"], Commit: p["commit_id"]}
	if p["action"] == "dismissed" {
		switch {
		case id <= 0 || proof.Node == "" || proof.Commit == "":
			f.Review = true
		case !slices.Contains(f.Dismissals, proof):
			f.Dismissals = append(f.Dismissals, proof)
		}
		return
	}
	changes := strings.EqualFold(p["state"], "changes_requested")
	at := envelopeTime(p["submitted_at"])
	if id <= 0 || p["author"] == "" || at == nil {
		f.Review = f.Review || changes
		return
	}
	w := windowReadinessChangeRequest{windowReadinessReviewRef: proof,
		ID: id, Reviewer: p["author"], ReviewerID: p["review_author_node_id"], At: *at}
	i := slices.IndexFunc(f.Requests, func(old windowReadinessChangeRequest) bool {
		if old.ReviewerID != "" && w.ReviewerID != "" {
			return old.ReviewerID == w.ReviewerID
		}
		return strings.EqualFold(old.Reviewer, w.Reviewer)
	})
	if !changes {
		if i >= 0 && proof.Node != "" && proof.Commit != "" {
			request := &f.Requests[i]
			old := request.Replacement
			if id != request.ID && request.before(*at, id) &&
				(old == nil || old.At.Before(*at) || old.At.Equal(*at) && old.ID < id) {
				request.Replacement = &windowReadinessApproval{windowReadinessReviewRef: proof, ID: id, At: *at}
			}
		}
		return
	}
	switch {
	case i < 0:
		f.Requests = append(f.Requests, w)
	case f.Requests[i].before(w.At, w.ID):
		if a := f.Requests[i].Replacement; a != nil && w.before(a.At, a.ID) {
			w.Replacement = a
		}
		f.Requests[i] = w
	}
}

func (f *windowReadinessFence) applyChecks(o *mergewindow.GitHubReadiness, recent []windowReadinessStatus) {
	for _, s := range recent {
		if (s.SHA == o.Head || s.SHA == o.MergeCommit) && s.requiredBy(o.Rules, nil, nil) {
			f.rememberStatus(s)
		}
	}
	remaining := f.Statuses[:0]
	head, merge := o.HeadChecks, o.MergeChecks
	for _, want := range f.Statuses {
		if want.SHA != o.Head && o.MergeCommit != "" && want.SHA != o.MergeCommit {
			continue
		}
		if o.Rules != nil && !want.requiredBy(o.Rules, nil, nil) {
			continue
		}
		remaining = append(remaining, want)
		if o.Rules == nil {
			continue
		}
		if want.SHA == o.Head {
			if !want.answeredBy(head) {
				o.HeadChecks = nil
			}
		} else if !want.answeredBy(merge) {
			o.MergeChecks = nil
		}
	}
	f.Statuses = remaining
}

func (s windowReadinessStatus) requiredBy(rules *mergewindow.GitHubReadinessRules, required []string, apps map[string][]int64) bool {
	if rules != nil {
		required, apps = rules.Required, rules.Checks.CheckApps
	}
	pins := apps[s.Context]
	return slices.Contains(required, s.Context) && (s.Run == 0 || len(pins) == 0 || slices.Contains(pins, s.App))
}

func (s windowReadinessStatus) answeredBy(set *mergewindow.GitHubReadinessChecks) bool {
	if set == nil || set.Commit != s.SHA {
		return false
	}
	return slices.ContainsFunc(set.Contexts, func(g mergewindow.GitHubCheckEvidence) bool {
		if g.Name != s.Context {
			return false
		}
		if s.Run == 0 {
			return !s.At.IsZero() && g.Run == 0 &&
				(g.At.After(s.At) || g.At.Equal(s.At) && strings.EqualFold(g.State, s.State))
		}
		if g.App != s.App || g.Run < s.Run {
			return false
		}
		if g.Run > s.Run {
			return true
		}
		if s.Rerequested {
			return !s.At.IsZero() && g.At.After(s.At)
		}
		if !s.At.IsZero() && g.At.Before(s.At) {
			return false
		}
		return strings.EqualFold(g.State, s.State) && (s.Conclusion == "" || strings.EqualFold(g.Conclusion, s.Conclusion)) ||
			readinessRunPhase(g.State) > readinessRunPhase(s.State)
	})
}

func invalidateWindowReadiness(ctx context.Context, tx pgx.Tx, source windowSource) error {
	p := source.p
	kind := p["kind"]
	number, _ := strconv.Atoi(p["number"])
	var sha, contextName string
	if status := source.readinessStatus; status != nil {
		kind, sha, contextName = "status", status.SHA, status.Context
	}
	if source.owes != "" {
		kind, number = "unread", source.number
	}
	switch kind {
	case "review":
		if p["action"] != "dismissed" && !strings.EqualFold(p["state"], "approved") && !strings.EqualFold(p["state"], "changes_requested") {
			return nil
		}
		sha = p["head_sha"]
		if number > 0 && sha != "" {
			if _, err := tx.Exec(ctx, windowFactsInsert, source.repo, number, sha); err != nil {
				return err
			}
		}
		if p["action"] == "dismissed" {
			// GitHub keeps an approval at an earlier commit across pushes, so its dismissal
			// matters whichever head the event names.
			sha = ""
		}
	case "pr":
		switch p["action"] {
		case "opened", "reopened", "synchronize", "edited", "converted_to_draft", "ready_for_review", "closed", "review_requested", "review_request_removed":
		default:
			return nil
		}
	case "push":
		branch, ok := strings.CutPrefix(p["ref"], "refs/heads/")
		if !ok || branch == "" || p["before"] == p["after"] {
			return nil
		}
		after := p["after"]
		if commitid.Zero(after) {
			after = ""
		}
		if _, err := store.LockRows(ctx, tx, `select from merge_window_repositories where repo = $1 for no key update`, source.repo); err != nil {
			return err
		}
		priorSHA, priorAt, err := advanceWindowTaskBase(ctx, tx, source.repo, branch, p["before"], after, envelopeTime(p["pushed_at"]))
		if err != nil {
			return err
		}
		if err := resetWindowReadinessTarget(ctx, tx, source.repo, branch, after, priorSHA, priorAt); err != nil {
			return err
		}
		return recordWindowReadinessPush(ctx, tx, source.repo, branch)
	case "checks":
		sha = p["sha"]
		if sha == "" || number <= 0 {
			return nil
		}
	case "status":
		if s := source.readinessStatus; s.Run > 0 {
			if err := recordRecentReadinessCheck(ctx, tx, source.repo, *s); err != nil {
				return err
			}
		}
	case "unread":
	default:
		return nil
	}
	if number == 0 && kind != "status" {
		return nil
	}
	// Before a pull request's first observation (bootstrap) the rules recorded on the repository's
	// row say which statuses can make a read due, while they are read: a ruleset wake makes them
	// unread (reviews_read) until the window records the rules GitHub applies now, and until then
	// the intake keeps every status, as it does where no rules are known.
	rows, err := tx.Query(ctx, `select f.number, f.head_sha, v.observation, f.github_readiness_fence,
			proof.verified,
			case when proof.bootstrap and w.reviews_read then w.required_checks end,
			case when proof.bootstrap and w.reviews_read then w.required_check_apps end
		from pull_request_window_facts f
		cross join lateral (
			select f.github_readiness->>'head' as head,
				coalesce(f.github_readiness->>'merge_commit', f.github_readiness->'merge_checks'->>'commit') as merge_commit
		) as seen
		cross join lateral (select case when $4 = '' or $3 in (seen.head, seen.merge_commit)
			then f.github_readiness end as observation) v
		left join merge_window_repositories w on $4 <> '' and w.repo = f.repo
		cross join lateral (
			select coalesce(v.observation->'rules'->>'ref' =
				workflow_task_readiness_policy_ref(v.observation->>'base_ref', seen.head, f.stack_head, f.stack_base, f.stack_base_ref), false) as verified,
				(f.github_readiness is null and w.merge_queue is not null and exists (
					select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number
					and h.head_sha = f.head_sha and h.base_ref = w.default_branch and h.state = 'open'
				)) as bootstrap
		) proof
		where f.repo = $1 and ($2 = 0 or f.number = $2)
		and ($3 = '' or $3 in (f.head_sha, seen.head, seen.merge_commit))
		and ($4 = '' or (v.observation->>'non_candidate' is distinct from 'true' and
			case when proof.verified then v.observation->'rules'->'required' ? $4
				when proof.bootstrap then not w.reviews_read or $4 = any(w.required_checks)
				else true end))
		order by f.number for update of f`, source.repo, number, sha, contextName)
	if err != nil {
		return err
	}
	type held struct {
		number   int
		head     string
		o        *mergewindow.GitHubReadiness
		f        *windowReadinessFence
		verified bool
		required []string
		apps     map[string][]int64
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (held, error) {
		var h held
		err := row.Scan(&h.number, &h.head, &h.o, &h.f, &h.verified, &h.required, &h.apps)
		return h, err
	})
	if err != nil {
		return err
	}
	changed := false
	for _, h := range found {
		invalidate := true
		if kind == "review" {
			if sha != "" && h.head != sha {
				continue
			}
			if h.f == nil {
				h.f = &windowReadinessFence{Head: h.head}
			}
			h.f.atHead(h.head)
		} else {
			if h.o != nil {
				h.head = h.o.Head
			}
			if h.f == nil {
				h.f = &windowReadinessFence{Head: h.head}
			}
			if kind == "status" && h.o == nil {
				h.f.atHead(h.head)
			}
		}
		switch kind {
		case "review":
			h.f.recordReview(p)
			if h.o != nil {
				h.o.Review = ""
				h.o.NonCandidate = false
			}
		case "checks":
			if h.o == nil {
				continue
			}
			var settlement, view []byte
			if err := tx.QueryRow(ctx, `select (select settlement from pull_request_window_checks
				where repo = $1 and number = $2 and head_sha = $3), (select settlement from pull_request_event_window_checks
				where repo = $1 and number = $2 and head_sha = $3 and (select serving from ci_lane_serving))`,
				source.repo, h.number, h.head).Scan(&settlement, &view); err != nil {
				return err
			}
			if readinessChecksNotBehind(h.o.HeadChecks, h.o.Rules, settlement, view) {
				continue
			}
			h.o.HeadChecks = nil
		case "status":
			s := *source.readinessStatus
			var rules *mergewindow.GitHubReadinessRules
			var checks *mergewindow.GitHubReadinessChecks
			if h.verified {
				rules, checks = h.o.Rules, h.o.HeadChecks
				if s.SHA != h.head {
					checks = h.o.MergeChecks
				}
			}
			known := h.verified || h.required != nil
			if known && !s.requiredBy(rules, h.required, h.apps) {
				continue
			}
			// Keep the delivery while rules are unread, but only a known
			// required check can make a targeted readiness read due.
			invalidate = known && !s.answeredBy(checks)
			if !h.f.rememberStatus(s) {
				continue
			}
			if h.o != nil && invalidate {
				if s.SHA == h.head {
					h.o.HeadChecks = nil
				} else {
					h.o.MergeChecks = nil
				}
			}
		default:
			if h.o != nil {
				h.o.Conflict, h.o.Review, h.o.HeadChecks, h.o.MergeChecks = "UNKNOWN", "", nil, nil
				h.o.CensusOwedFrom = nil
				if kind != "pr" || p["action"] != "edited" {
					h.o.MergeabilityPending, h.o.NonCandidate = false, false
				}
			}
		}
		if _, err := tx.Exec(ctx, `update pull_request_window_facts set github_readiness = $3, github_readiness_fence = $4,
			github_readiness_invalidated_at = case when $5 then clock_timestamp() else github_readiness_invalidated_at end
			where repo = $1 and number = $2`, source.repo, h.number, h.o, h.f, invalidate); err != nil {
			return err
		}
		changed = changed || invalidate
	}
	if !changed {
		return nil
	}
	_, err = tx.Exec(ctx, `select pg_notify($1, ''), pg_notify($2, '')`, MergeWindowRefreshChannel, mergewindow.MergeWindowChannel)
	return err
}

func resetWindowReadinessTarget(ctx context.Context, tx pgx.Tx, repo, branch, after string, priorSHA *string, priorAt *time.Time) error {
	_, err := tx.Exec(ctx, `
		with locked as (
			select f.number from pull_request_window_facts f
			where f.repo = $1 and f.github_readiness->>'base_ref' = $2
			and (f.github_readiness->>'base' is distinct from $3
				and not exists (select from merge_window_repositories w
					where w.repo = $1 and w.default_branch = $2 and w.base_sha = $3)
				or f.github_readiness->>'base' = $3 and $5::text is distinct from $3
					and (f.github_readiness->>'read_at')::timestamptz < $6::timestamptz)
			and (f.github_readiness->>'conflict' is distinct from 'UNKNOWN'
				or f.github_readiness->>'base_pushed' is distinct from 'true'
				or f.github_readiness ?| array['mergeability_pending', 'merge_checks', 'non_candidate'])
			order by f.number for update of f
		), reset as (
			update pull_request_window_facts f
			set github_readiness = (f.github_readiness - array['mergeability_pending', 'merge_checks', 'non_candidate'])
				|| '{"conflict":"UNKNOWN","base_pushed":true}'::jsonb
			from locked where f.repo = $1 and f.number = locked.number
			returning f.number
		)
		select pg_notify($4, '') where exists (select from reset)`, repo, branch, after, mergewindow.MergeWindowChannel, priorSHA, priorAt)
	return err
}

func recordWindowReadinessPush(ctx context.Context, tx pgx.Tx, repo, branch string) error {
	_, err := tx.Exec(ctx, `
		with target as (
			select repo, default_branch from merge_window_repositories w where w.repo = $1
			and (w.default_branch = $2 or exists (
				select from pull_request_heads h where lower(h.repo) = w.repo and h.base_ref = $2 and h.state = 'open'))
		), owed as (
			update merge_window_repositories w set github_readiness_push_at = clock_timestamp()
			from target where w.repo = target.repo and w.github_readiness_push_at is null
			returning w.repo
		)
		select pg_notify($3, '') from owed
		union all
		select pg_notify($4, '') from target where exists (
			select 1 `+windowReadinessLanding+` and st.repo = target.repo and
				(target.default_branch = $2 or exists (
					select from pull_request_heads h where lower(h.repo) = st.repo and h.state = 'open'
					and h.base_ref = $2 and h.number = (member->>'number')::int and h.head_sha = member->>'head')))
		`, repo, branch, MergeWindowReadinessBackstopChannel, MergeWindowRefreshChannel)
	return err
}

func (r *WindowReconcile) readinessReviewFences(ctx context.Context, repo string, cost *windowPassCost) (map[int]windowReadinessReviewFences, error) {
	if held, ok := cost.readinessReviewFences[repo]; ok {
		return held, nil
	}
	rows, err := r.pool.Query(ctx, `select number, github_readiness_fence->'dismissals', github_readiness_fence->'change_requests'
		from pull_request_window_facts where repo = $1 and github_readiness_fence ?| array['dismissals', 'change_requests']`, repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	held := make(map[int]windowReadinessReviewFences)
	for rows.Next() {
		var number int
		var reviews windowReadinessReviewFences
		if err := rows.Scan(&number, &reviews.dismissals, &reviews.requests); err != nil {
			return nil, err
		}
		held[number] = reviews
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if cost.readinessReviewFences == nil {
		cost.readinessReviewFences = make(map[string]map[int]windowReadinessReviewFences)
	}
	cost.readinessReviewFences[repo] = held
	return held, nil
}

func (f windowReadinessReviewFences) reviewsToVerify(p windowGitHubPull) []windowReadinessReviewProof {
	var proofs []windowReadinessReviewProof
	for _, d := range f.dismissals {
		proofs = append(proofs, windowReadinessReviewProof{d, "DISMISSED"})
	}
	for _, w := range f.requests {
		if w.replacedBy(p.Reviews.Nodes) {
			continue
		}
		d := windowReadinessReviewProof{w.windowReadinessReviewRef, "DISMISSED"}
		if w.Node != "" && w.Commit != "" && !slices.Contains(proofs, d) {
			proofs = append(proofs, d)
		}
		if w.Replacement != nil {
			proofs = append(proofs, w.Replacement.proof())
		}
	}
	return proofs
}

func (r *WindowReconcile) readVerifiedReadinessReviews(ctx context.Context, repo windowRepo, p windowGitHubPull, decision string,
	proofs []windowReadinessReviewProof, cost *windowPassCost) map[windowReadinessReviewProof]bool {
	var witnessed map[windowReadinessReviewProof]bool
	for _, d := range proofs {
		var data struct {
			Node *struct {
				ID     string             `json:"id"`
				State  string             `json:"state"`
				Commit windowReadinessOID `json:"commit"`
				Pull   struct {
					Number int             `json:"number"`
					Head   string          `json:"headRefOid"`
					Review json.RawMessage `json:"reviewDecision"`
					Repo   struct {
						Name string `json:"nameWithOwner"`
					} `json:"repository"`
				} `json:"pullRequest"`
			} `json:"node"`
		}
		if _, err := r.query(ctx, repo, `query($id:ID!){node(id:$id){... on PullRequestReview{
		   id state commit{oid} pullRequest{number headRefOid reviewDecision repository{nameWithOwner}}
		}} rateLimit{cost}}`, windowReviewNodeVariables{ID: d.Node}, &data, cost); err != nil {
			cost.leftUnreadError(repo.full, p.Number, "could not verify the readiness review", windowReadFailure{err}, "github_readiness_review")
			continue
		}
		n := data.Node
		if n != nil && n.ID == d.Node && n.State == d.state &&
			n.Commit.OID == d.Commit && n.Pull.Number == p.Number && n.Pull.Head == p.Head &&
			strings.EqualFold(n.Pull.Repo.Name, repo.gitHubName()) && windowReviewDecision(n.Pull.Review) == decision {
			if witnessed == nil {
				witnessed = make(map[windowReadinessReviewProof]bool)
			}
			witnessed[d] = true
		}
	}
	return witnessed
}
