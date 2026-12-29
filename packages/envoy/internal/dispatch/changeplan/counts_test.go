package changeplan

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
)

// world is a generated request with the truth that a perfect judgment would give: which agents the
// request asks to message, and what the words of each comment or message speak of. Its Decide answers
// from that truth the questions it decides, and leaves the others to scripted.
type world struct {
	scripted
	asked   []string
	speaks  map[string][]string
	stale   map[string]bool
	batches *[][]string
}

var (
	itemRef = regexp.MustCompile("`items\\.([^`]+)`")
	lineRef = regexp.MustCompile("`left_out\\.(L[0-9]+)`")
)

func (w world) Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	*w.batches = append(*w.batches, slices.Sorted(maps.Keys(questions)))
	found, err := w.scripted.Decide(ctx, state, questions)
	if err != nil {
		return nil, err
	}
	var shown struct {
		LeftOut map[string]string          `json:"left_out"`
		Picked  map[string]json.RawMessage `json:"picked_agents"`
	}
	_ = json.Unmarshal(state, &shown)
	closedLine := func(names ...string) bool {
		return slices.ContainsFunc(names, func(name string) bool { return strings.Contains(shown.LeftOut[name], "is closed") })
	}
	for id, question := range questions {
		parts := strings.Split(id, ":")
		var yes bool
		switch {
		case parts[0] == "after" && len(parts) == 5:
			yes = slices.Contains(w.speaks[parts[1]+":"+parts[2]], parts[3]+":"+parts[4])
		case parts[0] == "follows":
			refs := itemRef.FindAllStringSubmatch(question.Instructions, -1)
			yes = slices.ContainsFunc(refs[1:], func(ref []string) bool { return slices.Contains(w.speaks[parts[1]+":"+parts[2]], ref[1]) })
		case parts[0] == "gone" && len(parts) == 4:
			yes = w.stale[parts[1]+":"+parts[2]] && closedLine(parts[3])
		case parts[0] == "gone" && len(parts) == 3:
			var names []string
			for _, ref := range lineRef.FindAllStringSubmatch(question.Instructions, -1) {
				names = append(names, ref[1])
			}
			yes = w.stale[parts[1]+":"+parts[2]] && closedLine(names...)
		case id == "another":
			yes = slices.ContainsFunc(w.asked, func(agent string) bool { _, picked := shown.Picked[agent]; return !picked })
		default:
			continue
		}
		decision := found[id]
		decision.Noul = 0
		if yes {
			decision.Noul = 1
		}
		found[id] = decision
	}
	return found, nil
}

// generated is one request of the property test: the world that judges it, and the comments and
// messages it asks for, each by its item id and the name a line gives it.
type generated struct {
	name    string
	world   world
	request Request
	items   map[string]string
	issueOf map[string]string
}

// Whatever the number of agents, of issues whose agents the bar reads, of comments, or of questions
// of what waits for what, everything a request asks for ends as a row, a question, or a line that
// says why not, and that reason is true. A comment or message is left out exactly when its words
// speak of something left out; and when the bar weighed what waits for what, one that speaks of
// another, which does not speak of it back, waits for its row.
func TestEverythingAskedForIsARowAQuestionOrALine(t *testing.T) {
	t.Parallel()
	var cases []generated
	for seed := uint64(1); seed <= 3; seed++ {
		random := rand.New(rand.NewPCG(seed, 1588))
		for _, count := range []int{1, 40, 41, 80, 81, 120, 121} {
			cases = append(cases, roles(random, seed, count))
		}
		for _, count := range []int{1, 20, 21, 40, 41} {
			cases = append(cases, onIssues(seed, count))
		}
		for _, count := range []int{1, 40, 41} {
			cases = append(cases, commentsOn(random, seed, count))
		}
		for _, past := range []bool{false, true} {
			cases = append(cases, nearTheLimit(random, seed, past))
		}
		for _, count := range []int{3, 5, 8} {
			cases = append(cases, rings(random, seed, count))
		}
	}
	for _, g := range cases {
		within(t, 5*time.Second, func() { check(t, g) })
	}
}

