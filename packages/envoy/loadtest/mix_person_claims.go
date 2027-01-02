package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"

	"github.com/jackc/pgx/v5"
)

const (
	mixClaimRoute   = "POST /api/v1/issues/{key}/claim"
	mixReleaseRoute = "DELETE /api/v1/issues/{key}/claim"

	mixPersonClaimSources    = 8
	mixPersonClaimCandidates = 400
	mixPersonClaimsInProject = 2
)

var mixUnclaimedIssues = `select i.key, '', '', '' from public.issues i where i.closed_at is null and i.claimed_by is null and ` + mixSharedTokenIssue

type mixPersonClaims struct {
	Issues   int `json:"issues"`
	Projects int `json:"projects"`
}

func (s *mixSetup) choosePersonClaims(ctx context.Context, conn *pgx.Conn, p *mixPools) ([]mixTarget, error) {
	at := slices.IndexFunc(s.entries, func(e *mixEntry) bool {
		mount := e.Method + " " + e.Route
		return (mount == mixReleaseRoute || mount == mixClaimRoute) && refusedShare(e.source) > 0
	})
	if at < 0 {
		return nil, nil
	}
	e := s.entries[at]
	form := mixReplicaFormOf(s, p, e, mixTargetSpecs[e.Method+" "+e.Route])
	held, err := readMixTargets(ctx, conn, mixPersonsClaims, "", nil, nil, 1, form)
	if err != nil || len(held) > 0 {
		return nil, err
	}
	free, err := readMixTargets(ctx, conn, mixUnclaimedIssues, "", nil, nil, mixPersonClaimCandidates, form)
	if err != nil {
		return nil, err
	}
	var sources []string
	in := map[string]int{}
	for _, limit := range []int{mixPersonClaimsInProject, mixPersonClaimSources} {
		for _, t := range free {
			project, _, err := splitIssueKey(t.source)
			if err != nil || len(sources) == mixPersonClaimSources || in[project] >= limit || slices.Contains(sources, t.source) {
				continue
			}
			sources = append(sources, t.source)
			in[project]++
		}
	}
	return slices.DeleteFunc(free, func(t mixTarget) bool { return !slices.Contains(sources, t.source) }), nil
}

func (p *mixPools) countPersonClaims(claims []mixTarget) {
	if len(claims) == 0 {
		return
	}
	projects := map[string]bool{}
	for _, t := range claims {
		project, _, _ := splitIssueKey(t.id)
		projects[project] = true
	}
	p.personClaims = &mixPersonClaims{Issues: len(claims), Projects: len(projects)}
}

func (p *mixPools) assumePersonClaims(claims []mixTarget) {
	p.countPersonClaims(claims)
	for _, mount := range []string{mixClaimRoute, mixReleaseRoute} {
		pool := p.targets[mount]
		if pool == nil {
			continue
		}
		pool.mu.Lock()
		for _, t := range claims {
			if mount == mixClaimRoute {
				pool.hold(t)
				pool.spend(t)
			}
			if pool.refused == nil {
				pool.refused = newMixTargetPool(pool.perReplica, nil)
			}
			t.refused = true
			pool.refused.hold(t)
		}
		pool.mu.Unlock()
	}
}

func (st *step) preparePersonClaims(ctx context.Context, a *api) error {
	s := st.cfg.mixReplay
	conn, err := pgx.Connect(ctx, st.cfg.ep.pg)
	if err != nil {
		return fmt.Errorf("mix claims by a person: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	claims, err := s.choosePersonClaims(ctx, conn, &s.pools)
	if err != nil {
		return fmt.Errorf("mix claims by a person: %w", err)
	}
	if len(claims) == 0 {
		return nil
	}
	people, err := loadMixPeople(ctx, conn, s.opt.rngSeed)
	if err != nil {
		return fmt.Errorf("mix claims by a person: %w", err)
	}
	for _, t := range claims {
		if err := claimAsPerson(ctx, a, s.opt.served, t.id, people); err != nil {
			return fmt.Errorf("mix claims by a person: %w", err)
		}
	}
	s.pools.countPersonClaims(claims)
	st.lg.Printf("mix: claimed %d open issues of %d projects as a person, for the day's refused claims and releases", s.pools.personClaims.Issues, s.pools.personClaims.Projects)
	return nil
}

func claimAsPerson(ctx context.Context, a *api, served routeSet, key string, people []string) error {
	last := "the copy holds no person with an inbox"
	for _, person := range people {
		res := served.call(ctx, a, mixClaimRoute, "/api/v1/issues/"+url.PathEscape(key)+"/claim", who{person: person}, map[string]any{}, sendOptions{})
		switch {
		case res.err != nil:
			return fmt.Errorf("the claim of %s: %w", key, res.err)
		case res.status == http.StatusOK:
			return nil
		case res.status != http.StatusForbidden && res.status != http.StatusNotFound:
			return fmt.Errorf("the claim of %s answered %d %s", key, res.status, res.code)
		}
		last = fmt.Sprintf("the last of %d people was answered %d %s", len(people), res.status, res.code)
	}
	return fmt.Errorf("nobody can claim %s: %s", key, last)
}
