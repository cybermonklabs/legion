package main

import (
	"cmp"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
)

type mixHoleDraw struct {
	hole     string
	resolver string
	table    mixIDTable
	held     string
	top      []string
	cum      []float64
	rest     []string
	// poolRest marks a hole whose rest is the tail of a route's pool of the copy (planHoles).
	poolRest bool
}

// draw takes a top key at its recorded weight, or the rest of the spread: an item of its rest,
// pooled. Where the hole holds no rest, a pool's hole draws none (""), for the caller to take an
// item of its pool, and any other hole its last top key, since an empty value names no item.
func (h *mixHoleDraw) draw(r *rand.Rand) (value string, pooled bool) {
	u := r.Float64()
	for i, c := range h.cum {
		if u < c {
			return h.top[i], false
		}
	}
	if len(h.rest) > 0 {
		return h.rest[r.IntN(len(h.rest))], true
	}
	if h.poolRest || len(h.top) == 0 {
		return "", h.poolRest
	}
	return h.top[len(h.top)-1], false
}

func (s *mixSetup) planHoles() {
	for _, r := range s.doc.Routes {
		if r.Method == "GET" && r.Route == "/api/v1/issues/{key}" {
			for _, k := range r.Keys {
				if k.Hole == "key" {
					s.issueRead = s.newHoleDraw(r.Route, k)
				}
			}
		}
	}
	for _, e := range s.entries {
		e.routeHoles = routeHoles(e.Route)
		e.segments = strings.Split(strings.TrimPrefix(e.Route, "/"), "/")
		e.searchKeys = sortedKeys(e.source.SearchShapes)
		e.correlation = entryCorrelationOf(e.Method, e.Route)
		for _, hole := range e.routeHoles {
			h := s.newHoleDraw(e.Route, holeSpread(e.source.Keys, hole))
			if pool := s.pools.targets[e.Method+" "+e.Route]; pool != nil && hole == correlatedPoolHole(e) {
				h.rest, h.poolRest = pool.sources.tail, true
			}
			s.holes[e.Name] = append(s.holes[e.Name], h)
		}
	}
}

// correlatedPoolHole is the hole whose items a route's pool of the copy holds (s.pools.targets),
// so the pool's tail is the rest of that hole's spread.
func correlatedPoolHole(e *mixEntry) string {
	switch e.correlation {
	case correlateTarget:
		return mixTargetSpecs[e.Method+" "+e.Route].hole
	case correlateVersion:
		return "id"
	}
	return ""
}

func holeSpread(keys []mixKeySpread, hole string) mixKeySpread {
	spread := mixKeySpread{Hole: hole}
	for _, k := range keys {
		if k.Hole == hole {
			spread = k
		}
	}
	return spread
}

func (s *mixSetup) newHoleDraw(route string, spread mixKeySpread) *mixHoleDraw {
	h := &mixHoleDraw{hole: spread.Hole}
	h.resolver, h.table = holeResolver(route, spread.Hole)
	if h.resolver == resolveUUID {
		h.held, _ = h.table.held()
	}
	acc := 0.0
	for _, k := range spread.Top {
		acc += k.Weight
		h.top = append(h.top, k.Key)
		h.cum = append(h.cum, acc)
	}
	restN := spreadRest(spread)
	if restN == 0 {
		return h
	}
	switch h.resolver {
	case resolveIssue:
		h.rest = s.restKeys(restN, h.top)
	case resolveProject:
		for _, p := range s.projects {
			if !slices.Contains(h.top, p) && len(h.rest) < restN {
				h.rest = append(h.rest, p)
			}
		}
	case resolveUUID:
		pool := s.pools.ids[h.table.pool()]
		for _, id := range pool {
			if len(h.rest) == restN {
				break
			}
			if !slices.Contains(h.top, id) {
				h.rest = append(h.rest, id)
			}
		}
	case resolveNumber:
		for n := 1; len(h.rest) < restN; n++ {
			if v := strconv.Itoa(n); !slices.Contains(h.top, v) {
				h.rest = append(h.rest, v)
			}
		}
	}
	return h
}