// within fails the test when run does not end in the time given, so a planner that loops forever
// fails at once instead of at the test binary's deadline. run may report only with t.Errorf.
func within(t *testing.T, limit time.Duration, run func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		run()
	}()
	select {
	case <-done:
	case <-time.After(limit):
		t.Fatalf("still running after %s", limit)
	}
}

// Whatever waits for what, inNeededOrder ends in time and places every item; a wait that is not
// part of a ring stays and is kept in the order, and only waits inside a ring are cut.
func TestTheOrderPlacesEveryItemAndCutsOnlyRings(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(7, 1588))
	reaches := func(graph map[string][]string, from, to string) bool {
		seen, next := map[string]bool{from: true}, []string{from}
		for len(next) != 0 {
			id := next[0]
			next = next[1:]
			for _, other := range graph[id] {
				if other == to {
					return true
				}
				if !seen[other] {
					seen[other] = true
					next = append(next, other)
				}
			}
		}
		return false
	}
	for round := range 400 {
		count, chance := 1+random.IntN(12), random.Float64()*0.5
		picked := make([]chosen, count)
		for at := range picked {
			picked[at] = chosen{&actions[0], target{id: fmt.Sprintf("DEMO-%d", at+1)}}
		}
		before, waits := map[string][]string{}, map[string][]string{}
		for _, c := range picked {
			for _, other := range picked {
				if other.id() != c.id() && random.Float64() < chance {
					before[c.id()] = append(before[c.id()], other.id())
				}
			}
			waits[c.id()] = slices.Clone(before[c.id()])
		}
		var ordered, stuck []chosen
		within(t, time.Second, func() { ordered, stuck = inNeededOrder(picked, waits) })
		if len(stuck) != 0 || len(ordered) != count {
			t.Fatalf("round %d: placed %d of %d, %d stuck; waits %q", round, len(ordered), count, len(stuck), before)
		}
		at := map[string]int{}
		for position, c := range ordered {
			at[c.id()] = position
		}
		for item, others := range before {
			for _, other := range others {
				kept := slices.Contains(waits[item], other)
				if !kept && !reaches(before, other, item) {
					t.Errorf("round %d: %s lost its wait for %s, which does not wait for it back; waits %q", round, item, other, before)
				}
				if kept && at[other] > at[item] {
					t.Errorf("round %d: %s comes before %s, which it waits for; waits %q", round, item, other, before)
				}
			}
		}
	}
}

func roles(random *rand.Rand, seed uint64, count int) generated {
	reviewers := random.IntN(count + 1)
	var agents []Agent
	for n := 1; n <= count; n++ {
		if n <= reviewers {
			agents = append(agents, Agent{ID: fmt.Sprintf("session-rev-%03d", n), Title: fmt.Sprintf("Reviewer %d", n), Role: "reviewer", State: "live"})
		} else {
			agents = append(agents, Agent{ID: fmt.Sprintf("session-impl-%03d", n), Title: fmt.Sprintf("Implementer %d", n), Role: "implementer", State: "live"})
		}
	}
	var asked []Agent
	switch {
	case reviewers > 0 && reviewers < count && random.IntN(3) != 0:
		asked = []Agent{agents[random.IntN(reviewers)], agents[reviewers+random.IntN(count-reviewers)]}
	default:
		asked = []Agent{agents[random.IntN(count)]}
	}
	var said []string
	for _, agent := range asked {
		said = append(said, "the "+agent.Role)
	}
	g := generated{name: fmt.Sprintf("seed %d, %d agents, %d reviewers, %d asked", seed, count, reviewers, len(asked)),
		request: Request{Words: "tell " + strings.Join(said, " and ") + " that the build is green", Project: "DEMO"},
		items:   map[string]string{}, issueOf: map[string]string{}}
	g.world = newWorld(scripted{issues: board(demo("DEMO-3", nil)), agents: map[string][]Agent{"": agents}}, "op:send")
	for _, agent := range asked {
		g.asks("send:"+agent.ID, "the message to "+agent.Title, "")
		g.world.asked = append(g.world.asked, agent.ID)
	}
	return g
}

