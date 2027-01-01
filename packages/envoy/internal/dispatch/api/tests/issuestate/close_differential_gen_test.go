//go:build testhooks

package issuestate_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	diffSelf  = "self"
	diffOther = "other"
)

const diffLandingQuery = "head_ref = $2 and state = 'merged'"

var (
	diffMergedAt = time.Date(2026, time.June, 1, 0, 0, 0, 0, time.UTC)
	diffJobs     = []string{apitest.CiCheckRun, "lint"}
)

type diffPull struct {
	repo           string
	number         int
	head, headRef  string
	baseRef, state string
	credit         string
	merge          string
	mergedAt       *time.Time
	rule           int
}

type diffHold struct {
	repo, commit, merge string
	holds               bool
}

type diffBranch struct {
	repo, branch, sha string
	on                bool
}

type diffCheck struct {
	id, when, job string
	ci            bool
}

type diffResult struct {
	check, verdict, commit, repo string
	absent                       bool
}

type diffEvent struct {
	repo, sha, conclusion string
	run                   int64
}

type diffRecord struct {
	repo, sha, name, conclusion string
	number                      int
	suite                       int64
	event                       string
}

type diffRun struct {
	id               int64
	name, conclusion string
}

type diffFlip struct {
	number      int
	head, merge string
	moved       bool
	returns     bool
	afterPreRun bool
}

type diffTurn struct {
	repo, branch, sha string
	on                bool
	afterPreRun       bool
}

type diffGraph struct {
	seed         uint64
	index, copy  int
	repo, linked string
	trunk        string
	defaults     map[string]string
	links        []string
	hops         int
	staged       bool
	checks       []diffCheck
	pulls        []diffPull
	holds        []diffHold
	branches     []diffBranch
	results      []diffResult
	events       []diffEvent
	records      []diffRecord
	listings     map[string][]diffRun
	flip         *diffFlip
	turn         *diffTurn
	late         *diffPull
	commits      int
}

func (g *diffGraph) sha() string {
	g.commits++
	return fmt.Sprintf("%x%04x%035x", g.copy, g.index, g.commits)
}

func (g *diffGraph) mergedAt(minutes int) *time.Time {
	at := diffMergedAt.Add(time.Duration(g.index*200+minutes) * time.Minute)
	return &at
}

func diffPick[T any](r *rand.Rand, values []T) T {
	return values[r.IntN(len(values))]
}

