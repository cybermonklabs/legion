package delivery

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type windowReadinessDismissal struct {
	Node   string `json:"node"`
	Commit string `json:"commit"`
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

// An invalidation is not a replacement read. A fence outlives the corresponding mask.
type windowReadinessFence struct {
	Head       string                     `json:"head,omitempty"`
	Base       string                     `json:"base,omitempty"`
	Review     bool                       `json:"review,omitempty"`
	Dismissals []windowReadinessDismissal `json:"dismissals,omitempty"`
	Statuses   []windowReadinessStatus    `json:"statuses,omitempty"`
	Retry      bool                       `json:"retry,omitempty"`
}

func (f *windowReadinessFence) apply(o *mergewindow.GitHubReadiness, dismissed map[string]bool) {
	if f.Head != o.Head {
		f.Head, f.Base, f.Review, f.Statuses = o.Head, "", false, nil
		f.Dismissals = nil
	}
	if f.Base != "" {
		if f.Base == o.Base {
			f.Base = ""
		} else {
			o.Conflict, o.MergeCommit, o.MergeChecks = "UNKNOWN", "", nil
		}
	}
	if f.Review {
		switch o.Review {
		case "CHANGES_REQUESTED", "REVIEW_REQUIRED":
			f.Review = false
		default:
			o.Review = ""
		}
	}
	f.Dismissals = slices.DeleteFunc(f.Dismissals, func(d windowReadinessDismissal) bool { return dismissed[d.Node] })
	if len(f.Dismissals) != 0 && (o.Review == "APPROVED" || o.Review == "NONE") {
		o.Review = ""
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
		return strings.EqualFold(g.State, s.State) && (s.Conclusion == "" || strings.EqualFold(g.Conclusion, s.Conclusion)) ||
			readinessRunPhase(g.State) > readinessRunPhase(s.State)
	})
}

func readinessRunPhase(state string) int {
	switch strings.ToLower(state) {
	case "completed":
		return 3
	case "in_progress":
		return 2
	case "queued", "pending", "requested", "waiting":
		return 1
	default:
		return 0
	}
}

func invalidateWindowReadiness(ctx context.Context, tx pgx.Tx, source windowSource) error {
	p := source.p
	kind := p["kind"]
	number, _ := strconv.Atoi(p["number"])
	var expectedBase, branch, sha, contextName string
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
		expectedBase = p["after"]
		var recorded bool
		if err := tx.QueryRow(ctx, `select exists(select from merge_window_repositories
			where repo = $1 and default_branch = $2 and base_sha = $3)`, source.repo, branch, expectedBase).Scan(&recorded); err != nil {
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
		invalidate := kind != "push"
		if kind == "review" {
			if sha != "" && h.head != sha {
				continue // the delivery describes a different pull request head
			}
			if h.f == nil || h.f.Head != h.head {
				h.f = &windowReadinessFence{Head: h.head}
			}
		} else {
			if h.o != nil {
				h.head = h.o.Head
			}
			if h.f == nil || kind == "status" && h.o == nil && h.f.Head != h.head {
				h.f = &windowReadinessFence{Head: h.head}
			}
		}
		switch kind {
		case "review":
			h.f.Review = h.f.Review || strings.EqualFold(p["state"], "changes_requested")
			if p["action"] == "dismissed" {
				id, _ := strconv.ParseInt(p["review_id"], 10, 64)
				if node := p["review_node_id"]; id > 0 && node != "" && p["commit_id"] != "" {
					if !slices.ContainsFunc(h.f.Dismissals, func(d windowReadinessDismissal) bool { return d.Node == node }) {
						h.f.Dismissals = append(h.f.Dismissals, windowReadinessDismissal{Node: node, Commit: p["commit_id"]})
					}
				} else {
					h.f.Review = true // a legacy event without a review identity cannot prove a positive
				}
			}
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
			at := slices.IndexFunc(h.f.Statuses, func(h windowReadinessStatus) bool {
				return h.SHA == s.SHA && h.Context == s.Context && h.App == s.App
			})
			if at < 0 {
				h.f.Statuses = append(h.f.Statuses, s)
			} else {
				old := h.f.Statuses[at]
				if s.Run < old.Run || s.Run == old.Run && s.At.Before(old.At) ||
					s.Run > 0 && s.Run == old.Run && !s.Rerequested && !s.At.After(old.At) &&
						readinessRunPhase(s.State) < readinessRunPhase(old.State) {
					continue
				}
				h.f.Statuses[at] = s
			}
			if h.o != nil && invalidate {
				if s.SHA == h.head {
					h.o.HeadChecks = nil
				} else {
					h.o.MergeChecks = nil
				}
			}
		case "push":
			h.f.Base = expectedBase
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
		changed = changed || invalidate || kind == "push"
	}
	if !changed {
		return nil
	}
	_, err = tx.Exec(ctx, `select pg_notify($1, $2), pg_notify($3, $2)`, MergeWindowRefreshChannel, source.repo, mergewindow.MergeWindowChannel)
	return err
}

func (r *WindowReconcile) readinessDismissals(ctx context.Context, repo string, cost *windowPassCost) (map[int][]windowReadinessDismissal, error) {
	if held, ok := cost.readinessDismissals[repo]; ok {
		return held, nil
	}
	rows, err := r.pool.Query(ctx, `select number, github_readiness_fence->'dismissals' from pull_request_window_facts
		where repo = $1 and github_readiness_fence ? 'dismissals'`, repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	held := make(map[int][]windowReadinessDismissal)
	for rows.Next() {
		var number int
		var dismissals []windowReadinessDismissal
		if err := rows.Scan(&number, &dismissals); err != nil {
			return nil, err
		}
		held[number] = dismissals
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if cost.readinessDismissals == nil {
		cost.readinessDismissals = make(map[string]map[int][]windowReadinessDismissal)
	}
	cost.readinessDismissals[repo] = held
	return held, nil
}

// A dismissal can leave the aggregate approved. Read only the named review and the
// aggregate beside it, never the pull request's review list or a recomputed approval count.
func (r *WindowReconcile) readAppliedDismissals(ctx context.Context, repo windowRepo, p windowGitHubPull, decision string,
	dismissals []windowReadinessDismissal, cost *windowPassCost) map[string]bool {
	var witnessed map[string]bool
	for _, d := range dismissals {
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
			cost.leftUnread(repo.full, p.Number, err.Error(), "github_readiness_dismissal")
			continue
		}
		n := data.Node
		if n != nil && n.ID == d.Node && n.State == "DISMISSED" &&
			n.Commit.OID == d.Commit && n.Pull.Number == p.Number && n.Pull.Head == p.Head &&
			strings.EqualFold(n.Pull.Repo.Name, repo.gitHubName()) && windowReadinessReview(n.Pull.Review) == decision {
			if witnessed == nil {
				witnessed = make(map[string]bool)
			}
			witnessed[d.Node] = true
		}
	}
	return witnessed
}
