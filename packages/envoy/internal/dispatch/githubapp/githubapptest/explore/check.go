package explore

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Failure is one check a run failed, with the numbers it failed on.
type Failure struct {
	Check string
	Text  string
}

func (f Failure) String() string { return f.Check + " " + f.Text }

// ClassS2 is the plan's named limit S2, residency at the bound: in a process whose cache keeps
// repository answers apart, a request sent after either cache (main's or the design's) first dropped
// an entry for its bound carries no validator, or another one than main's, so GitHub answers it 200
// where it answers main's 304. Per occurrence: 1 charged, 0 total. It covers repository keys too: a
// 304 that lands after its entry was dropped restores nothing, in the map as in main's cache, while
// main's 200 at the same landing restores the entry (the review's schedule E).
const ClassS2 = "K-S2"

type pairKey struct{ actor, hop int }

// Tally is what one schedule's check measured, for the MEASURE report.
type Tally struct {
	Schedules, Requests int
	// Matched counts excess charged requests by class; MaxPerOccurrence is the most one class
	// occurrence took (1 for K-S2).
	Matched          map[string]int
	MaxPerOccurrence int
	// HeadAboveMain counts credential-hours where head's charged requests passed main's, and
	// MostAbove is the largest such excess, both matched to classes.
	HeadAboveMain, MostAbove int
	// CredentialHours counts the credential-hours compared.
	CredentialHours int
	Stalls          int
}

// Add sums another tally into t.
func (t *Tally) Add(o Tally) {
	t.Schedules += o.Schedules
	t.Requests += o.Requests
	if t.Matched == nil {
		t.Matched = map[string]int{}
	}
	for class, n := range o.Matched {
		t.Matched[class] += n
	}
	t.MaxPerOccurrence = max(t.MaxPerOccurrence, o.MaxPerOccurrence)
	t.HeadAboveMain += o.HeadAboveMain
	t.MostAbove = max(t.MostAbove, o.MostAbove)
	t.CredentialHours += o.CredentialHours
	t.Stalls += o.Stalls
}

func index(run Run) map[pairKey]int {
	at := map[pairKey]int{}
	for i, r := range run.Requests {
		at[pairKey{r.Actor, r.Hop}] = i
	}
	return at
}

func opOf(s Schedule, actor int) (Op, bool) {
	for _, e := range s.Events {
		if e.Kind == Start && e.Actor == actor {
			return e.Op, true
		}
	}
	return Op{}, false
}

func actorsOf(s Schedule) []int {
	var actors []int
	for _, e := range s.Events {
		if e.Kind == Start && !slices.Contains(actors, e.Actor) {
			actors = append(actors, e.Actor)
		}
	}
	return actors
}

// Conform checks that a run of main's own code equals the model's run of the same schedule exactly:
// every request (step, actor, hop, credential, URL, Accept, validator, status, ETag, Location),
// every answer, every return step, and no stall. It is the model's conformance check on BASE.
func Conform(s Schedule, real, model Run, interpret func(Op, View) string) []Failure {
	var failures []Failure
	for _, stall := range real.Stalls {
		failures = append(failures, Failure{"conformance", fmt.Sprintf("main's code: actor %d neither returned nor held a request at GitHub at event %d", stall.Actor, stall.Step)})
	}
	if len(real.Requests) != len(model.Requests) {
		failures = append(failures, Failure{"conformance", fmt.Sprintf("main's code sent %d requests, the model %d", len(real.Requests), len(model.Requests))})
	}
	for i := range min(len(real.Requests), len(model.Requests)) {
		r, m := real.Requests[i], model.Requests[i]
		if r.Step != m.Step || r.Released != m.Released || r.Actor != m.Actor || r.Hop != m.Hop || r.Credential != m.Credential ||
			r.URL != m.URL || r.Accept != m.Accept || r.Validator != m.Validator || r.Status != m.Status || r.ETag != m.ETag || r.Location != m.Location {
			failures = append(failures, Failure{"conformance", fmt.Sprintf("request %d: main's code %s (event %d, released %d), the model %s (event %d, released %d)",
				i, r, r.Step, r.Released, m, m.Step, m.Released)})
			break
		}
	}
	for _, actor := range actorsOf(s) {
		op, _ := opOf(s, actor)
		view, found := model.Views[actor]
		want := "no answer"
		if found {
			want = interpret(op, view)
		}
		if got, found := real.Verdicts[actor]; !found || got != want {
			failures = append(failures, Failure{"conformance", fmt.Sprintf("actor %d (%s) answered %s, the model %s", actor, op, got, want)})
		}
		if real.Returned[actor] != model.Returned[actor] {
			failures = append(failures, Failure{"conformance", fmt.Sprintf("actor %d (%s) returned at event %d, the model at event %d", actor, op, real.Returned[actor], model.Returned[actor])})
		}
	}
	return failures
}