func onIssues(seed uint64, count int) generated {
	var issues []Issue
	var keys []string
	agents := map[string][]Agent{}
	g := generated{name: fmt.Sprintf("seed %d, agents on %d issues", seed, count), items: map[string]string{}, issueOf: map[string]string{}}
	g.world = newWorld(scripted{}, "op:send", "unread")
	for n := 1; n <= count; n++ {
		key := fmt.Sprintf("DEMO-%d", n)
		issues, keys = append(issues, demo(key, nil)), append(keys, key)
		agent := Agent{ID: fmt.Sprintf("session-on-%02d", n), Title: "Agent of " + key, Role: "implementer", State: "live", Issues: []string{key}}
		agents[key], agents[""] = []Agent{agent}, append(agents[""], agent)
		g.asks("send:"+agent.ID, "the message to "+agent.Title, key)
		g.world.yes["on:send:"+agent.ID+":"+key] = true
	}
	g.world.issues, g.world.agents = board(issues...), agents
	g.request = Request{Words: "tell the agents on " + strings.Join(keys, ", ") + " to stop", Project: "DEMO"}
	return g
}

func commentsOn(random *rand.Rand, seed uint64, count int) generated {
	var issues []Issue
	var keys []string
	g := generated{name: fmt.Sprintf("seed %d, %d comments", seed, count), items: map[string]string{}, issueOf: map[string]string{}}
	g.world = newWorld(scripted{}, "op:comment")
	for n := 1; n <= count; n++ {
		key := fmt.Sprintf("DEMO-%d", n)
		issues, keys = append(issues, demo(key, nil)), append(keys, key)
		g.asks("comment:"+key, "the comment on "+key, key)
	}
	g.world.issues = board(issues...)
	g.speakAtRandom(random, 0.1)
	g.request = Request{Words: "comment on " + strings.Join(keys, ", ") + " that the tests wait", Project: "DEMO"}
	return g
}

// nearTheLimit asks for comments on DEMO-1 to DEMO-10 and P1 on DEMO-1, DEMO-11 and DEMO-12, with
// DEMO-1 closed, and the comments on DEMO-2 to DEMO-10 naming DEMO-1: 90 questions of one comment
// after another, 20 of the P1 rows, 10 of the line about DEMO-1, so 120 in all. Past the limit,
// DEMO-3 gets P1 too and the comment on DEMO-2 names it, for one question more.
func nearTheLimit(random *rand.Rand, seed uint64, past bool) generated {
	closed := func(i *Issue) { i.Status = "done" }
	issues := []Issue{demo("DEMO-1", closed)}
	g := generated{name: fmt.Sprintf("seed %d, 120 questions of what waits for what", seed), items: map[string]string{}, issueOf: map[string]string{}}
	g.world = newWorld(scripted{}, "op:priority", "only:priority", "op:comment", "only:comment")
	keys, p1 := []string{"DEMO-1"}, []string{"DEMO-1", "DEMO-11", "DEMO-12"}
	if past {
		g.name = fmt.Sprintf("seed %d, 121 questions of what waits for what", seed)
		p1 = append(p1, "DEMO-3")
	}
	for n := 2; n <= 12; n++ {
		issues = append(issues, demo(fmt.Sprintf("DEMO-%d", n), nil))
	}
	g.world.issues = board(issues...)
	var bodies []string
	for n := 1; n <= 10; n++ {
		key := fmt.Sprintf("DEMO-%d", n)
		if n > 1 {
			keys = append(keys, key)
		}
		g.asks("comment:"+key, "the comment on "+key, key)
		body := "This is P1 now."
		switch {
		case n == 2 && past:
			body = "Like DEMO-1 and DEMO-3, this is P1 now."
		case n > 1:
			body = "Like DEMO-1, this is P1 now."
		}
		bodies = append(bodies, `{"id":"comment:`+key+`","body":"`+body+`"}`)
		g.world.stale["comment:"+key] = n == 1 || random.Float64() < 0.2
	}
	for _, key := range p1 {
		g.world.choices["priority:"+key] = "1"
	}
	g.world.bodies = `{"items":[` + strings.Join(bodies, ",") + `]}`
	g.speakAtRandom(random, 0.1)
	g.request = Request{Words: "make " + strings.Join(p1, ", ") + " P1 and comment on " + strings.Join(keys, ", ") + " that they are P1 like DEMO-1", Project: "DEMO"}
	return g
}

