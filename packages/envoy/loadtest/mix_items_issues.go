package main

import (
	"math/rand/v2"
	"slices"
	"sync/atomic"
)

type mixIssueWrite struct{ counted, own, over bool }

type mixIssueSearch struct {
	pool                                       *mixTargetPool
	caller                                     string
	writerUnproven, personalToken, writerBound bool
}

type mixIssueUse struct {
	own, uses map[string]int64
	replicas  int64
	full      map[mixIssueSearch]int64
}

func (d *mixDrawer) issueUse(e *mixEntry) *mixIssueUse {
	if e.Kind != kindWrite || d.s.pools.dry || d.s.opt.phaseCopies > 0 {
		return nil
	}
	route := d.s.itemRoute(e)
	if use := d.issueUses[route]; use != nil {
		return use
	}
	use := &mixIssueUse{own: map[string]int64{}, uses: map[string]int64{}, replicas: int64(d.s.copy.Multiple), full: map[mixIssueSearch]int64{}}
	key := slices.Index(route.Holes, "key")
	for _, item := range route.Items {
		use.own[item.values[key]] += item.requests
	}
	if d.issueUses == nil {
		d.issueUses = map[*mixItemsRoute]*mixIssueUse{}
	}
	d.issueUses[route] = use
	return use
}

func (u *mixIssueUse) limit(of string) int64 { return u.own[of] * u.replicas }

func (u *mixIssueUse) free(key, of string) bool {
	return (key == of || u.own[key] == 0) && u.uses[key] < u.limit(of)
}

func (u *mixIssueUse) take(key, of string, standIn bool) mixIssueWrite {
	write := mixIssueWrite{counted: true, own: key == of && !standIn, over: !u.free(key, of)}
	u.uses[key]++
	return write
}

func (d *mixDrawer) takeWithin(r *rand.Rand, e *mixEntry, p *mixTargetPool, spec mixTargetSpec, use *mixIssueUse, of string, person bool) (mixTarget, bool, bool) {
	replica, exhausted := d.s.drawReplica(r), p.exhausted
	search := mixIssueSearch{pool: p, caller: spec.caller, writerUnproven: spec.writerUnproven, personalToken: spec.personalToken, writerBound: spec.writerBound}
	src, pooled, free := of, false, use.free(of, of)
	if free || use.full[search] < use.limit(of) {
		for try := 0; !free && try < mixCloseKeyRedraws; try++ {
			src, pooled = d.drawWithoutItems(r, e, spec.hole)
			free = use.free(src, of)
		}
		within := spec
		within.fit = func(t mixTarget) bool { return use.free(t.source, of) && (spec.fit == nil || spec.fit(t)) }
		if t, _, ok := d.take(r, p, within, src, pooled, replica, person, false); ok {
			return t, t.source != of, true
		}
		p.exhausted = exhausted
		if spec.fit == nil {
			use.full[search] = max(use.full[search], use.limit(of))
		}
	}
	return d.take(r, p, spec, of, false, replica, person, false)
}

func (s *mixSetup) issuesWithinSpans() []string {
	return slices.DeleteFunc(sortedKeys(s.pools.visibleIssues), func(key string) bool {
		project, number, err := splitIssueKey(key)
		return err != nil || number > s.spans[project]*s.copy.Multiple
	})
}

func (d *mixDrawer) otherIssue(r *rand.Rand, e *mixEntry, use *mixIssueUse, of string) (vals, srcs map[string]string, issueKey string) {
	s := d.s
	if use.full[mixIssueSearch{}] >= use.limit(of) {
		return nil, nil, ""
	}
	takes := func(key string) (source string, ok bool) {
		source, err := copySourceOf(key, s.spans)
		if err != nil || !s.takesWrite(e, key) || !use.free(source, of) {
			return "", false
		}
		d.issueWrite = use.take(source, of, false)
		return source, true
	}
	for range mixCloseKeyRedraws {
		vals, srcs, _, issueKey = d.correlateMix(r, e)
		if vals == nil {
			h := s.holeOf(e, "key")
			src, _ := h.draw(r)
			issueKey, _ = s.replicaKey(src, r)
			issueKey, _ = s.writeKey(e, h, issueKey, r)
			vals, srcs = map[string]string{"key": issueKey}, map[string]string{"key": src}
		}
		if _, ok := takes(issueKey); ok {
			return vals, srcs, issueKey
		}
	}
	if len(e.routeHoles) > 1 {
		return nil, nil, ""
	}
	for i, start := 0, r.IntN(max(1, len(s.writtenIssues))); i < len(s.writtenIssues); i++ {
		key := s.writtenIssues[(start+i)%len(s.writtenIssues)]
		if source, ok := takes(key); ok {
			return map[string]string{"key": key}, map[string]string{"key": source}, key
		}
	}
	use.full[mixIssueSearch{}] = use.limit(of)
	return nil, nil, ""
}

type mixIssueWriteCounts struct{ writes, own, over atomic.Int64 }

func (c *mixIssueWriteCounts) add(write mixIssueWrite) {
	if !write.counted {
		return
	}
	c.writes.Add(1)
	if write.own {
		c.own.Add(1)
	}
	if write.over {
		c.over.Add(1)
	}
}

type mixIssueWrites struct {
	Writes          int64   `json:"writes"`
	OwnIssueShare   float64 `json:"own_issue_share"`
	OtherIssueShare float64 `json:"other_issue_share"`
	OverLimit       int64   `json:"over_limit"`
}

func (c *mixIssueWriteCounts) record() *mixIssueWrites {
	writes, own := c.writes.Load(), c.own.Load()
	if writes == 0 {
		return nil
	}
	return &mixIssueWrites{Writes: writes, OwnIssueShare: float64(own) / float64(writes),
		OtherIssueShare: float64(writes-own) / float64(writes), OverLimit: c.over.Load()}
}
