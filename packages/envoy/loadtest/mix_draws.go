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

// The draws of a saved mix's replay: each hole of a path by the mix's spread, each item a key or
// an id names mapped to a replica of the copy, and the holes a route's correlation fills together.

// mixHoleDraw draws one hole's source values by the mix's spread: a top key by its weight, else a
// value of the rest's pool, which holds as many values as the spread names beyond its top. An id
// hole's table is the row it names and held how the copy holds that row (mixIDTable.held).
type mixHoleDraw struct {
	hole     string
	resolver string
	table    mixIDTable
	held     string
	top      []string
	cum      []float64
	rest     []string
}

// draw is one source value and whether it was drawn from the rest pool, "" for a hole whose spread
// holds none. For an id hole the rest pool holds the copy's own ids, which must be sent as drawn;
// a top key is a production id, which names one of its replicas where the copy replicates its row.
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
	if len(h.top) > 0 {
		return h.top[len(h.top)-1], false
	}
	return "", false
}

// planHoles builds the draws of every entry's holes.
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
		e.correlation = mixCorrelationOf(e.Route, mixReadQueries[e.Method+" "+e.Route])
		for _, hole := range e.routeHoles {
			s.holes[e.Name] = append(s.holes[e.Name], s.newHoleDraw(e.Route, holeSpread(e.source.Keys, hole)))
		}
	}
}

// holeSpread is the spread keys hold of hole, an empty one of that hole where they hold none.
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

// spreadRest is how many values beyond its top a hole's spread names that a draw takes from the
// rest's pool, 0 where it names none or gives the rest no weight.
func spreadRest(spread mixKeySpread) int {
	if n := spread.Distinct - len(spread.Top); n > 0 && spread.RestWeight > 0 {
		return n
	}
	return 0
}

// restKeys are n distinct issue keys of the copy's source issues (replica 0), none of top, drawn
// by the projects' issues from a stream of their own.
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

// sourceKey is a clone issue drawn by the projects' issues: a project by its N_P, an issue of it
// evenly.
func (s *mixSetup) sourceKey(r *rand.Rand) string {
	p := s.project(r)
	return p + "-" + strconv.Itoa(1+r.IntN(s.spans[p]))
}

// project draws a project by its issues.
func (s *mixSetup) project(r *rand.Rand) string {
	if len(s.projects) == 0 {
		return ""
	}
	x := r.IntN(s.spanCum[len(s.spanCum)-1])
	i, _ := slices.BinarySearch(s.spanCum, x+1)
	return s.projects[min(i, len(s.projects)-1)]
}

// replicaKey maps a source key to one of its m replicas evenly (decision 3's key rule, K4):
// replica r of P-n is P-(n + r*N_P). A key the copy does not hold (its project has no span, or n
// is past it) draws an issue of the same project, or of the copy when its project is not held,
// and is remapped.
func (s *mixSetup) replicaKey(source string, r *rand.Rand) (key string, remapped bool) {
	key, _, remapped = s.replicaKeyOf(source, r)
	return key, remapped
}

// replicaKeyOf is replicaKey with the replica it drew, whose ids a row of the issue's carries
// (copyReplicaID).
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

// drawReplica draws a replica of an item, or answers the pinned one (pin), having drawn all the
// same so that each copy of a phase write draws the rest of its request alike.
func (s *mixSetup) drawReplica(r *rand.Rand) int {
	replica := r.IntN(s.copy.Multiple)
	if s.pin > 0 {
		return s.pin - 1
	}
	return replica
}