func newDiffGraph(seed uint64, index, copy int) diffGraph {
	r := rand.New(rand.NewPCG(seed, uint64(index)))
	overlaps := rand.New(rand.NewPCG(seed, uint64(index)|1<<41))
	g := &diffGraph{
		seed: seed, index: index, copy: copy,
		repo:   fmt.Sprintf("dfg%d-%04d/widgets", copy, index),
		linked: fmt.Sprintf("dfg%d-%04d/tools", copy, index),
		trunk:  "main",
	}
	if r.IntN(4) == 0 {
		g.trunk = "trunk"
	}
	if r.IntN(3) == 0 {
		g.staged, g.listings = true, map[string][]diffRun{}
	}
	flipping := r.IntN(6) == 0
	g.defaults = map[string]string{g.repo: g.trunk}
	g.hops = r.IntN(4)
	if r.IntN(8) == 0 {
		g.hops = checkkit.MergeLandingsForTest - 1 + r.IntN(3)
	}
	first := g.trunk
	if g.hops > 0 {
		first = "int/1"
	}
	number := 10
	var own []diffPull
	for m := range 1 + r.IntN(3) {
		pull := diffPull{repo: g.repo, number: number, head: g.sha(), headRef: fmt.Sprintf("legion/work-%d", m), baseRef: first,
			state: "merged", credit: diffSelf, rule: delivery.AttributionRuleVersion}
		number++
		if m > 0 && r.IntN(3) == 0 {
			pull.baseRef = g.trunk
		}
		switch {
		case flipping:
			pull.merge, pull.mergedAt = g.sha(), g.mergedAt(m+1)
		case r.IntN(5) != 0:
			pull.merge = g.sha()
		}
		switch {
		case flipping:
		case r.IntN(6) == 0:
		case r.IntN(5) == 0:
			pull.rule = delivery.AttributionRuleVersion - 1
		default:
			pull.mergedAt = g.mergedAt(m + 1)
		}
		own = append(own, pull)
	}
	g.pulls = append(g.pulls, own...)
	follow := ""
	var intoFirst []string
	for _, pull := range own {
		if pull.baseRef == first {
			follow = pull.merge
			if g.hops > 0 && pull.merge != "" {
				intoFirst = append(intoFirst, pull.merge)
			}
		}
	}
	var landingHeads []string
	for hop := range g.hops {
		from := fmt.Sprintf("int/%d", hop+1)
		to := g.trunk
		if hop+1 < g.hops {
			to = fmt.Sprintf("int/%d", hop+2)
		}
		if r.IntN(12) == 0 {
			break
		}
		landing := diffPull{repo: g.repo, number: number, headRef: from, baseRef: to, state: "merged",
			merge: g.sha(), mergedAt: g.mergedAt(10 + hop), rule: delivery.AttributionRuleVersion}
		number++
		switch r.IntN(4) {
		case 0:
			landing.head = follow
			if follow == "" {
				landing.head = g.sha()
				g.holds = append(g.holds, diffHold{g.repo, landing.head, "", true})
			}
		case 1:
			landing.head = g.sha()
			g.holds = append(g.holds, diffHold{g.repo, landing.head, follow, true})
		case 2:
			landing.head = g.sha()
			g.holds = append(g.holds, diffHold{g.repo, landing.head, follow, false})
		default:
			landing.head = g.sha()
		}
		if r.IntN(10) == 0 {
			landing.merge = ""
		}
		if r.IntN(10) == 0 {
			landing.mergedAt = nil
		}
		g.pulls = append(g.pulls, landing)
		landingHeads = append(landingHeads, landing.head)
		if r.IntN(4) == 0 {
			decoy := diffPull{repo: g.repo, number: number, head: g.sha(), headRef: from, baseRef: to, state: "merged",
				merge: g.sha(), mergedAt: g.mergedAt(9 + hop + 2*r.IntN(2)), rule: delivery.AttributionRuleVersion}
			number++
			if r.IntN(2) == 0 {
				g.holds = append(g.holds, diffHold{g.repo, decoy.head, follow, false})
			}
			g.pulls = append(g.pulls, decoy)
			landingHeads = append(landingHeads, decoy.head)
		}
		follow = landing.merge
	}
	if len(intoFirst) > 1 && r.IntN(3) != 0 {
		to := g.trunk
		if g.hops > 1 {
			to = "int/2"
		}
		g.late = &diffPull{repo: g.repo, number: 950, head: intoFirst[len(intoFirst)-1], headRef: first, baseRef: to, state: "merged",
			merge: g.sha(), mergedAt: g.mergedAt(40), rule: delivery.AttributionRuleVersion}
	}
	var open []string
	switch {
	case flipping:
		pull := diffPull{repo: g.repo, number: number, head: g.sha(), headRef: "legion/open-0", baseRef: g.trunk, state: "open", credit: diffSelf}
		number++
		g.flip = &diffFlip{number: pull.number, head: pull.head, merge: g.sha(), moved: r.IntN(2) == 0, afterPreRun: r.IntN(3) == 0}
		if g.staged && overlaps.IntN(3) != 0 {
			pull.head = own[overlaps.IntN(len(own))].head
			g.flip.head = pull.head
			if overlaps.IntN(2) == 0 {
				pull.credit, g.flip.returns = diffOther, true
			}
		}
		g.pulls = append(g.pulls, pull)
		open = append(open, pull.head)
	case r.IntN(4) == 0:
		for o := range 1 + r.IntN(2) {
			pull := diffPull{repo: g.repo, number: number, head: g.sha(), headRef: fmt.Sprintf("legion/open-%d", o), baseRef: g.trunk,
				state: "open", credit: diffSelf}
			number++
			if o == 0 && r.IntN(3) == 0 {
				pull.head = own[0].head
			}
			g.pulls = append(g.pulls, pull)
			open = append(open, pull.head)
		}
	}
	linkedTrunk, linkedHead, linkedMerge := "main", "", ""
	if r.IntN(3) == 0 {
		if r.IntN(3) == 0 {
			linkedTrunk = "trunk"
		}
		if r.IntN(2) == 0 {
			g.defaults[g.linked] = linkedTrunk
		}
		linkedHead, linkedMerge = g.sha(), g.sha()
		g.pulls = append(g.pulls, diffPull{repo: g.linked, number: 70, head: linkedHead, headRef: "legion/work", baseRef: linkedTrunk,
			state: "merged", merge: linkedMerge, mergedAt: g.mergedAt(5), rule: delivery.AttributionRuleVersion})
		g.links = []string{fmt.Sprintf("https://github.com/%s/pull/70", g.linked)}
	}
	var trunkMerges []string
	for _, pull := range g.pulls {
		if pull.repo == g.repo && pull.state == "merged" && pull.baseRef == g.trunk && pull.merge != "" {
			trunkMerges = append(trunkMerges, pull.merge)
		}
	}
	if g.late != nil && g.late.baseRef == g.trunk {
		trunkMerges = append(trunkMerges, g.late.merge)
	}
	heldMerges := trunkMerges
	if g.flip != nil && !g.flip.moved {
		heldMerges = append(slices.Clone(trunkMerges), g.flip.merge)
	}
	var ownHeads []string
	for _, pull := range own {
		ownHeads = append(ownHeads, pull.head)
	}
	newest := own[len(own)-1].head
	subjects := ownHeads
	if len(open) > 0 {
		subjects = open
	}
	verdict := func() string {
		if r.IntN(4) == 0 {
			return "fail"
		}
		return "pass"
	}
	conclusion := func() string {
		if r.IntN(10) < 3 {
			return "failure"
		}
		return "success"
	}
	placed := func(repo, branch, commit string, merges []string) {
		switch r.IntN(5) {
		case 0:
		case 1:
			g.branches = append(g.branches, diffBranch{repo, branch, commit, false})
		default:
			g.branches = append(g.branches, diffBranch{repo, branch, commit, true})
		}
		for _, merge := range merges {
			switch r.IntN(5) {
			case 0:
			case 1:
				g.holds = append(g.holds, diffHold{repo, commit, merge, false})
			default:
				g.holds = append(g.holds, diffHold{repo, commit, merge, true})
			}
		}
	}
	shareAcross := func(check string) {
		shared := g.sha()
		sides := []string{g.repo, g.linked}
		if overlaps.IntN(2) == 0 {
			sides[0], sides[1] = sides[1], sides[0]
		}
		failing := sides[overlaps.IntN(2)]
		for _, repo := range sides {
			verdict := "pass"
			if repo == failing {
				verdict = "fail"
			}
			g.results = append(g.results, diffResult{check: check, verdict: verdict, commit: shared, repo: repo})
		}
		ownOn, linkedOn := overlaps.IntN(4) != 0, overlaps.IntN(2) == 0
		g.branches = append(g.branches, diffBranch{g.repo, g.trunk, shared, ownOn}, diffBranch{g.linked, linkedTrunk, shared, linkedOn})
		for _, merge := range heldMerges {
			if overlaps.IntN(4) != 0 {
				g.holds = append(g.holds, diffHold{g.repo, shared, merge, true})
			}
		}
		if overlaps.IntN(2) == 0 {
			g.holds = append(g.holds, diffHold{g.linked, shared, linkedMerge, true})
		}
		g.turn = &diffTurn{repo: g.linked, branch: linkedTrunk, sha: shared, on: !linkedOn, afterPreRun: overlaps.IntN(2) == 0}
		if overlaps.IntN(3) == 0 {
			g.turn.repo, g.turn.branch, g.turn.on = g.repo, g.trunk, !ownOn
		}
		if g.flip != nil {
			g.turn.afterPreRun = g.flip.afterPreRun
		}
	}
	run := int64((copy*10000+index)*100 + 1)
	list := func(head, job, conclusion string) {
		if g.staged {
			g.listings[head] = append(g.listings[head], diffRun{id: run, name: job, conclusion: conclusion})
		} else {
			g.events = append(g.events, diffEvent{repo: g.repo, sha: head, conclusion: conclusion, run: run})
		}
		run++
	}
	heads := slices.Compact(slices.Sorted(slices.Values(slices.Concat(subjects, ownHeads))))
	r.Shuffle(len(heads), func(i, j int) { heads[i], heads[j] = heads[j], heads[i] })
	pair := !flipping && (r.IntN(4) == 0 || g.staged && r.IntN(2) == 0)
	g.checks = make([]diffCheck, 1+r.IntN(4))
	if pair && len(g.checks) < 2 {
		g.checks = make([]diffCheck, 2)
	}
	for c := range g.checks {
		check := diffCheck{id: fmt.Sprintf("k%d", c+1), when: "before_merge", job: apitest.CiCheckRun}
		switch x := r.IntN(20); {
		case pair && c < 2, g.flip != nil && c == 0:
			check.ci = true
		case x < 9:
			check.ci = r.IntN(3) == 0
		case x < 15:
			check.when = checkkit.CheckWhenAfterMergeForTest
		default:
			check.when = checkkit.CheckWhenDefaultBranchForTest
		}
		if check.ci && g.staged {
			check.job = diffPick(r, diffJobs)
			if pair && c < 2 {
				check.job = diffJobs[1-c]
			}
		}
		g.checks[c] = check
		switch {
		case check.ci && flipping && c == 0:
			flipped, kept := "success", "failure"
			if r.IntN(2) == 0 {
				flipped, kept = kept, flipped
			}
			if !slices.Contains(ownHeads, g.flip.head) {
				list(g.flip.head, check.job, flipped)
			}
			for _, head := range ownHeads {
				if head == g.flip.head {
					for _, pull := range g.pulls {
						if pull.repo != g.repo || pull.head != head {
							continue
						}
						record := diffRecord{repo: g.repo, sha: head, name: check.job, conclusion: kept, number: pull.number, suite: run}
						if pull.number == g.flip.number {
							record.event = "workflow_dispatch"
						}
						g.records = append(g.records, record)
					}
				}
				list(head, check.job, kept)
			}
		case check.ci:
			for _, head := range heads[:1+r.IntN(min(3, len(heads)))] {
				list(head, check.job, conclusion())
			}
			if pair && c < 2 && g.staged && !slices.ContainsFunc(g.listings[subjects[0]], func(listed diffRun) bool { return listed.name == check.job }) {
				list(subjects[0], check.job, "success")
			}
			if r.IntN(3) == 0 {
				head, recorded := diffPick(r, heads), conclusion()
				for _, pull := range g.pulls {
					if pull.repo == g.repo && pull.head == head {
						g.records = append(g.records, diffRecord{repo: g.repo, sha: head, name: check.job, conclusion: recorded, number: pull.number})
					}
				}
			}
			switch {
			case pair && c == 0:
				g.results = append(g.results, diffResult{check: check.id, verdict: "pass", commit: subjects[0], repo: g.repo, absent: true})
			case pair && c == 1:
			case r.IntN(3) == 0:
				g.results = append(g.results, diffResult{check: check.id, verdict: "pass", commit: diffPick(r, subjects), repo: g.repo, absent: true})
			}
		case check.when == "before_merge":
			for range r.IntN(4) {
				result := diffResult{check: check.id, verdict: verdict()}
				switch x := r.IntN(20); {
				case x < 11:
					result.commit = newest
				case x < 14:
					result.commit = diffPick(r, ownHeads)
				case x < 16 && len(open) > 0:
					result.commit = diffPick(r, open)
				case x < 18 && linkedHead != "":
					result.commit, result.repo = linkedHead, g.linked
				case x < 18:
					result.commit = newest
				default:
					result.commit = g.sha()
				}
				g.results = append(g.results, result)
			}
		default:
			for range r.IntN(4) {
				result := diffResult{check: check.id, verdict: verdict()}
				switch x := r.IntN(20); {
				case x < 6 && len(trunkMerges) > 0:
					result.commit = diffPick(r, trunkMerges)
				case x < 9 && len(landingHeads) > 0:
					result.commit = diffPick(r, landingHeads)
				case x < 11 && linkedMerge != "":
					result.commit, result.repo = linkedMerge, g.linked
				default:
					result.commit = g.sha()
				}
				if result.repo == g.linked {
					placed(g.linked, linkedTrunk, result.commit, []string{linkedMerge})
				} else {
					placed(g.repo, g.trunk, result.commit, heldMerges)
				}
				g.results = append(g.results, result)
			}
			if linkedMerge != "" && g.turn == nil && overlaps.IntN(2) == 0 {
				shareAcross(check.id)
			}
		}
	}
	if len(g.results) > 0 && r.IntN(3) == 0 {
		g.pulls = append(g.pulls, diffPull{repo: g.repo, number: number, head: diffPick(r, g.results).commit, headRef: "legion/other",
			baseRef: g.trunk, state: "merged", credit: diffOther, merge: g.sha(), mergedAt: g.mergedAt(20), rule: delivery.AttributionRuleVersion})
	}
	return *g
}