func spreadRest(spread mixKeySpread) int {
	if n := spread.Distinct - len(spread.Top); n > 0 && spread.RestWeight > 0 {
		return n
	}
	return 0
}

func (s *mixSetup) restKeys(n int, top []string) []string {
	total := 0
	if len(s.spanCum) > 0 {
		total = s.spanCum[len(s.spanCum)-1]
	}
	n = min(n, total-len(top))
	if n <= 0 {
		return nil
	}
	r := rand.New(rand.NewPCG(s.opt.rngSeed, 0x6d6978))
	seen := map[string]bool{}
	for _, k := range top {
		seen[k] = true
	}
	var out []string
	for tries := 0; len(out) < n && tries < 20*n+1000; tries++ {
		key := s.sourceKey(r)
		if !seen[key] {
			seen[key] = true
			out = append(out, key)
		}
	}
	return out
}

func (s *mixSetup) sourceKey(r *rand.Rand) string {
	p := s.project(r)
	return p + "-" + strconv.Itoa(1+r.IntN(s.spans[p]))
}

func (s *mixSetup) project(r *rand.Rand) string {
	if len(s.projects) == 0 {
		return ""
	}
	x := r.IntN(s.spanCum[len(s.spanCum)-1])
	i, _ := slices.BinarySearch(s.spanCum, x+1)
	return s.projects[min(i, len(s.projects)-1)]
}

func (s *mixSetup) replicaKey(source string, r *rand.Rand) (key string, remapped bool) {
	key, _, remapped = s.replicaKeyOf(source, r)
	return key, remapped
}

func (s *mixSetup) replicaKeyOf(source string, r *rand.Rand) (key string, replica int, remapped bool) {
	project, num, err := splitIssueKey(source)
	span := s.spans[project]
	if err != nil || span == 0 || num > span {
		remapped = true
		if span == 0 {
			project = s.project(r)
			span = s.spans[project]
		}
		if span == 0 {
			return source, 0, true
		}
		num = s.remapIssueNumber(span, r)
	}
	replica = s.drawReplica(r)
	return project + "-" + strconv.Itoa(num+replica*span), replica, remapped
}

func (s *mixSetup) drawReplica(r *rand.Rand) int {
	replica := r.IntN(s.copy.Multiple)
	if s.pin > 0 {
		return s.pin - 1
	}
	return replica
}

