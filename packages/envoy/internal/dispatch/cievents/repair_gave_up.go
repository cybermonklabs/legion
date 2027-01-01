package cievents

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

const giveUpAfter = 24 * time.Hour

func oweHead(ctx context.Context, pool *store.Pool, repo, sha string) error {
	_, err := pool.Exec(ctx, `select check_states_owe_pull_request(p.repo, p.number) from (
			select h.repo, h.number from pull_request_heads h where lower(h.repo) = lower($1) and h.head_sha = $2
			union
			select f.repo, f.number from pull_request_former_heads f where lower(f.repo) = lower($1) and f.head_sha = $2
		) p`, repo, sha)
	if err != nil {
		return fmt.Errorf("cievents: owe the check states at %s %s: %w", repo, sha, err)
	}
	return nil
}

type giveUpKey struct {
	kind, repo, sha, name string
	id                    int64
	attempt               int32
}

type givenUp struct {
	key                      giveUpKey
	repo                     string
	need                     int32
	origin, gaveUp, lastRead time.Time
	canHold, headOpen        bool
}

func givenUpObjects(ctx context.Context, q store.Queryer, now time.Time) ([]givenUp, error) {
	return collect(ctx, q, `select distinct on (n.kind, lower(n.repo), n.head_sha, n.object_id, n.object_name, n.attempt)
			n.kind, n.repo, n.head_sha, n.object_id, n.object_name, n.attempt, n.need, n.origin, n.gave_up_at,
			coalesce(n.read_at, n.gave_up_at), n.can_hold,
			exists (select 1 from pull_request_heads h
				where lower(h.repo) = lower(n.repo) and h.head_sha = n.head_sha and h.state = 'open')
		from ci_repair_needs n
		where n.gave_up_at <= $1
		order by n.kind, lower(n.repo), n.head_sha, n.object_id, n.object_name, n.attempt, n.gave_up_at`, func(g *givenUp) []any {
		return []any{&g.key.kind, &g.repo, &g.key.sha, &g.key.id, &g.key.name, &g.key.attempt, &g.need, &g.origin,
			&g.gaveUp, &g.lastRead, &g.canHold, &g.headOpen}
	}, now)
}

func (s *RepairStep) noteGaveUp(ctx context.Context, now time.Time) error {
	var all []givenUp
	if err := s.underNeedsLimit(ctx, readOfGaveUp, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) (err error) {
		all, err = givenUpObjects(ctx, tx, now)
		return err
	}); err != nil {
		return err
	}
	s.mu.Lock()
	seen, primed := s.seen, s.primed
	s.mu.Unlock()
	counts := map[[2]bool]int64{}
	current := map[giveUpKey]bool{}
	var fresh []givenUp
	for _, g := range all {
		g.key.repo = strings.ToLower(g.repo)
		counts[[2]bool{g.canHold, g.headOpen}]++
		current[g.key] = true
		isNew := !seen[g.key]
		if !primed {
			isNew = now.Sub(latest(g.gaveUp, g.lastRead)) < giveUpAfter
		}
		if isNew {
			fresh = append(fresh, g)
		}
	}
	s.setGaveUp(counts)
	type head struct{ repo, sha string }
	var heads []head
	for _, g := range fresh {
		if h := (head{g.key.repo, g.key.sha}); !slices.Contains(heads, h) {
			heads = append(heads, h)
		}
	}
	for _, h := range heads {
		if err := oweHead(ctx, s.Pool, h.repo, h.sha); err != nil {
			return err
		}
	}
	for _, g := range fresh {
		s.log().Warn("dispatch ci repair: gave up", "kind", g.key.kind, "repo", g.repo, "head_sha", g.key.sha,
			"object_id", g.key.id, "object_name", g.key.name, "attempt", g.key.attempt, "need", g.need, "origin", g.origin,
			"gave_up_at", g.gaveUp, "can_hold", g.canHold, "head_open", g.headOpen)
	}
	s.mu.Lock()
	s.seen, s.primed = current, true
	s.mu.Unlock()
	return nil
}

func (s *RepairStep) setGaveUp(counts map[[2]bool]int64) {
	samples := make([]metrics.GaugeSample, 0, 4)
	for _, canHold := range []bool{false, true} {
		for _, headOpen := range []bool{false, true} {
			samples = append(samples, metrics.GaugeSample{
				Labels: [][2]string{{"can_hold", strconv.FormatBool(canHold)}, {"head_open", strconv.FormatBool(headOpen)}},
				Value:  counts[[2]bool{canHold, headOpen}],
			})
		}
	}
	s.mu.Lock()
	s.gaveUp = samples
	s.mu.Unlock()
}

func (s *RepairStep) registerGaveUp(registry *metrics.Registry) {
	registry.NewGaugeSetFunc("envoy_dispatch_ci_repair_gave_up_objects",
		"CI objects whose repair gave up 24 hours after the event that made them owed, by whether they can hold "+
			"the listener's settlement and whether their head is an open pull request's",
		func() []metrics.GaugeSample {
			s.mu.Lock()
			defer s.mu.Unlock()
			return slices.Clone(s.gaveUp)
		})
}