func (g diffGraph) document() string {
	blocks := make([]string, len(g.checks))
	for index, check := range g.checks {
		attributes := apitest.CiCheckOrdinary
		switch {
		case check.ci:
			attributes = apitest.CiCheckOrdinary + ` ci_check="` + check.job + `"`
		case check.when != "before_merge":
			attributes += ` when="` + check.when + `"`
		}
		blocks[index] = apitest.CiCheckBlock(check.id, attributes)
	}
	return strings.Join(blocks, "\n")
}

func (g diffGraph) String() string {
	var text strings.Builder
	fmt.Fprintf(&text, "graph %d (seed %d, copy %d): repo %s default %q, linked %s readable %t, links %v, %d integration hops, staged CI %t\n",
		g.index, g.seed, g.copy, g.repo, g.trunk, g.linked, g.defaults[g.linked] != "", g.links, g.hops, g.staged)
	for _, check := range g.checks {
		fmt.Fprintf(&text, "  check %s when=%s ci=%t job=%s\n", check.id, check.when, check.ci, check.job)
	}
	for _, pull := range g.pulls {
		fmt.Fprintf(&text, "  %s\n", pull)
	}
	if g.late != nil {
		fmt.Fprintf(&text, "  stored at the live read's second landing query of %s: %s\n", g.late.headRef, *g.late)
	}
	if g.flip != nil {
		fmt.Fprintf(&text, "  between the views (after the pre-run %t): #%d at %s credited back to the issue %t, else moved to another issue %t, else merged at %s\n",
			g.flip.afterPreRun, g.flip.number, g.flip.head, g.flip.returns, g.flip.moved, g.flip.merge)
	}
	if g.turn != nil {
		fmt.Fprintf(&text, "  between the views (after the pre-run %t): branch_commits %s %s %s turns on_branch=%t\n",
			g.turn.afterPreRun, g.turn.repo, g.turn.branch, g.turn.sha, g.turn.on)
	}
	for _, hold := range g.holds {
		fmt.Fprintf(&text, "  commit_holds %s %s holds %q: %t\n", hold.repo, hold.commit, hold.merge, hold.holds)
	}
	for _, branch := range g.branches {
		fmt.Fprintf(&text, "  branch_commits %s %s %s on_branch=%t\n", branch.repo, branch.branch, branch.sha, branch.on)
	}
	for _, result := range g.results {
		fmt.Fprintf(&text, "  result %s %s at %s repo=%q ci_absent=%t\n", result.check, result.verdict, result.commit, result.repo, result.absent)
	}
	for _, event := range g.events {
		fmt.Fprintf(&text, "  ci event %s@%s run %d %s\n", event.repo, event.sha, event.run, event.conclusion)
	}
	for _, head := range slices.Sorted(maps.Keys(g.listings)) {
		for _, listed := range g.listings[head] {
			fmt.Fprintf(&text, "  GitHub lists at %s run %d %s %s\n", head, listed.id, listed.name, listed.conclusion)
		}
	}
	for _, record := range g.records {
		fmt.Fprintf(&text, "  listener record %s#%d@%s %s %s suite %d event %q\n", record.repo, record.number, record.sha, record.name, record.conclusion,
			record.suite, record.event)
	}
	return text.String()
}

