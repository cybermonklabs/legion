package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
)

// loadgen effects -step <dir> reads what a run did and judges the six effects the replay must have
// no fault of (Part D of dispatch://INFRA-7159's plan): every acknowledged write the run logged is
// in the database exactly once (effects.lost, effects.doubled); the issue numbers it created are
// dense and unique per project (effects.number_gaps); no blocked_by cycle crosses projects
// (effects.cross_project_cycles); and each live subscriber got each owner's events, in owner order
// (effects.missed_frames, effects.out_of_order). Each is a gated measure of the report, 0 to pass.

// effectsInputFile is the file loadgen run writes into a step directory for the judge and
// loadgen effects to read: the run's own record of what it did, with the database counts the run
// (or loadgen effects) read back for each acknowledged write.
const effectsInputFile = "effects.json"

// effectsInput is a run's record of what the judge checks: its acknowledged writes with how many
// rows the database holds of each, the issue numbers it created, the blocked_by links it created,
// and the marked frames each live subscriber was owed and got.
type effectsInput struct {
	Writes      []effectsWrite      `json:"writes"`
	Numbers     []effectsNumber     `json:"numbers"`
	Links       []effectsLink       `json:"links"`
	Subscribers []effectsSubscriber `json:"subscribers"`
}

// effectsWrite is one acknowledged write the run logged: its kind and the identity the database
// holds it by (the created id, the version id, or the request key), and DBCount, how many rows the
// database holds of that identity. A write the database holds no row of is lost; one it holds more
// than one row of is doubled.
type effectsWrite struct {
	Kind    string `json:"kind"`
	Ref     string `json:"ref"`
	Project string `json:"project"`
	DBCount int    `json:"db_count"`
}

// effectsNumber is one issue number the run created, by its project. The numbers of a project must
// be unique and dense: a project whose created numbers skip one, or hold one twice, is a gap.
type effectsNumber struct {
	Project string `json:"project"`
	Number  int    `json:"number"`
}

// effectsLink is one blocked_by edge the run created, from one issue to the issue it is blocked by,
// each by its project and key. A cycle of these that visits more than one project is a
// cross-project cycle.
type effectsLink struct {
	FromProject string `json:"from_project"`
	FromKey     string `json:"from_key"`
	ToProject   string `json:"to_project"`
	ToKey       string `json:"to_key"`
}

// effectsSubscriber is one live subscriber's frames: Owed is, per owner, the event seqs it should
// have received, in the owner's order (increasing); Got is, per owner, the seqs it received, in the
// order it received them. A seq owed and not got is a missed frame; a got owner whose seqs are not
// increasing is out of order.
type effectsSubscriber struct {
	Name string             `json:"name"`
	Owed map[string][]int64 `json:"owed"`
	Got  map[string][]int64 `json:"got"`
}

// evaluateEffects is the six gated effects measures of input.
func evaluateEffects(input effectsInput) []measure {
	lost, doubled := 0, 0
	for _, w := range input.Writes {
		switch {
		case w.DBCount == 0:
			lost++
		case w.DBCount > 1:
			doubled += w.DBCount - 1
		}
	}
	return []measure{
		effectsMeasure(measureEffectsLost, lost),
		effectsMeasure(measureEffectsDoubled, doubled),
		effectsMeasure(measureEffectsGaps, numberGaps(input.Numbers)),
		effectsMeasure(measureEffectsCycles, crossProjectCycles(input.Links)),
		effectsMeasure(measureEffectsOrder, outOfOrderOwners(input.Subscribers)),
		effectsMeasure(measureEffectsMissed, missedFrames(input.Subscribers)),
	}
}

// effectsMeasure is one effects measure: a gated count held at 0, a pass at 0 and a fail above.
func effectsMeasure(id string, count int) measure {
	value := float64(count)
	limit := 0.0
	state := measurePass
	if count > 0 {
		state = measureFail
	}
	return measure{ID: id, Value: &value, Unit: unitCount, Limit: &limit, Comparison: compareAtMost, Gated: true, State: state}
}

// numberGaps is how many issue numbers a project's created numbers skip or repeat: per project,
// the duplicates plus the missing numbers between the lowest and the highest created, so a dense
// unique run has 0.
func numberGaps(numbers []effectsNumber) int {
	byProject := map[string][]int{}
	for _, n := range numbers {
		byProject[n.Project] = append(byProject[n.Project], n.Number)
	}
	gaps := 0
	for _, nums := range byProject {
		slices.Sort(nums)
		for i := 1; i < len(nums); i++ {
			switch d := nums[i] - nums[i-1]; {
			case d == 0:
				gaps++ // a repeated number
			case d > 1:
				gaps += d - 1 // the missing numbers between two created ones
			}
		}
	}
	return gaps
}

