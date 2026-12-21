package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const windowRepairGitHubReadiness = "github_readiness"

type windowReadinessStatus struct {
	SHA     string    `json:"sha"`
	Context string    `json:"context"`
	State   string    `json:"state"`
	At      time.Time `json:"created_at"`
}

// An invalidation is not a replacement read. Keep the old rules and review outcome as
// fences even after masking them in the observation exposed to the reader.
type windowReadinessFence struct {
	Head     string                            `json:"head,omitempty"`
	Base     string                            `json:"base,omitempty"`
	Review   bool                              `json:"review,omitempty"`
	Rules    *mergewindow.GitHubReadinessRules `json:"rules,omitempty"`
	Statuses []windowReadinessStatus           `json:"statuses,omitempty"`
}

func (f *windowReadinessFence) apply(o *mergewindow.GitHubReadiness) {
	if f.Head != o.Head {
		f.Head, f.Base, f.Review, f.Statuses = o.Head, "", false, nil
	}
	if f.Base != "" {
		if f.Base == o.Base {
			f.Base = ""
		} else {
			o.Conflict = "UNKNOWN"
			o.Review, o.HeadChecks, o.MergeChecks = "", nil, nil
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
	if f.Rules != nil && o.Rules != nil {
		if old := f.Rules; old.Ref == o.Rules.Ref && old.Reviews == o.Rules.Reviews &&
			old.Checks.MergeQueue == o.Rules.Checks.MergeQueue && slices.Equal(old.Required, o.Rules.Required) &&
			maps.EqualFunc(old.Checks.CheckApps, o.Rules.Checks.CheckApps, slices.Equal[[]int64]) {
			o.Rules = nil
		} else {
			// A changed rule observation alone does not prove that the PR's aggregate review
			// decision was recomputed under it. Require it to show a new decision as well.
			f.Rules = nil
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

func windowRawReadinessStatus(repos []string, envelope *contracts.Envelope) (windowSource, bool, error) {
	if !strings.HasSuffix(envelope.Topic, ".repository") || (envelope.GithubEvent != "" && envelope.GithubEvent != "status") {
		return windowSource{}, false, nil
	}
	repo, _, ok := windowSubjectOf(repos, envelope.Topic)
	if !ok {
		return windowSource{}, true, nil
	}
	var payload struct {
		Kind    string `json:"kind"`
		Repo    string `json:"repo"`
		SHA     string `json:"sha"`
		Context string `json:"context"`
		State   string `json:"state"`
		At      string `json:"created_at"`
	}
	if json.Unmarshal([]byte(envelope.Payload), &payload) != nil || payload.Kind != "readiness_status" {
		return windowSource{}, false, nil
	}
	if payload.SHA == "" || payload.Context == "" || payload.State == "" || !strings.EqualFold(payload.Repo, repo) {
		return windowSource{repo: repo}, true, errWindowMalformed
	}
	s := windowReadinessStatus{SHA: payload.SHA, Context: payload.Context, State: payload.State}
	if at := envelopeTime(payload.At); at != nil {
		s.At = *at
	}
	return windowSource{repo: repo, readinessStatus: &s}, true, nil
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
			h.f.Review, h.o.Review = true, ""
		case "policy":
			if h.o.Rules != nil {
				h.f.Rules = h.o.Rules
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
			h.o.Conflict, h.o.Review, h.o.HeadChecks, h.o.MergeChecks = "UNKNOWN", "", nil, nil
		default:
			h.o.Conflict, h.o.Review, h.o.HeadChecks, h.o.MergeChecks = "UNKNOWN", "", nil, nil
		}
		if _, err := tx.Exec(ctx, `update pull_request_window_facts set github_readiness = $3,
			github_readiness_fence = $4, github_readiness_invalidated_at = clock_timestamp()
			where repo = $1 and number = $2`, source.repo, h.number, h.o, h.f); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into merge_window_repairs (repo, number, reason, owed_at)
			values ($1, $2, $3, clock_timestamp()) on conflict (repo, number)
			do update set reason = excluded.reason, owed_at = excluded.owed_at`, source.repo, h.number, windowRepairGitHubReadiness); err != nil {
			return err
		}
	}
	if len(found) == 0 {
		return nil
	}
	_, err = tx.Exec(ctx, `select pg_notify($1, $2), pg_notify($3, $2)`, MergeWindowRefreshChannel, source.repo, mergewindow.MergeWindowChannel)
	return err
}

func fenceGitHubReadiness(ctx context.Context, tx pgx.Tx, repo string, number int, o *mergewindow.GitHubReadiness) (bool, error) {
	var f *windowReadinessFence
	var invalidated *time.Time
	err := tx.QueryRow(ctx, `select github_readiness_fence, github_readiness_invalidated_at
		from pull_request_window_facts where repo = $1 and number = $2 for update`, repo, number).Scan(&f, &invalidated)
	if errors.Is(err, pgx.ErrNoRows) || err != nil {
		return false, err
	}
	if invalidated != nil && !o.ReadAt.After(*invalidated) {
		return false, nil
	}
	if f != nil {
		f.apply(o)
		if _, err := tx.Exec(ctx, `update pull_request_window_facts set github_readiness_fence = $3
			where repo = $1 and number = $2`, repo, number, f); err != nil {
			return false, err
		}
	}
	return true, nil
}