func (pull diffPull) String() string {
	at := "-"
	if pull.mergedAt != nil {
		at = pull.mergedAt.Format(time.RFC3339)
	}
	return fmt.Sprintf("pull %s#%d %s head=%s %s->%s credit=%s merge=%q merged_at=%s rule=%d",
		pull.repo, pull.number, pull.state, pull.head, pull.headRef, pull.baseRef, pull.credit, pull.merge, at, pull.rule)
}

type diffRig struct {
	handler  http.Handler
	database *store.Store
	side     *store.Store
	served   *api.ServerForTest
	ci       *cieventstest.Writer
	records  *diffRecords
	hooks    *sync.Map
	lates    *diffLates
	listed   *diffListed
}

type diffRecords struct {
	mu     sync.Mutex
	states map[string]cistore.State
}

func (d *diffRecords) Head(_ context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	state, held := d.states[owner+"/"+repo+"#"+number+"@"+sha]
	return state, held, nil
}

func (d *diffRecords) put(record diffRecord) {
	owner, repo, _ := strings.Cut(record.repo, "/")
	number := strconv.Itoa(record.number)
	key := record.repo + "#" + number + "@" + record.sha
	d.mu.Lock()
	defer d.mu.Unlock()
	state, held := d.states[key]
	if !held {
		state = cistore.State{Owner: owner, Repo: repo, Number: number, SHA: record.sha}
	}
	check := cistore.Check{Name: record.name, Status: "completed", Conclusion: record.conclusion,
		ObservedAt: diffMergedAt.Format(time.RFC3339), AppID: "15368"}
	state.Checks = maps.Clone(state.Checks)
	if state.Checks == nil {
		state.Checks = map[string]cistore.Check{}
	}
	if record.suite != 0 {
		suite := strconv.FormatInt(record.suite, 10)
		check.SuiteID = suite
		if record.event != "" {
			state.SuiteFacts = maps.Clone(state.SuiteFacts)
			if state.SuiteFacts == nil {
				state.SuiteFacts = map[string]cistore.SuiteFacts{}
			}
			state.SuiteFacts[suite] = cistore.SuiteFacts{Path: apitest.CiWorkflowPath, Event: record.event, RunID: suite,
				Attempts: []cistore.Attempt{{Number: 1, StartedAt: apitest.CiSuiteStartedAt}}}
		}
	}
	state.Checks[record.name] = check
	d.states[key] = state
}