// Check holds a run of the code under test (head) to the model of main (main) and, where the role
// keeps repository answers apart, to the design's model (design) on one schedule:
//
//   - C-4: no actor waits on anything but GitHub (no join, no wait).
//   - E1-1: every actor sends main's number of requests, in total and one by one.
//   - E1-2: in a worker instance, every request and answer equals main's.
//   - E1-3: where repository answers are kept apart, each repository read carries the design
//     model's validator, the one main's rules leave where nothing is evicted.
//   - E1-4: until either cache first drops an entry for its bound, every request carries main's
//     validator.
//   - E1-5: where repository answers are kept apart, each request of a key outside the map (any
//     other path, a user's scope, the App's) carries the design model's validator: the one the
//     least-recently-used cache leaves under main's rules, so no extra cache hit goes unseen.
//   - C-1: each request GitHub charges head where it answers main's 304 is matched to one
//     occurrence of a named class within its bound, and no request goes without a counterpart in
//     main's; per credential and virtual hour, head's charged requests are at most main's plus
//     the matched ones, and head's total at most main's.
//   - C-2: every actor's answer equals main's. (No answer in E1 can be fresher: both runs compute
//     every answer at the same release.)
//   - C-3: no actor returns at a later step than in main's run.
func Check(s Schedule, head, main, design Run, interpret func(Op, View) string) ([]Failure, Tally) {
	var failures []Failure
	fail := func(check, format string, args ...any) {
		failures = append(failures, Failure{check, fmt.Sprintf(format, args...)})
	}
	tally := Tally{Schedules: 1, Requests: len(head.Requests), Matched: map[string]int{}, Stalls: len(head.Stalls)}
	keeps := s.Config.Role.KeepsRepositories()
	evicted := -1
	for _, step := range []int{main.Evicted, design.Evicted} {
		if step >= 0 && (evicted < 0 || step < evicted) {
			evicted = step
		}
	}
	before := func(step int) bool { return evicted < 0 || step < evicted }
	name := func(actor int) string {
		op, _ := opOf(s, actor)
		return op.String()
	}

	for _, stall := range head.Stalls {
		fail("C-4", "actor %d (%s) neither returned nor held a request at GitHub at event %d: it waits on something other than GitHub",
			stall.Actor, name(stall.Actor), stall.Step)
	}

	counts := func(run Run) map[int]int {
		n := map[int]int{}
		for _, r := range run.Requests {
			n[r.Actor]++
		}
		return n
	}
	headCounts, mainCounts := counts(head), counts(main)
	for _, actor := range actorsOf(s) {
		switch h, m := headCounts[actor], mainCounts[actor]; {
		case h == 0 && m > 0:
			fail("E1-1", "actor %d (%s) sent no request of its own; main's sends %d", actor, name(actor), m)
		case h != m:
			fail("E1-1", "actor %d (%s) sent %d requests, main's sends %d", actor, name(actor), h, m)
		}
	}
	if len(head.Requests) != len(main.Requests) {
		fail("E1-1", "head sent %d requests in all, main's sends %d", len(head.Requests), len(main.Requests))
	}

	mainAt, designAt := index(main), index(design)
	type bucket struct {
		credential string
		hour       int
	}
	headCharged, mainCharged, headTotal, mainTotal, matched := map[bucket]int{}, map[bucket]int{}, map[bucket]int{}, map[bucket]int{}, map[bucket]int{}
	for _, m := range main.Requests {
		b := bucket{m.Credential, m.Hour()}
		mainTotal[b]++
		if m.Charged() {
			mainCharged[b]++
		}
	}
	for _, h := range head.Requests {
		b := bucket{h.Credential, h.Hour()}
		headTotal[b]++
		if h.Charged() {
			headCharged[b]++
		}
		i, paired := mainAt[pairKey{h.Actor, h.Hop}]
		if !paired {
			fail("C-1", "%s has no counterpart in main's requests: unmatched (no class of E1 allows an added request)", h)
			continue
		}
		m := main.Requests[i]
		if !keeps {
			if h.URL != m.URL || h.Accept != m.Accept || h.Validator != m.Validator || h.Credential != m.Credential ||
				h.Status != m.Status || h.Step != m.Step || h.Released != m.Released {
				fail("E1-2", "worker instance: %s at event %d, main's %s at event %d", h, h.Step, m, m.Step)
			}
		}
		if keeps && before(m.Step) && h.Validator != m.Validator {
			fail("E1-4", "%s before any eviction, main's validator %q", h, m.Validator)
		}
		if keeps && m.Repository {
			if j, found := designAt[pairKey{h.Actor, h.Hop}]; found && design.Requests[j].Validator != h.Validator {
				fail("E1-3", "the repository read %s carried validator %q, the map's %q under main's rules", h, h.Validator, design.Requests[j].Validator)
			}
		}
		if keeps && !m.Repository {
			if j, found := designAt[pairKey{h.Actor, h.Hop}]; found && design.Requests[j].Validator != h.Validator {
				fail("E1-5", "%s, a key outside the map, carried validator %q; the least-recently-used cache holds %q under main's rules",
					h, h.Validator, design.Requests[j].Validator)
			}
		}
		if h.Charged() && !m.Charged() {
			if keeps && !before(m.Step) && h.Validator != m.Validator {
				tally.Matched[ClassS2]++
				tally.MaxPerOccurrence = max(tally.MaxPerOccurrence, 1)
				matched[b]++
				continue
			}
			fail("C-1", "%s is charged where main's %s is a 304: unmatched", h, m)
		}
	}
	buckets := map[bucket]bool{}
	for _, set := range []map[bucket]int{headTotal, mainTotal} {
		for b := range set {
			buckets[b] = true
		}
	}
	for _, b := range slices.SortedFunc(maps.Keys(buckets), func(x, y bucket) int {
		if c := strings.Compare(x.credential, y.credential); c != 0 {
			return c
		}
		return x.hour - y.hour
	}) {
		tally.CredentialHours++
		if above := headCharged[b] - mainCharged[b]; above > 0 {
			tally.HeadAboveMain++
			tally.MostAbove = max(tally.MostAbove, above)
		}
		if headCharged[b] > mainCharged[b]+matched[b] || headTotal[b] > mainTotal[b] {
			fail("C-1", "hour %d credential %s: head charged %d total %d, main charged %d total %d; matched %s %d",
				b.hour, b.credential, headCharged[b], headTotal[b], mainCharged[b], mainTotal[b], ClassS2, matched[b])
		}
	}

	for _, actor := range actorsOf(s) {
		op, _ := opOf(s, actor)
		view, found := main.Views[actor]
		if !found {
			continue
		}
		want := interpret(op, view)
		got, returned := head.Verdicts[actor]
		if !returned {
			fail("C-2", "actor %d (%s) never answered; main's answered %s", actor, op, want)
			continue
		}
		if got != want {
			fail("C-2", "actor %d (%s) answered %s, main's %s", actor, op, got, want)
		}
		if h, m := head.Returned[actor], main.Returned[actor]; h > m {
			fail("C-3", "actor %d (%s) returned at event %d, main's at event %d", actor, op, h, m)
		}
	}
	return failures, tally
}

