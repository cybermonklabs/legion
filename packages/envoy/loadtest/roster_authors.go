package main

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const mixBrokerSession = "ses_loadgen_replay"

var rosterRegistrable = regexp.MustCompile(`^[-_=a-zA-Z0-9]+$`)

type rosterAuthorPool struct {
	Route     string  `json:"route"`
	PerSecond float64 `json:"per_second"`
	Before    int     `json:"before"`
	After     int     `json:"after"`
}

type rosterAuthorPlan struct {
	RegisteredIDs            []string           `json:"registered_ids,omitempty"`
	RequiredAuthorSessions   int                `json:"required_author_sessions"`
	RegisteredAuthorSessions int                `json:"registered_author_sessions"`
	AuthorWriteShare         float64            `json:"author_write_share"`
	AuthorPools              []rosterAuthorPool `json:"author_pools,omitempty"`
}

func (e *mixEntry) authoredPerSecond() float64 {
	mount := e.Method + " " + e.Route
	if !mixTargetSpecs[mount].authored {
		return 0
	}
	if writtenByItsAuthor(mount) {
		return e.rates[accesslog.KindSession]
	}
	return e.rates[accesslog.KindSession] * (1 - e.sessionCredentials()[accesslog.KindBrokerToken])
}

func (s *mixSetup) sendsAsBrokerSession() bool {
	return slices.ContainsFunc(s.entries, func(e *mixEntry) bool {
		bySession := e.rates[accesslog.KindSession] > 0 && e.sessionCredentials()[accesslog.KindBrokerToken] > 0
		return e.rates[accesslog.KindBrokerToken] > 0 || (bySession && !mixDaemonWrites[e.Method+" "+e.Route])
	})
}

func (s *mixSetup) ofRegisteredAuthors(rows []mixTarget) []mixTarget {
	if len(s.opt.rosterIDs) == 0 {
		return rows
	}
	registered := make(map[string]bool, s.registered)
	for _, id := range s.registeredIDs(s.opt.rosterIDs) {
		registered[id] = true
	}
	return slices.DeleteFunc(rows, func(t mixTarget) bool { return t.session != "" && !registered[t.session] })
}

func (p *mixTargetPool) itemsByAuthor() map[string]int {
	p.mu.Lock()
	defer p.mu.Unlock()
	items := map[string]int{}
	for _, t := range p.held {
		if t.session != "" {
			items[t.session]++
		}
	}
	return items
}

func planRosterAuthors(s *mixSetup, pools map[string]*mixTargetPool) (rosterAuthorPlan, error) {
	var plan rosterAuthorPlan
	var writes, authored float64
	planned := map[string]float64{}
	itemsOf := make([]map[string]int, 0, len(pools))
	for _, e := range s.entries {
		if e.Kind == kindWrite {
			writes += e.total
		}
		rate := e.authoredPerSecond()
		pool := pools[e.Method+" "+e.Route]
		if rate <= 0 || pool == nil {
			continue
		}
		authored += rate
		items, held := pool.itemsByAuthor(), 0
		for _, n := range items {
			held += n
		}
		for id, n := range items {
			planned[id] += rate * float64(n) / float64(held)
		}
		itemsOf = append(itemsOf, items)
		plan.AuthorPools = append(plan.AuthorPools, rosterAuthorPool{Route: e.Name, PerSecond: rate, Before: held})
	}
	if writes > 0 {
		plan.AuthorWriteShare = authored / writes
	}
	plan.RequiredAuthorSessions = len(planned)
	authors := sortedKeys(planned)
	slices.SortStableFunc(authors, func(a, b string) int { return cmp.Compare(planned[b], planned[a]) })
	if s.sendsAsBrokerSession() {
		authors = slices.Insert(authors, 0, mixBrokerSession)
	}
	registered := make(map[string]bool, s.registered)
	register := func(id string) {
		if len(plan.RegisteredIDs) < s.registered && !registered[id] {
			registered[id] = true
			plan.RegisteredIDs = append(plan.RegisteredIDs, id)
		}
	}
	for _, id := range authors {
		if rosterRegistrable.MatchString(id) {
			register(id)
		}
	}
	for id := range planned {
		if registered[id] {
			plan.RegisteredAuthorSessions++
		}
	}
	for i := range plan.AuthorPools {
		p := &plan.AuthorPools[i]
		for id, n := range itemsOf[i] {
			if registered[id] {
				p.After += n
			}
		}
		if p.Before > 0 && p.After == 0 {
			return plan, fmt.Errorf("%s changes items that sessions wrote, and none of its %d items is of one of the %d sessions to register: give a larger -registered-session-multiple", p.Route, p.Before, s.registered)
		}
	}
	for i := 0; len(plan.RegisteredIDs) < s.registered; i++ {
		register(sessionID(i))
	}
	return plan, nil
}

func loadRosterAuthors(ctx context.Context, conn *pgx.Conn, s *mixSetup) (rosterAuthorPlan, error) {
	pools := map[string]*mixTargetPool{}
	for _, e := range s.entries {
		mount := e.Method + " " + e.Route
		if e.authoredPerSecond() <= 0 || pools[mount] != nil {
			continue
		}
		pool, err := loadMixTargetPool(ctx, conn, &s.pools, s, e, mixTargetSpecs[mount], s.targetSources())
		if err != nil {
			return rosterAuthorPlan{}, fmt.Errorf("read the authors of the items that %s changes: %w", mount, err)
		}
		if pool != nil {
			pools[mount] = pool
		}
	}
	return planRosterAuthors(s, pools)
}