type diffListed struct {
	mu    sync.Mutex
	reads map[string]int
}

func (d *diffListed) read(sha string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reads[sha]++
}

func (d *diffListed) of(sha string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.reads[sha]
}

type diffLates struct {
	armed sync.Map
}

type diffLate struct {
	branch  string
	queries atomic.Int32
	stored  atomic.Bool
	store   func(context.Context)
}

func (d *diffLates) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if len(data.Args) < 2 || !strings.Contains(data.SQL, diffLandingQuery) {
		return ctx
	}
	repo, _ := data.Args[0].(string)
	branch, _ := data.Args[1].(string)
	held, armed := d.armed.Load(strings.ToLower(repo))
	if !armed {
		return ctx
	}
	late := held.(*diffLate)
	if branch == late.branch && late.queries.Add(1) == 2 && late.stored.CompareAndSwap(false, true) {
		late.store(context.WithoutCancel(ctx))
	}
	return ctx
}

func (d *diffLates) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func newDiffRig(t *testing.T, graphs []diffGraph, staged bool) diffRig {
	t.Helper()
	defaults := map[string]string{}
	listings := map[string][]map[string]any{}
	for _, g := range graphs {
		for repo, branch := range g.defaults {
			defaults[repo] = branch
		}
		for head, runs := range g.listings {
			for _, listed := range runs {
				listings[head] = append(listings[head], apitest.CompletedRun(listed.id, listed.name, listed.conclusion))
			}
		}
	}
	readable := func(r *http.Request) (string, bool) {
		name := r.PathValue("owner") + "/" + r.PathValue("repo")
		branch, held := defaults[name]
		return branch, held
	}
	listed := &diffListed{reads: map[string]int{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		if _, held := readable(r); !held {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(apitest.PastTheRun).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		branch, held := readable(r)
		if !held {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":%q}`, r.PathValue("owner")+"/"+r.PathValue("repo"), branch)
	})
	if staged {
		mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", func(w http.ResponseWriter, r *http.Request) {
			sha := r.PathValue("sha")
			listed.read(sha)
			body, err := json.Marshal(map[string]any{"total_count": len(listings[sha]), "check_runs": listings[sha]})
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = w.Write(body)
		})
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"message":"Internal Server Error"}`)
	})
	upstream := githubtest.NewCounter(t, githubtest.Spec{Handle: mux.ServeHTTP})
	records := &diffRecords{states: map[string]cistore.State{}}
	side := storetest.Open(t)
	lates := &diffLates{}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		App:           &auth.AppConfig{ClientID: "Iv1.test", PEM: apitest.FixtureAppPEM(t)},
		GithubAPIBase: upstream.URL(),
		CiRecords:     records,
		StagedCI:      staged,
		Store:         side,
		Tracer:        lates,
	})
	rig := diffRig{handler: handler, database: database, side: side, served: served, ci: cieventstest.New(t, database.Pool), records: records,
		hooks: &sync.Map{}, lates: lates, listed: listed}
	(*api.ServerCloseConfirmingForTest(served)) = func(ctx context.Context, key string) func() {
		if hook, held := rig.hooks.Load(key); held {
			return hook.(func(context.Context, string) func())(ctx, key)
		}
		return nil
	}
	return rig
}

func newDiffRigs(t *testing.T, graphs []diffGraph) map[bool]diffRig {
	t.Helper()
	return map[bool]diffRig{false: newDiffRig(t, graphs, false), true: newDiffRig(t, graphs, true)}
}

type diffBuilt struct {
	issue, other, artifact string
}

func (rig diffRig) build(t *testing.T, g diffGraph) diffBuilt {
	t.Helper()
	project := fmt.Sprintf("DF%d%05d", g.copy, g.index)
	built := diffBuilt{issue: testserver.IssueInRepository(t, rig.handler, project, g.repo, fmt.Sprintf("Differential graph %d copy %d", g.index, g.copy)).Key}
	built.other = apitest.CreateOutcomeIssue(t, rig.handler, project, "Another issue a pull request is credited to")
	apitest.CloseCheckDocument(t, rig.handler, built.issue, g.document())
	ctx := t.Context()
	if err := rig.database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and name = 'verification.md'`,
		built.issue).Scan(&built.artifact); err != nil {
		t.Fatalf("read the Verification document of %s: %v", built.issue, err)
	}
	for _, pull := range g.pulls {
		var credited *string
		switch pull.credit {
		case diffSelf:
			credited = &built.issue
		case diffOther:
			credited = &built.other
		}
		apitest.SeedExec(t, rig.database, "store a pull request of the graph", `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, url, title,
				merge_commit_sha, merged_at, attribution_rule, event_at, checked_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, 'A change', $9, $10, $11, now(), now())
		`, pull.repo, pull.number, pull.head, pull.headRef, pull.baseRef, pull.state, credited,
			fmt.Sprintf("https://github.com/%s/pull/%d", pull.repo, pull.number), pull.merge, pull.mergedAt, pull.rule)
	}
	if len(g.links) > 0 {
		apitest.LinkPullRequests(t, rig.handler, built.issue, g.links...)
	}
	for _, hold := range g.holds {
		apitest.SeedExec(t, rig.database, "store whether a commit holds a merge", `
			insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values (lower($1), $2, $3, $4, now())
			on conflict do nothing
		`, hold.repo, hold.commit, hold.merge, hold.holds)
	}
	for _, branch := range g.branches {
		apitest.WriteBranchAnswer(t, rig.database, branch.repo, branch.branch, branch.sha, branch.on)
	}
	checks := map[string]issues.IndexedCheckForTest{}
	for _, check := range g.checks {
		indexed, err := issues.IndexedCheckBlockForTest(ctx, rig.database.Pool, issues.CheckBlockRefForTest{IssueKey: built.issue, ArtifactID: built.artifact, BlockID: check.id})
		if err != nil || indexed.Version == 0 {
			t.Fatalf("read the indexed check %s of %s: %+v, %v", check.id, built.issue, indexed, err)
		}
		checks[check.id] = indexed
	}
	for n, result := range g.results {
		var repo *string
		if result.repo != "" {
			repo = &result.repo
		}
		indexed := checks[result.check]
		apitest.SeedExec(t, rig.database, "store a result of the graph", `
			insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
				role, commit_sha, commit_repo, verdict, negative_control, actor, ci_absent, created_at)
			values ($1, $1, $2::uuid, $3, $4, $5, 'implementer', $6, $7, $8, 'Broke what the check proves and the run failed.',
				'{"kind":"session","id":"ses-implementer"}', $9, $10)
		`, built.issue, built.artifact, result.check, indexed.Version, indexed.SHA256, result.commit, repo, result.verdict, result.absent,
			diffMergedAt.Add(time.Duration(g.index*200+100+n)*time.Minute))
	}
	for _, event := range g.events {
		rig.ci.Head(cieventstest.Run{Repo: event.repo, SHA: event.sha, Name: apitest.CiCheckRun, ID: event.run, SuiteID: event.run, Conclusion: event.conclusion})
	}
	for _, record := range g.records {
		rig.records.put(record)
	}
	return built
}