// copyReplicaID is replica r of a uuid (K4's id rule): md5(id || ':' || r)::uuid, the id itself for
// replica 0.
func copyReplicaID(id string, replica int) string {
	if replica == 0 {
		return id
	}
	sum := md5.Sum([]byte(id + ":" + strconv.Itoa(replica)))
	h := hex.EncodeToString(sum[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// remapIssueNumber draws an issue number in 1..span for a key the copy does not hold, by the
// copy's issue sizes (K4's issue_bytes quantiles): a request is remapped more often to a larger
// issue, as production reads larger issues more (the plan's "Items", "by the copy's issue sizes").
// K4 holds the aggregate quantiles, not each held issue's bytes, so this models an issue's bytes
// by its rank through the quantile curve (sizeWeightedRank); per-issue sizes in K4 would let it
// weight each held issue by its own bytes.
func (s *mixSetup) remapIssueNumber(span int, r *rand.Rand) int {
	if span <= 1 || s.copy.Census.Sizes.Copy.IssueBytes.Max <= 0 {
		return 1 + r.IntN(span)
	}
	rank := sizeWeightedRank(s.copy.Census.Sizes.Copy.IssueBytes, r.Float64())
	return 1 + min(int(rank*float64(span)), span-1)
}

// sizeWeightedRank draws a rank in [0,1) from a density proportional to the issue size at that
// rank: it models an issue's bytes at normalized rank x as sizeFrom(d, x), the quantile curve, and
// draws x by inverse-transform over the area under that curve, piecewise linear between the
// quantile points. A right-skewed size distribution draws a higher rank more often.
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

// correlate draws the holes e's correlation fills (mixCorrelation), so its path points at an item
// the copy holds, and the handoffs or the versions a read's query names with the item its path
// names. It returns each hole's value and source value, each query draw's value by its draw
// (mixQueryDraw), how many draws the copy could not pair (remapped), and the issue key the path
// names; nil for a route of no correlation, or one the copy holds no item for, whose holes the
// per-hole resolvers fill.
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
		id, num := s.drawVersion(r)
		return map[string]string{"id": id, "number": num}, map[string]string{"id": id, "number": num}, 0, ""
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

// An id the copy holds no row of is redrawn from the rows it holds.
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

// mixHandoffIDsMax is the most handoff ids one read of their bodies names
// (GET /api/v1/issues/{key}/handoffs/bodies takes 1 to 20).
const mixHandoffIDsMax = 20

// correlateHandoffs draws the issue e's key spread names and the ids of its handoffs, those of the
// replica the key names, redrawing a key the copy holds no handoff of from the issues that hold one
// (remapped).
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

// drawChange draws a document of two versions or more the copy holds and its two newest version
// numbers, older first; a made-up document in a dry plan.
func (s *mixSetup) drawChange(r *rand.Rand) (id, from, to string) {
	if !s.pools.dry && len(s.pools.changePairs) > 0 {
		p := s.pools.changePairs[r.IntN(len(s.pools.changePairs))]
		if n, err := strconv.Atoi(p[1]); err == nil && n >= 2 {
			return p[0], strconv.Itoa(n - 1), p[1]
		}
	}
	return fmt.Sprintf("00000000-0000-4000-8002-%012d", 1+r.IntN(1000)), "1", "2"
}

// deployRepo is a repository the copy's deploys name, as owner/repo; one drawRepo draws in a dry
// plan or a copy with no deploy.
func (s *mixSetup) deployRepo(r *rand.Rand) string {
	if !s.pools.dry && len(s.pools.deployRepos) > 0 {
		return s.pools.deployRepos[r.IntN(len(s.pools.deployRepos))]
	}
	owner, repo := s.drawRepo(r)
	return owner + "/" + repo
}

// keyHole is entry e's {key} hole draw, nil when it has none.
func (s *mixSetup) keyHole(e *mixEntry) *mixHoleDraw {
	for _, h := range s.holes[e.Name] {
		if h.hole == "key" {
			return h
		}
	}
	return nil
}

// correlateDoc draws a document of the owner e's key spread names (a project when its {key} is a
// project, else an issue), and a version number when withNumber: an issue by its source key among
// the issues that hold a document, then one of that issue's slugs, which a replica issue holds the
// same; a project the same over its documents, whose slugs already hold the replica suffix. A key
// the copy cannot pair with a document is redrawn from the owners that hold one, and counted
// remapped.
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

// correlatePhase draws a handoff phase of the issue e's key spread names, redrawing a key the copy
// holds no handoff of from the issues that hold one (remapped).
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
	phase := phases[r.IntN(len(phases))]
	return map[string]string{"key": key, "phase": phase}, map[string]string{"key": src, "phase": phase}, remapped, key
}

// drawRepo draws a repository the copy holds as owner and repo; a made-up one in a dry plan or an
// empty pool.
func (s *mixSetup) drawRepo(r *rand.Rand) (owner, repo string) {
	if !s.pools.dry && len(s.pools.repos) > 0 {
		p := s.pools.repos[r.IntN(len(s.pools.repos))]
		return p[0], p[1]
	}
	return "owner-" + strconv.Itoa(1+r.IntN(4)), "repo-" + strconv.Itoa(1+r.IntN(20))
}

// drawBlock draws an artifact and one of its block ids the copy holds; a made-up pair otherwise.
func (s *mixSetup) drawBlock(r *rand.Rand) (id, block string) {
	if !s.pools.dry && len(s.pools.blockPairs) > 0 {
		p := s.pools.blockPairs[r.IntN(len(s.pools.blockPairs))]
		return p[0], p[1]
	}
	return fmt.Sprintf("00000000-0000-4000-8001-%012d", 1+r.IntN(1000)), fmt.Sprintf("b%d", 1+r.IntN(50))
}

// drawVersion draws an artifact and one of its version numbers the copy holds; a made-up pair
// otherwise.
func (s *mixSetup) drawVersion(r *rand.Rand) (id, number string) {
	if !s.pools.dry && len(s.pools.versionPairs) > 0 {
		p := s.pools.versionPairs[r.IntN(len(s.pools.versionPairs))]
		return p[0], p[1]
	}
	return fmt.Sprintf("00000000-0000-4000-8001-%012d", 1+r.IntN(1000)), strconv.Itoa(1 + r.IntN(5))
}