// Statuses is each actor's status sequence on the wire, one status per request, as "200,304".
func Statuses(run Run) map[int]string {
	sequences := map[int][]string{}
	for _, r := range run.Requests {
		sequences[r.Actor] = append(sequences[r.Actor], fmt.Sprint(r.Status))
	}
	statuses := map[int]string{}
	for actor, sequence := range sequences {
		statuses[actor] = strings.Join(sequence, ",")
	}
	return statuses
}

// Counts is charged/total per credential, as "installation:7 5/6".
func Counts(run Run) map[string]string {
	charged, total := map[string]int{}, map[string]int{}
	for _, r := range run.Requests {
		total[r.Credential]++
		if r.Charged() {
			charged[r.Credential]++
		}
	}
	counts := map[string]string{}
	for credential, n := range total {
		counts[credential] = fmt.Sprintf("%d/%d", charged[credential], n)
	}
	return counts
}

// Table is head's and main's requests side by side, one line per request, in the order main sent
// them, for a failing schedule's report.
func Table(head, main Run) string {
	var b strings.Builder
	headAt := index(head)
	fmt.Fprintf(&b, "%-6s %-6s %-100s | %s\n", "event", "vt", "main", "head")
	for _, m := range main.Requests {
		h := "(no request)"
		if i, found := headAt[pairKey{m.Actor, m.Hop}]; found {
			h = head.Requests[i].String()
		}
		fmt.Fprintf(&b, "%-6d vt=%-6s %-100s | %s\n", m.Step, fmt.Sprintf("%gs", m.VT.Seconds()), m.String(), h)
	}
	mainAt := index(main)
	for _, h := range head.Requests {
		if _, found := mainAt[pairKey{h.Actor, h.Hop}]; !found {
			fmt.Fprintf(&b, "%-6d vt=%-6s %-100s | %s\n", h.Step, fmt.Sprintf("%gs", h.VT.Seconds()), "(no request)", h.String())
		}
	}
	return b.String()
}