// crossProjectCycles is how many blocked_by cycles visit more than one project. The links are a
// directed graph of issues (project:key); a strongly connected component of more than one node, or
// a self-loop, that holds nodes of more than one project is a cross-project cycle.
func crossProjectCycles(links []effectsLink) int {
	type node struct{ project, key string }
	id := func(p, k string) node { return node{p, k} }
	adj := map[node][]node{}
	nodes := map[node]bool{}
	for _, l := range links {
		from, to := id(l.FromProject, l.FromKey), id(l.ToProject, l.ToKey)
		adj[from] = append(adj[from], to)
		nodes[from] = true
		nodes[to] = true
	}
	// Tarjan's strongly connected components.
	var order []node
	for n := range nodes {
		order = append(order, n)
	}
	sort.Slice(order, func(i, j int) bool {
		if order[i].project != order[j].project {
			return order[i].project < order[j].project
		}
		return order[i].key < order[j].key
	})
	index := map[node]int{}
	low := map[node]int{}
	onStack := map[node]bool{}
	var stack []node
	next := 0
	cycles := 0
	var strongconnect func(v node)
	strongconnect = func(v node) {
		index[v] = next
		low[v] = next
		next++
		stack = append(stack, v)
		onStack[v] = true
		for _, w := range adj[v] {
			if _, seen := index[w]; !seen {
				strongconnect(w)
				low[v] = min(low[v], low[w])
			} else if onStack[w] {
				low[v] = min(low[v], index[w])
			}
		}
		if low[v] == index[v] {
			var component []node
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				onStack[w] = false
				component = append(component, w)
				if w == v {
					break
				}
			}
			// A component is a cycle when it has more than one node, or one node with an edge to
			// itself. It is cross-project when its nodes are of more than one project.
			selfLoop := false
			for _, w := range adj[v] {
				if w == v {
					selfLoop = true
				}
			}
			projects := map[string]bool{}
			for _, n := range component {
				projects[n.project] = true
			}
			if (len(component) > 1 || selfLoop) && len(projects) > 1 {
				cycles++
			}
		}
	}
	for _, n := range order {
		if _, seen := index[n]; !seen {
			strongconnect(n)
		}
	}
	return cycles
}

// The gap, cycle and frame checks are pure so the six tests judge them without a database; loadgen
// effects fills effectsInput from the step and the server.

// outOfOrderOwners is how many (subscriber, owner) pairs received their owner's events out of the
// owner's order: the seqs the subscriber got of an owner are not in increasing order.
func outOfOrderOwners(subs []effectsSubscriber) int {
	out := 0
	for _, s := range subs {
		for _, got := range s.Got {
			if !slices.IsSorted(got) {
				out++
			}
		}
	}
	return out
}

// missedFrames is how many owed frames a subscriber did not get: per subscriber and owner, the
// owed seqs the got seqs do not hold.
func missedFrames(subs []effectsSubscriber) int {
	missed := 0
	for _, s := range subs {
		for owner, owed := range s.Owed {
			got := map[int64]bool{}
			for _, g := range s.Got[owner] {
				got[g] = true
			}
			for _, seq := range owed {
				if !got[seq] {
					missed++
				}
			}
		}
	}
	return missed
}

func runEffects(args []string) error {
	fs := flag.NewFlagSet("effects", flag.ExitOnError)
	step := fs.String("step", "", "the step directory whose "+effectsInputFile+" the run wrote (required)")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: loadgen effects -step <step dir>")
		fmt.Fprintln(fs.Output(), "Judges the run's six effects from the step's "+effectsInputFile+" and prints each gated measure.")
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *step == "":
		return errors.New("-step is required: the step directory the run wrote " + effectsInputFile + " into")
	}
	b, err := os.ReadFile(filepath.Join(*step, effectsInputFile))
	if err != nil {
		return fmt.Errorf("the run's effects record: %w", err)
	}
	var input effectsInput
	if err := json.Unmarshal(b, &input); err != nil {
		return fmt.Errorf("%s is not %s: %w", filepath.Join(*step, effectsInputFile), effectsInputFile, err)
	}
	measures := evaluateEffects(input)
	log := newLogger("effects")
	for _, m := range measures {
		log.Printf("%s = %g (%s)", m.ID, *m.Value, m.State)
	}
	if code, named := reportExit(measures); code != exitAllPass {
		return fmt.Errorf("the run has a fault: %v", named)
	}
	return nil
}
