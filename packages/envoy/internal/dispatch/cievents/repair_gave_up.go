package cievents

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

const giveUpAfter = 24 * time.Hour

func oweHead(ctx context.Context, pool *store.Pool, repo, sha string) error {
	_, err := pool.Exec(ctx, `select check_states_owe_pull_request(p.repo, p.number) from (
			select h.repo, h.number from pull_request_heads h where lower(h.repo) = lower($1) and h.head_sha = $2
			union
			select h.repo, h.number from pull_request_item_heads i
				join pull_request_heads h on lower(h.repo) = i.repo and h.number = i.number
				where i.left_at is not null and i.repo = lower($1) and i.head_sha = lower($2)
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
	need                     int
	origin, gaveUp, lastRead time.Time
	canHold, headOpen        bool
}

func (s *RepairStep) noteGaveUp(ctx context.Context, search *needSearch, now time.Time) error {
	s.mu.Lock()
	before, beforeWhole := s.given, s.givenWhole
	s.mu.Unlock()
	given, givenWhole, seen := map[HeadRef][]givenUp{}, []givenUp(nil), map[giveUpKey]bool{}
	for ref, all := range before {
		for _, g := range all {
			seen[g.key] = true
		}
		if !search.compared || search.left[ref] {
			given[ref] = all
		}
	}
	for _, g := range beforeWhole {
		seen[g.key] = true
	}
	if !search.wholeRead {
		givenWhole = beforeWhole
	}
	for _, n := range search.rows {
		if n.gaveUp == nil || n.gaveUp.After(now) {
			continue
		}
		o := n.object
		g := givenUp{key: giveUpKey{kind: o.Kind, repo: strings.ToLower(o.Repo), sha: o.HeadSHA, id: o.ID, name: o.Name, attempt: int32(o.Attempt)},
			repo: o.Repo, need: n.need, origin: n.origin, gaveUp: *n.gaveUp, lastRead: *n.lastRead, canHold: n.canHold, headOpen: n.headOpen}
		if ref := (HeadRef{Repo: g.key.repo, SHA: g.key.sha}); isReadWhole(n.need) {
			givenWhole = append(givenWhole, g)
		} else {
			given[ref] = append(given[ref], g)
		}
	}
	first := map[giveUpKey]givenUp{}
	for _, g := range slices.Concat(slices.Concat(slices.Collect(maps.Values(given))...), givenWhole) {
		if held, ok := first[g.key]; !ok || g.gaveUp.Before(held.gaveUp) {
			first[g.key] = g
		}
	}
	counts := map[[2]bool]int64{}
	var fresh []givenUp
	for _, g := range first {
		counts[[2]bool{g.canHold, g.headOpen}]++
		if !seen[g.key] && now.Sub(latest(g.gaveUp, g.lastRead)) < giveUpAfter {
			fresh = append(fresh, g)
		}
	}
	slices.SortFunc(fresh, func(a, b givenUp) int {
		return cmp.Or(a.gaveUp.Compare(b.gaveUp), strings.Compare(fmt.Sprint(a.key), fmt.Sprint(b.key)))
	})
	s.setGaveUp(counts)
	var heads []HeadRef
	for _, g := range fresh {
		if h := (HeadRef{Repo: g.key.repo, SHA: g.key.sha}); !slices.Contains(heads, h) {
			heads = append(heads, h)
		}
	}
	for _, h := range heads {
		if err := oweHead(ctx, s.Pool, h.Repo, h.SHA); err != nil {
			return err
		}
	}
	for _, g := range fresh {
		s.log().Warn("dispatch ci repair: gave up", "kind", g.key.kind, "repo", g.repo, "head_sha", g.key.sha,
			"object_id", g.key.id, "object_name", g.key.name, "attempt", g.key.attempt, "need", g.need, "origin", g.origin,
			"gave_up_at", g.gaveUp, "can_hold", g.canHold, "head_open", g.headOpen)
	}
	s.mu.Lock()
	s.given, s.givenWhole = given, givenWhole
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