// rings asks for comments on DEMO-1 to DEMO-n and P1 on DEMO-1, which is closed, with words that
// often speak of each other, so that rings of waits form beside comments outside them.
func rings(random *rand.Rand, seed uint64, count int) generated {
	closed := func(i *Issue) { i.Status = "done" }
	issues := []Issue{demo("DEMO-1", closed)}
	keys := []string{"DEMO-1"}
	g := generated{name: fmt.Sprintf("seed %d, %d comments that speak of each other", seed, count), items: map[string]string{}, issueOf: map[string]string{}}
	g.world = newWorld(scripted{}, "op:priority", "only:priority", "op:comment", "only:comment")
	g.world.choices["priority:DEMO-1"] = "1"
	g.asks("comment:DEMO-1", "the comment on DEMO-1", "DEMO-1")
	for n := 2; n <= count; n++ {
		key := fmt.Sprintf("DEMO-%d", n)
		issues, keys = append(issues, demo(key, nil)), append(keys, key)
		g.asks("comment:"+key, "the comment on "+key, key)
	}
	g.world.issues = board(issues...)
	g.world.stale["comment:DEMO-1"] = random.IntN(2) == 0
	g.speakAtRandom(random, 0.3)
	g.request = Request{Words: "make DEMO-1 P1 and comment on " + strings.Join(keys, ", ") + " that they go together", Project: "DEMO"}
	return g
}

func newWorld(base scripted, yes ...string) world {
	base.yes, base.choices = yesTo(yes...), map[string]string{}
	return world{scripted: base, speaks: map[string][]string{}, stale: map[string]bool{}, batches: &[][]string{}}
}

// asks adds a comment or message that the request asks for: the judgment picks it, and the writer
// writes its words.
func (g *generated) asks(id, name, issue string) {
	g.items[id], g.issueOf[id] = name, issue
	g.world.yes["pick:"+id] = true
	if strings.HasPrefix(id, "send:") {
		g.world.choices["val:"+id+":delivery"] = "aside"
	}
	if g.world.bodies == "" || strings.HasSuffix(g.world.bodies, "]}") && !strings.Contains(g.world.bodies, `"`+id+`"`) {
		var items []string
		if g.world.bodies != "" {
			items = append(items, strings.TrimSuffix(strings.TrimPrefix(g.world.bodies, `{"items":[`), "]}"))
		}
		g.world.bodies = `{"items":[` + strings.Join(append(items, `{"id":"`+id+`","body":"Said."}`), ",") + `]}`
	}
}

func (g *generated) speakAtRandom(random *rand.Rand, chance float64) {
	ids := slices.Sorted(maps.Keys(g.items))
	for _, item := range ids {
		for _, other := range ids {
			if other != item && random.Float64() < chance {
				g.world.speaks[item] = append(g.world.speaks[item], other)
			}
		}
	}
}

