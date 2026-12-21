package delivery

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type windowReadinessStatus struct {
	SHA     string    `json:"sha"`
	Context string    `json:"context"`
	State   string    `json:"state"`
	At      time.Time `json:"created_at"`
}

// An invalidation is not a replacement read. A fence outlives the corresponding mask.
type windowReadinessFence struct {
	Head     string                  `json:"head,omitempty"`
	Base     string                  `json:"base,omitempty"`
	Review   bool                    `json:"review,omitempty"`
	PolicyAt time.Time               `json:"policy_at,omitzero"`
	Statuses []windowReadinessStatus `json:"statuses,omitempty"`
}

func (f *windowReadinessFence) apply(o *mergewindow.GitHubReadiness) {
	if f.Head != o.Head {
		f.Head, f.Base, f.Review, f.Statuses = o.Head, "", false, nil
	}
	if f.Base != "" {
		if f.Base == o.Base {
			f.Base = ""
		} else {
			o.Conflict, o.MergeChecks = "UNKNOWN", nil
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
	remaining := f.Statuses[:0]
	for _, want := range f.Statuses {
		set := &o.HeadChecks
		if want.SHA != o.Head {
			set = &o.MergeChecks
		}
		if *set == nil || (*set).Commit != want.SHA || !slices.ContainsFunc((*set).Contexts, func(g mergewindow.GitHubCheckEvidence) bool {
			return !want.At.IsZero() && g.Run == 0 && g.Name == want.Context &&
				(g.At.After(want.At) || g.At.Equal(want.At) && strings.EqualFold(g.State, want.State))
		}) {
			remaining = append(remaining, want)
		}
	}
	for _, want := range remaining {
		if want.SHA == o.Head {
			o.HeadChecks = nil
		} else {
			o.MergeChecks = nil
		}
	}
	f.Statuses = remaining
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
	case "status", "policy", "unread":
	default:
		return nil
	}
	if number == 0 && kind != "push" && kind != "policy" && kind != "status" {
		return nil
	}
	rows, err := tx.Query(ctx, `select f.number, f.github_readiness, f.github_readiness_fence, c.settlement
		from pull_request_window_facts f
		left join pull_request_window_checks c on c.repo = f.repo and c.number = f.number and c.head_sha = f.head_sha
		where f.repo = $1 and f.github_readiness is not null and ($2 = 0 or f.number = $2)
		and ($3 = '' or f.github_readiness->>'base_ref' = $3)
		and ($4 = '' or f.github_readiness->>'head' = $4 or f.github_readiness->'merge_checks'->>'commit' = $4)
		and ($5 = '' or f.github_readiness->'rules' is null or f.github_readiness->'rules' = 'null'::jsonb
			or f.github_readiness->'rules'->'required' ? $5)
		order by f.number for update of f`, source.repo, number, branch, sha, contextName)
	if err != nil {
		return err
	}
	type held struct {
		number     int
		o          mergewindow.GitHubReadiness
		f          *windowReadinessFence
		settlement []byte
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (held, error) {
		var h held
		err := row.Scan(&h.number, &h.o, &h.f, &h.settlement)
		return h, err
	})
	if err != nil {
		return err
	}
	for _, h := range found {
		if h.f == nil {
			h.f = &windowReadinessFence{Head: h.o.Head}
		}
		switch kind {
		case "review":
			h.f.Review = h.f.Review || p["action"] == "dismissed" || strings.EqualFold(p["state"], "changes_requested")
			h.o.Review = ""
		case "policy":
			if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&h.f.PolicyAt); err != nil {
				return err
			}
			h.o.Rules = nil
		case "checks":
			if readinessChecksNotBehind(h.o.HeadChecks, h.o.Rules, h.settlement) {
				continue
			}
			h.o.HeadChecks = nil
		case "status":
			s := *source.readinessStatus
			at := slices.IndexFunc(h.f.Statuses, func(h windowReadinessStatus) bool { return h.SHA == s.SHA && h.Context == s.Context })
			if at < 0 {
				h.f.Statuses = append(h.f.Statuses, s)
			} else if !s.At.Before(h.f.Statuses[at].At) {
				h.f.Statuses[at] = s
			}
			if s.SHA == h.o.Head {
				h.o.HeadChecks = nil
			} else {
				h.o.MergeChecks = nil
			}
		case "push":
			h.f.Base = expectedBase
			h.o.Conflict, h.o.MergeChecks = "UNKNOWN", nil
		default:
			h.o.Conflict, h.o.Review, h.o.HeadChecks, h.o.MergeChecks = "UNKNOWN", "", nil, nil
		}
		if _, err := tx.Exec(ctx, `update pull_request_window_facts set github_readiness = $3, github_readiness_fence = $4,
			github_readiness_invalidated_at = case when $5 then github_readiness_invalidated_at else clock_timestamp() end
			where repo = $1 and number = $2`, source.repo, h.number, h.o, h.f, kind == "push"); err != nil {
			return err
		}
	}
	if len(found) == 0 {
		return nil
	}
	_, err = tx.Exec(ctx, `select pg_notify($1, $2), pg_notify($3, $2)`, MergeWindowRefreshChannel, source.repo, mergewindow.MergeWindowChannel)
	return err
}

func fenceGitHubReadiness(ctx context.Context, tx pgx.Tx, repo string, number int, started time.Time, o *mergewindow.GitHubReadiness) (bool, error) {
	var f *windowReadinessFence
	var invalidated *time.Time
	err := tx.QueryRow(ctx, `select github_readiness_fence, github_readiness_invalidated_at
		from pull_request_window_facts where repo = $1 and number = $2 for update`, repo, number).Scan(&f, &invalidated)
	if errors.Is(err, pgx.ErrNoRows) || err != nil {
		return false, err
	}
	if invalidated != nil && !started.After(*invalidated) {
		return false, nil
	}
	if o != nil && f != nil {
		f.apply(o)
		if !f.PolicyAt.IsZero() && o.Rules != nil {
			if !o.Rules.ReadAt.After(f.PolicyAt) {
				o.Rules = nil
			} else {
				f.PolicyAt = time.Time{}
			}
		}
		if _, err := tx.Exec(ctx, `update pull_request_window_facts set github_readiness_fence = $3
			where repo = $1 and number = $2`, repo, number, f); err != nil {
			return false, err
		}
	}
	return true, nil
}
