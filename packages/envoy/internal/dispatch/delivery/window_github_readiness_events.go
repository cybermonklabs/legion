package delivery

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// windowReadinessReviewRef identifies one GitHub review by its node and the commit it reviewed.
type windowReadinessReviewRef struct {
	Node   string `json:"node"`
	Commit string `json:"commit"`
}

// windowReadinessReviewProof names the review and the state a separate node read must confirm.
type windowReadinessReviewProof struct {
	windowReadinessReviewRef
	state string
}

// windowReadinessApproval is a later approval that may replace a change request.
type windowReadinessApproval struct {
	windowReadinessReviewRef
	ID int64     `json:"id"`
	At time.Time `json:"at"`
}

// proof asks GitHub to confirm this exact approval.
func (a *windowReadinessApproval) proof() windowReadinessReviewProof {
	return windowReadinessReviewProof{a.windowReadinessReviewRef, "APPROVED"}
}

// windowReadinessChangeRequest is a review that can mask a positive decision until dismissed
// or replaced by a later opinionated approval of the same reviewer.
type windowReadinessChangeRequest struct {
	windowReadinessReviewRef
	ID          int64                    `json:"id"`
	Reviewer    string                   `json:"reviewer"`
	ReviewerID  string                   `json:"reviewer_id,omitempty"`
	At          time.Time                `json:"at"`
	Replacement *windowReadinessApproval `json:"replacement,omitempty"`
}

// replacedBy reports whether the opinionated review list shows a later approval by this reviewer.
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

// before orders reviews by submission time, then by review ID within the same time.
func (w windowReadinessChangeRequest) before(at time.Time, id int64) bool {
	return w.At.Before(at) || w.At.Equal(at) && w.ID < id
}

// windowReadinessReviewFences are the review records a readiness read may still need to verify.
type windowReadinessReviewFences struct {
	dismissals []windowReadinessReviewRef
	requests   []windowReadinessChangeRequest
}

// windowReadinessStatus is a delivered status context or App check run at an immutable commit.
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

// windowReadinessCheckKey identifies a check at a commit; legacy status contexts have no App.
type windowReadinessCheckKey struct {
	sha, name string
	app       int64
}

// key returns the identity for which s can replace an older observation.
func (s windowReadinessStatus) key() windowReadinessCheckKey {
	return windowReadinessCheckKey{s.SHA, s.Context, s.App}
}

// supersedes reports whether s replaces old for the same key: a higher run ID first,
// then source time for legacy statuses and rerequests, or phase and time for ordinary runs.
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
	phase, oldPhase := cistore.CheckRunProgressRank(s.State), cistore.CheckRunProgressRank(old.State)
	return phase > oldPhase || phase == oldPhase && (s.At.After(old.At) || old.Conclusion == "" && s.Conclusion != "")
}