func check(t *testing.T, g generated) {
	t.Helper()
	var notes []string
	g.world.notes = &notes
	*g.world.batches = nil
	outcome, err := Plan(t.Context(), g.world, g.request)
	if err != nil {
		t.Errorf("%s: %v", g.name, err)
		return
	}
	if outcome.Proposal == nil {
		if outcome.Question == "" {
			t.Errorf("%s: neither a plan nor a question", g.name)
		}
		return
	}
	row := map[string]int{}
	for at, change := range outcome.Proposal.Changes {
		var arguments struct {
			Issue, Session string
			Sessions       []string
		}
		_ = json.Unmarshal(change.Arguments, &arguments)
		switch change.Tool {
		case "dispatch_comment":
			row["comment:"+arguments.Issue] = at
		case "dispatch_send_to_agent":
			// One row carries the same words to several agents at once: it answers for each of them.
			for _, session := range arguments.Sessions {
				row["send:"+session] = at
			}
			if arguments.Session != "" {
				row["send:"+arguments.Session] = at
			}
		}
	}
	gone := map[string]string{}
	for _, note := range notes {
		for id, name := range g.items {
			if reason, found := strings.CutPrefix(note, "Left out: "+name+", since "); found {
				gone[id] = reason
			}
		}
	}
	readLine := slices.IndexFunc(notes, func(note string) bool { return strings.HasPrefix(note, "Left out: messages to the agents on ") })
	for id, name := range g.items {
		_, planned := row[id]
		_, dropped := gone[id]
		unread := readLine >= 0 && (strings.Contains(notes[readLine], g.issueOf[id]+" ") || strings.Contains(notes[readLine], g.issueOf[id]+";") || strings.Contains(notes[readLine], " more;"))
		if !planned && !dropped && !unread {
			t.Errorf("%s: %s is neither a row nor a line; rows %d, notes %q", g.name, name, len(row), notes)
		}
	}
	// The truth: an item is left out exactly when its words speak of the closed issue's change, or of
	// an item that is left out.
	out := map[string]bool{}
	for more := true; more; {
		more = false
		for id := range g.items {
			if !out[id] && (g.world.stale[id] || slices.ContainsFunc(g.world.speaks[id], func(other string) bool { return out[other] })) {
				out[id], more = true, true
			}
		}
	}
	for id, name := range g.items {
		reason, dropped := gone[id]
		if dropped != out[id] {
			t.Errorf("%s: %s left out: %t (%q); want %t", g.name, name, dropped, reason, out[id])
			continue
		}
		if !dropped {
			continue
		}
		if strings.Contains(reason, "is closed") || strings.Contains(reason, "a part of your request") {
			if !g.world.stale[id] {
				t.Errorf("%s: %s left out since %q; but its words do not speak of the closed issue", g.name, name, reason)
			}
			continue
		}
		if !slices.ContainsFunc(g.world.speaks[id], func(other string) bool { return out[other] && strings.Contains(reason, g.items[other]) }) {
			t.Errorf("%s: %s left out since %q; but its words speak of no such left-out item (%q)", g.name, name, reason, g.world.speaks[id])
		}
	}
	judged := slices.ContainsFunc(*g.world.batches, func(batch []string) bool {
		return slices.ContainsFunc(batch, func(id string) bool { return strings.HasPrefix(id, "after:") })
	})
	if strings.Contains(g.name, "120 questions") != judged && strings.Contains(g.name, "questions of what waits") {
		t.Errorf("%s: the bar weighed what waits for what one item at a time: %t", g.name, judged)
	}
	if !judged {
		return
	}
	reaches := func(from, to string) bool {
		seen, next := map[string]bool{from: true}, []string{from}
		for len(next) != 0 {
			id := next[0]
			next = next[1:]
			for _, other := range g.world.speaks[id] {
				if other == to {
					return true
				}
				if !seen[other] {
					seen[other] = true
					next = append(next, other)
				}
			}
		}
		return false
	}
	for id, at := range row {
		for _, other := range g.world.speaks[id] {
			if before, posted := row[other]; posted && !reaches(other, id) && !slices.Contains(outcome.Proposal.Changes[at].Needs, before) {
				t.Errorf("%s: %s speaks of %s, which does not speak of it back, but does not wait for its row: needs %v", g.name, g.items[id], g.items[other], outcome.Proposal.Changes[at].Needs)
			}
		}
	}
}