func (rig diffRig) armLate(t *testing.T, g diffGraph) *diffLate {
	t.Helper()
	pull := *g.late
	late := &diffLate{branch: pull.headRef, store: func(ctx context.Context) {
		if _, err := rig.side.Pool.Exec(ctx, `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, url, title,
				merge_commit_sha, merged_at, attribution_rule, event_at, checked_at)
			values ($1, $2, $3, $4, $5, 'merged', $6, 'A landing', $7, $8, $9, now(), now())
		`, pull.repo, pull.number, pull.head, pull.headRef, pull.baseRef, fmt.Sprintf("https://github.com/%s/pull/%d", pull.repo, pull.number),
			pull.merge, pull.mergedAt, pull.rule); err != nil {
			t.Errorf("store a landing between two landing queries of the live read: %v", err)
		}
	}}
	rig.lates.armed.Store(strings.ToLower(g.repo), late)
	return late
}

func (rig diffRig) disarmLate(g diffGraph) {
	rig.lates.armed.Delete(strings.ToLower(g.repo))
}

func (rig diffRig) flipOpen(t *testing.T, g diffGraph, built diffBuilt) {
	t.Helper()
	switch {
	case g.flip.returns:
		apitest.SeedExec(t, rig.database, "another request credits a pull request at one of the issue's heads back to the issue", `
			update pull_request_heads set issue_key = $3 where repo = $1 and number = $2
		`, g.repo, g.flip.number, built.issue)
		return
	case g.flip.moved:
		apitest.SeedExec(t, rig.database, "another request credits an open pull request of the issue to another issue", `
			update pull_request_heads set issue_key = $3 where repo = $1 and number = $2
		`, g.repo, g.flip.number, built.other)
		return
	}
	apitest.SeedExec(t, rig.database, "another request stores GitHub's merge of an open pull request of the issue", `
		update pull_request_heads set state = 'merged', merge_commit_sha = $3, merged_at = $4, attribution_rule = $5
		where repo = $1 and number = $2
	`, g.repo, g.flip.number, g.flip.merge, g.mergedAt(35), delivery.AttributionRuleVersion)
}

func (rig diffRig) turnBranch(t *testing.T, g diffGraph) {
	t.Helper()
	apitest.WriteBranchAnswer(t, rig.database, g.turn.repo, g.turn.branch, g.turn.sha, g.turn.on)
}

func (rig diffRig) failCI(g diffGraph) {
	for _, event := range g.events {
		if event.conclusion == "success" {
			rig.ci.Head(cieventstest.Run{Repo: event.repo, SHA: event.sha, Name: apitest.CiCheckRun, ID: event.run + 50, SuiteID: event.run + 50, Conclusion: "failure"})
		}
	}
	for _, record := range g.records {
		record.conclusion = "failure"
		rig.records.put(record)
	}
}