// lockReadinessChecks serializes check watermarks and readiness writes at the same commit.
func lockReadinessChecks(ctx context.Context, tx pgx.Tx, repo, sha string) error {
	_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('merge-window-readiness-check:' || $1 || ':' || $2, 0))`, repo, sha)
	return err
}

// writeRecentReadinessChecks persists the selected check watermarks for repo.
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

// recordRecentReadinessCheck advances a delivered check's watermark under the commit lock.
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

// recentReadinessChecks takes the observation's commit locks in order, then reads the watermarks
// that can contradict its head and test-merge rollups.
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

// rememberStatus keeps the newest witness for each check identity and reports whether it changed.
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

// windowReadinessFence preserves what a later GitHub read must prove even after it first answers
// the invalidation, because an older replica can still return stale facts.
type windowReadinessFence struct {
	Head       string                         `json:"head,omitempty"`
	Review     bool                           `json:"review,omitempty"`
	Dismissals []windowReadinessReviewRef     `json:"dismissals,omitempty"`
	Requests   []windowReadinessChangeRequest `json:"change_requests,omitempty"`
	Statuses   []windowReadinessStatus        `json:"statuses,omitempty"`
	Retry      bool                           `json:"retry,omitempty"`
}

// atHead resets head-scoped evidence but keeps review identities that can affect a new head.
func (f *windowReadinessFence) atHead(head string) {
	if f.Head != head {
		f.Head, f.Review, f.Statuses = head, false, nil
	}
}

// apply masks a positive review decision while a dismissal or change request remains unverified.
// verified belongs to this same pull request read, not to a newer stored observation.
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

// recordReview remembers a dismissal, the latest change request by reviewer, or an approval
// that followed it. If a negative event lacks identity, the next positive aggregate is unsafe.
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

// applyChecks masks a rollup that does not answer every required watermark for its commit.
// It retains witnesses after an answer and retires test-merge witnesses only on replacement.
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
			continue // the validated replacement has its own, unrelated checks
		}
		if o.Rules != nil && !want.requiredBy(o.Rules, nil, nil) {
			continue
		}
		// Keep the watermark at this immutable commit even after a matching read.
		// A later replica can still answer with an older run or status.
		remaining = append(remaining, want)
		if o.Rules == nil {
			continue // the next verified rules read will decide whether this check applies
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

// requiredBy reports whether the required context and any App pin cover s.
func (s windowReadinessStatus) requiredBy(rules *mergewindow.GitHubReadinessRules, required []string, apps map[string][]int64) bool {
	if rules != nil {
		required, apps = rules.Required, rules.Checks.CheckApps
	}
	pins := apps[s.Context]
	return slices.Contains(required, s.Context) && (s.Run == 0 || len(pins) == 0 || slices.Contains(pins, s.App))
}

// answeredBy accepts evidence for the same commit and context: a newer App run, an answer to
// the same rerequest, or a sufficiently recent matching or later phase of the same run.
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
			cistore.CheckRunProgressRank(g.State) > cistore.CheckRunProgressRank(s.State)
	})
}

// invalidateWindowReadiness masks the facts an event can change and records the fence and
// repair wake in the same transaction. Unrelated events leave readiness alone.
func invalidateWindowReadiness(ctx context.Context, tx pgx.Tx, source windowSource) error {
	p := source.p
	kind := p["kind"]
	number, _ := strconv.Atoi(p["number"])
	var branch, sha, contextName string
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
			// Establish a row even if the first GraphQL answer is still on the wire.
			if _, err := tx.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha)
				values ($1, $2, $3) on conflict do nothing`, source.repo, number, sha); err != nil {
				return err
			}
		}
	case "pr":
		switch p["action"] {
		case "opened", "reopened", "synchronize", "edited", "converted_to_draft", "ready_for_review", "closed":
		default:
			return nil
		}
	case "push":
		var ok bool
		branch, ok = strings.CutPrefix(p["ref"], "refs/heads/")
		if !ok || branch == "" {
			return nil
		}
		var recorded bool
		if err := tx.QueryRow(ctx, `select exists(select from merge_window_repositories
			where repo = $1 and default_branch = $2 and base_sha = $3)`, source.repo, branch, p["after"]).Scan(&recorded); err != nil {
			return err
		}
		if recorded {
			// The projection masks test-merge facts against this recorded base without
			// rewriting each pull request. The ordinary repository change wakes the window.
			_, err := tx.Exec(ctx, `select pg_notify($2, $1) where exists (`+windowReadinessLandingMembers+`)`,
				source.repo, MergeWindowRefreshChannel)
			return err
		}
	case "checks":
		sha = p["sha"]
		if sha == "" || number <= 0 {
			return nil
		}
	case "policy":
		if err := recordReadinessPolicy(ctx, tx, source); err != nil {
			return err
		}
	case "status":
		// Read the policy barrier and take the facts lock in the same order as a
		// policy delivery. The lock covers only this database transaction.
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock_shared(`+readinessPolicyLockKey+`)`, source.repo); err != nil {
			return err
		}
		if s := source.readinessStatus; s.Run > 0 {
			if err := recordRecentReadinessCheck(ctx, tx, source.repo, *s); err != nil {
				return err
			}
		}
	case "unread":
	default:
		return nil
	}
	if number == 0 && kind != "push" && kind != "policy" && kind != "status" {
		return nil
	}
	// A check can race the first observation of a new head. Rules recorded for
	// the previous head cannot decide whether that delivery belongs to a candidate.
	rows, err := tx.Query(ctx, `select f.number, f.head_sha, v.observation, f.github_readiness_fence, c.settlement,
			proof.verified,
			case when proof.bootstrap then w.required_checks end,
			case when proof.bootstrap then w.required_check_apps end
		from pull_request_window_facts f
		left join pull_request_window_checks c on c.repo = f.repo and c.number = f.number and c.head_sha = f.head_sha
		cross join lateral (
			select f.github_readiness->>'head' as head,
				coalesce(f.github_readiness->>'merge_commit', f.github_readiness->'merge_checks'->>'commit') as merge_commit
		) as seen
		cross join lateral (select case when $5 = '' or $4 in (seen.head, seen.merge_commit)
			then f.github_readiness end as observation) v
		left join merge_window_repositories w on $5 <> '' and w.repo = f.repo
		cross join (
			select max(recorded_at) as at from merge_window_readiness_policy_fences
			where repo = $1 and $5 <> ''
		) witness
		cross join lateral (
			select coalesce(v.observation->'rules'->>'ref' = w.default_branch and
				((v.observation->'rules'->>'policy_at')::timestamptz is not distinct from witness.at), false) as verified,
				(f.github_readiness is null and witness.at is null and w.merge_queue is not null and exists (
					select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number
					and h.head_sha = f.head_sha and h.base_ref = w.default_branch and h.state = 'open'
				)) as bootstrap
		) proof
		where f.repo = $1 and ($2 = 0 or f.number = $2)
		and ($3 = '' or f.github_readiness->>'base_ref' = $3)
		and ($4 = '' or $4 in (f.head_sha, seen.head, seen.merge_commit))
		and ($5 = '' or (v.observation->>'non_candidate' is distinct from 'true' and
			case when proof.verified then v.observation->'rules'->'required' ? $5
				when proof.bootstrap then $5 = any(w.required_checks)
				else true end))
		order by f.number for update of f`, source.repo, number, branch, sha, contextName)
	if err != nil {
		return err
	}
	type held struct {
		number     int
		head       string
		o          *mergewindow.GitHubReadiness
		f          *windowReadinessFence
		settlement []byte
		verified   bool
		required   []string
		apps       map[string][]int64
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (held, error) {
		var h held
		err := row.Scan(&h.number, &h.head, &h.o, &h.f, &h.settlement, &h.verified, &h.required, &h.apps)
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
				continue // the delivery describes a different pull request head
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
				h.o.NonCandidate = false // review evidence no longer establishes ineligibility
			}
		case "policy":
			if h.o != nil {
				h.o.Rules = nil
			}
		case "checks":
			if h.o == nil || readinessChecksNotBehind(h.o.HeadChecks, h.o.Rules, h.settlement) {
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
			// A later replica can regress even if the answer we hold already
			// reflects this event. Keep the watermark without masking that answer.
			// Without rule proof, retain the delivery but do not wake the repair lane.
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
		case "push":
			if h.o != nil {
				h.o.Conflict, h.o.MergeChecks = "UNKNOWN", nil
				h.o.NonCandidate = false
			}
		default:
			if h.o != nil {
				h.o.Conflict, h.o.Review, h.o.HeadChecks, h.o.MergeChecks = "UNKNOWN", "", nil, nil
				h.o.NonCandidate = false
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
	_, err = tx.Exec(ctx, `select pg_notify($1, $2), pg_notify($3, $2)`, MergeWindowRefreshChannel, source.repo, mergewindow.MergeWindowChannel)
	return err
}

// readinessReviewFences reads the review witnesses once per repository per pass.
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

// reviewsToVerify selects exact review states to read separately from the paged reviews.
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

// readVerifiedReadinessReviews confirms each review's state only at the observed head and
// decision of the same pull request.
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
		}} rateLimit{cost}}`, map[string]any{"id": d.Node}, &data, cost); err != nil {
			cost.leftUnread(repo.full, p.Number, err.Error(), "github_readiness_review")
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