func copyReplicaID(id string, replica int) string {
	if replica == 0 {
		return id
	}
	sum := md5.Sum([]byte(id + ":" + strconv.Itoa(replica)))
	h := hex.EncodeToString(sum[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func (s *mixSetup) remapIssueNumber(span int, r *rand.Rand) int {
	if span <= 1 || s.copy.Census.Sizes.Copy.IssueBytes.Max <= 0 {
		return 1 + r.IntN(span)
	}
	rank := sizeWeightedRank(s.copy.Census.Sizes.Copy.IssueBytes, r.Float64())
	return 1 + min(int(rank*float64(span)), span-1)
}

func sizeWeightedRank(d copyDistribution, u float64) float64 {
	pts := []struct{ q, v float64 }{{0, 0}, {0.5, d.P50}, {0.9, d.P90}, {0.95, d.P95}, {0.99, d.P99}, {1, d.Max}}
	areas := make([]float64, len(pts)-1)
	var total float64
	for i := 1; i < len(pts); i++ {
		areas[i-1] = (pts[i].q - pts[i-1].q) * (pts[i-1].v + pts[i].v) / 2
		total += areas[i-1]
	}
	if total <= 0 {
		return u
	}
	target := u * total
	for i := 1; i < len(pts); i++ {
		if target <= areas[i-1] || i == len(pts)-1 {
			frac := 0.0
			if areas[i-1] > 0 {
				frac = min(target/areas[i-1], 1)
			}
			return pts[i-1].q + frac*(pts[i].q-pts[i-1].q)
		}
		target -= areas[i-1]
	}
	return u
}

func (d *mixDrawer) correlate(r *rand.Rand, e *mixEntry) (vals, srcs map[string]string, remapped int, issueKey string) {
	s := d.s
	switch e.correlation {
	case correlateRepo:
		o, p := s.drawRepo(r)
		return map[string]string{"owner": o, "repo": p}, map[string]string{"owner": o, "repo": p}, 0, ""
	case correlateBlock:
		id, blk := s.drawBlock(r)
		return map[string]string{"id": id, "block_id": blk}, map[string]string{"id": id, "block_id": blk}, 0, ""
	case correlateDoc:
		return d.correlateDoc(r, e, slices.Contains(e.routeHoles, "number"))
	case correlatePhase:
		return d.correlatePhase(r, e)
	case correlateVersion:
		return d.correlateVersion(r, e)
	case correlateHandoffs:
		return d.correlateHandoffs(r, e)
	case correlateChange:
		id, from, to := s.drawChange(r)
		return map[string]string{"id": id, string(drawFromVersion): from, string(drawToVersion): to}, map[string]string{"id": id}, 0, ""
	case correlateOwned:
		return d.correlateOwned(r, e)
	}
	return nil, nil, 0, ""
}

func (d *mixDrawer) correlateOwned(r *rand.Rand, e *mixEntry) (map[string]string, map[string]string, int, string) {
	s := d.s
	var h *mixHoleDraw
	for _, hole := range s.holes[e.Name] {
		if hole.hole == "id" {
			h = hole
		}
	}
	id, _ := h.draw(r)
	pool := h.table.pool()
	issue, held := s.pools.owned[pool][id]
	remapped := 0
	switch {
	case s.pools.dry:
		issue, held = s.sourceKey(r), true
	case !held && len(s.pools.ids[pool]) > 0:
		id = s.pools.ids[pool][r.IntN(len(s.pools.ids[pool]))]
		issue, held = s.pools.owned[pool][id]
		remapped++
	}
	project, number, err := splitIssueKey(issue)
	if !held || err != nil || number > s.spans[project] {
		return nil, nil, 0, ""
	}
	replica := 0
	if h.held == mixIDReplicated {
		replica = s.drawReplica(r)
	}
	key := project + "-" + strconv.Itoa(number+replica*s.spans[project])
	return map[string]string{"key": key, "id": copyReplicaID(id, replica)}, map[string]string{"key": issue, "id": id}, remapped, key
}

const mixHandoffIDsMax = 20

func (d *mixDrawer) correlateHandoffs(r *rand.Rand, e *mixEntry) (map[string]string, map[string]string, int, string) {
	s := d.s
	src := ""
	if h := s.keyHole(e); h != nil {
		src, _ = h.draw(r)
	}
	if s.pools.dry {
		source := cmp.Or(src, s.sourceKey(r))
		key, replica, _ := s.replicaKeyOf(source, r)
		id := copyReplicaID(fmt.Sprintf("00000000-0000-4000-c000-%012d", 1+r.IntN(1000)), replica)
		return map[string]string{"key": key, string(drawHandoffIDs): id}, map[string]string{"key": source}, 0, key
	}
	remapped := 0
	ids := s.pools.handoffs[src]
	if len(ids) == 0 {
		if len(s.pools.handoffIssues) > 0 {
			src = s.pools.handoffIssues[r.IntN(len(s.pools.handoffIssues))]
			ids = s.pools.handoffs[src]
		}
		remapped++
	}
	if len(ids) == 0 {
		return nil, nil, 0, ""
	}
	key, replica, _ := s.replicaKeyOf(src, r)
	named := make([]string, 0, min(len(ids), mixHandoffIDsMax))
	for _, id := range ids[:min(len(ids), mixHandoffIDsMax)] {
		named = append(named, copyReplicaID(id, replica))
	}
	return map[string]string{"key": key, string(drawHandoffIDs): strings.Join(named, ",")}, map[string]string{"key": src}, remapped, key
}

func (s *mixSetup) drawChange(r *rand.Rand) (id, from, to string) {
	if !s.pools.dry && len(s.pools.changePairs) > 0 {
		p := s.pools.changePairs[r.IntN(len(s.pools.changePairs))]
		if n, err := strconv.Atoi(p[1]); err == nil && n >= 2 {
			return p[0], strconv.Itoa(n - 1), p[1]
		}
	}
	return fmt.Sprintf("00000000-0000-4000-8002-%012d", 1+r.IntN(1000)), "1", "2"
}

func (s *mixSetup) deployRepo(r *rand.Rand) string {
	if !s.pools.dry && len(s.pools.deployRepos) > 0 {
		return s.pools.deployRepos[r.IntN(len(s.pools.deployRepos))]
	}
	owner, repo := s.drawRepo(r)
	return owner + "/" + repo
}

func (s *mixSetup) keyHole(e *mixEntry) *mixHoleDraw {
	for _, h := range s.holes[e.Name] {
		if h.hole == "key" {
			return h
		}
	}
	return nil
}

func (d *mixDrawer) correlateDoc(r *rand.Rand, e *mixEntry, withNumber bool) (map[string]string, map[string]string, int, string) {
	s := d.s
	res, _ := holeResolver(e.Route, "key")
	project := res == resolveProject
	src := ""
	if h := s.keyHole(e); h != nil {
		src, _ = h.draw(r)
	}
	if s.pools.dry {
		key := src
		var source string
		if project {
			if key == "" || s.spans[key] == 0 {
				key = s.project(r)
			}
			source = key
		} else {
			source = cmp.Or(src, s.sourceKey(r))
			key, _ = s.replicaKey(source, r)
		}
		slug := "slug-" + strconv.Itoa(1+r.IntN(50))
		vals := map[string]string{"key": key, "slug": slug}
		srcs := map[string]string{"key": source, "slug": slug}
		if withNumber {
			vals["number"], srcs["number"] = "1", "1"
		}
		return vals, srcs, 0, key
	}
	remapped := 0
	docs := s.pools.docs[src]
	if len(docs) == 0 {
		pool := s.pools.docIssues
		if project {
			pool = s.pools.docProjects
		}
		if len(pool) > 0 {
			src = pool[r.IntN(len(pool))]
			docs = s.pools.docs[src]
		}
		remapped++
	}
	if len(docs) == 0 {
		return nil, nil, 0, ""
	}
	doc := docs[r.IntN(len(docs))]
	key := src
	if project {
		if s.spans[src] == 0 {
			key = s.project(r)
			remapped++
		}
	} else {
		key, _ = s.replicaKey(src, r)
	}
	vals := map[string]string{"key": key, "slug": doc.slug}
	srcs := map[string]string{"key": src, "slug": doc.slug}
	if withNumber {
		num := "1"
		if len(doc.versions) > 0 {
			num = doc.versions[r.IntN(len(doc.versions))]
		}
		vals["number"], srcs["number"] = num, num
	}
	return vals, srcs, remapped, key
}

func (d *mixDrawer) correlatePhase(r *rand.Rand, e *mixEntry) (map[string]string, map[string]string, int, string) {
	s := d.s
	src := ""
	if h := s.keyHole(e); h != nil {
		src, _ = h.draw(r)
	}
	if s.pools.dry {
		source := cmp.Or(src, s.sourceKey(r))
		key, _ := s.replicaKey(source, r)
		phase := "phase-" + strconv.Itoa(1+r.IntN(4))
		return map[string]string{"key": key, "phase": phase}, map[string]string{"key": source, "phase": phase}, 0, key
	}
	remapped := 0
	phases := s.pools.phases[src]
	if len(phases) == 0 {
		if len(s.pools.phaseIssues) > 0 {
			src = s.pools.phaseIssues[r.IntN(len(s.pools.phaseIssues))]
			phases = s.pools.phases[src]
		}
		remapped++
	}
	if len(phases) == 0 {
		return nil, nil, 0, ""
	}
	key, _ := s.replicaKey(src, r)
	if open, moved := s.openKey(e, key, r); moved {
		key = open
		remapped++
	}
	phase := phases[r.IntN(len(phases))]
	return map[string]string{"key": key, "phase": phase}, map[string]string{"key": src, "phase": phase}, remapped, key
}

// mixOpenIssueWrites are the writes of an issue the replay draws the key of, of those a closed
// issue refuses 409 ISSUE_CLOSED: an ask, an upload and a handoff (api's refusedWhenClosed) and a
// title change, which a closed issue's allow-list leaves out (fieldsOnClosedIssue). The writes
// a target pool draws hold open issues of their own (mixTargetSpecs).
var mixOpenIssueWrites = map[string]bool{
	"POST /api/v1/issues/{key}/asks":             true,
	"POST /api/v1/issues/{key}/artifacts":        true,
	"POST /api/v1/issues/{key}/handoffs/{phase}": true,
	"PATCH /api/v1/issues/{key}":                 true,
}

// openKey is key itself, or for a write a closed issue refuses, where key names no open issue of
// the copy, an open issue of its project of the same replica in its place: the day's write landed
// on an issue open then.
func (s *mixSetup) openKey(e *mixEntry, key string, r *rand.Rand) (string, bool) {
	if !mixOpenIssueWrites[e.Method+" "+e.Route] || s.pools.openIssues == nil || s.pools.openIssues[key] {
		return key, false
	}
	project, number, err := splitIssueKey(key)
	span := s.spans[project]
	sources := s.pools.openSources[project]
	if err != nil || span == 0 || len(sources) == 0 {
		return key, false
	}
	replica := (number - 1) / span
	start := r.IntN(len(sources))
	for i := range sources {
		source := sources[(start+i)%len(sources)]
		_, n, _ := splitIssueKey(source)
		if open := project + "-" + strconv.Itoa(n+replica*span); s.pools.openIssues[open] {
			return open, true
		}
	}
	return key, false
}

func (s *mixSetup) drawRepo(r *rand.Rand) (owner, repo string) {
	if !s.pools.dry && len(s.pools.repos) > 0 {
		p := s.pools.repos[r.IntN(len(s.pools.repos))]
		return p[0], p[1]
	}
	return "owner-" + strconv.Itoa(1+r.IntN(4)), "repo-" + strconv.Itoa(1+r.IntN(20))
}

func (s *mixSetup) drawBlock(r *rand.Rand) (id, block string) {
	if !s.pools.dry && len(s.pools.blockPairs) > 0 {
		p := s.pools.blockPairs[r.IntN(len(s.pools.blockPairs))]
		return p[0], p[1]
	}
	return fmt.Sprintf("00000000-0000-4000-8001-%012d", 1+r.IntN(1000)), fmt.Sprintf("b%d", 1+r.IntN(50))
}

const mixVersionsHeld = `select v.artifact_id::text, '', '', string_agg(v.number::text, ',' order by v.number)
	from public.artifact_versions v group by v.artifact_id`

// correlateVersion reads a version of a document the copy holds, the document taken by the day's
// spread of the route's documents (a pool of the copy's documents, as a write's target is) and
// the version evenly among the document's.
func (d *mixDrawer) correlateVersion(r *rand.Rand, e *mixEntry) (map[string]string, map[string]string, int, string) {
	s := d.s
	pool := s.pools.targets[e.Method+" "+e.Route]
	if s.pools.dry || pool == nil {
		id, num := fmt.Sprintf("00000000-0000-4000-8001-%012d", 1+r.IntN(1000)), strconv.Itoa(1+r.IntN(5))
		return map[string]string{"id": id, "number": num}, map[string]string{"id": id, "number": num}, 0, ""
	}
	src, pooled := "", true
	for _, h := range s.holes[e.Name] {
		if h.hole == "id" {
			src, pooled = h.draw(r)
		}
	}
	pool.mu.Lock()
	t, remapped, _ := pool.take(r, mixTargetSpec{}, src, pooled, s.drawReplica(r), false, s.pin > 0)
	pool.mu.Unlock()
	numbers := strings.Split(t.extra, ",")
	num := numbers[r.IntN(len(numbers))]
	n := 0
	if remapped {
		n = 1
	}
	return map[string]string{"id": t.id, "number": num}, map[string]string{"id": cmp.Or(src, t.source), "number": num}, n, ""
}
