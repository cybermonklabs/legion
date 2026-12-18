package deliveryrank

import "fmt"

// RankInputUnread is an existing issue whose recorded source facts cannot determine its rank.
// Only RankEach returns it; the SQL loaders keep their live refusal codes unchanged.
const RankInputUnread = "RANK_INPUT_UNREAD"

const inputUnreadReason = "one or more delivery rank source facts were not recorded"

// Fact holds an issue's recorded source facts, never a derived effective rank. Own.Issue must
// equal its map key. Own.Project, Own.Board and Own.CreatedAt must be recorded, and Status is the
// recorded status: "done" cuts dependency edges at either end. An empty status or zero creation
// time is unknown, not an unfinished issue or a tie-breaking time.
//
// BlockedBy names this issue's prerequisites. A non-nil slice is the complete recorded link set;
// an empty slice records no prerequisites, while nil means that the links are unknown. Unread
// marks any other missing source facts. Known status and links still bound where an unread
// issue could lend rank. Unknown links on a possibly unfinished issue can affect every
// unfinished issue, since any of them could be one of its prerequisites.
//
// The facts map is the complete issue set for the recorded decision. An absent entry means no
// such issue exists; an existing issue with missing facts must retain an entry with Own.Issue
// set and the missing fields or Unread marked. Private lenders participate even when the
// visibility rule does not cover them, as they do in LoadEach.
type Fact struct {
	Own       Base
	Status    string
	BlockedBy []string
	Unread    string
}

// RankEach resolves recorded facts without I/O, using LoadEach's unfinished-link wiring and
// transitive resolver. It applies the same candidate and closure bounds, private requested-key
// visibility, per-key fallback after combined closure overflow, cycle refusal and source order.
// A missing or hidden requested key is RankInputMissing; unknown source facts instead produce
// RankInputUnread for every affected key. It neither mutates facts nor accepts effective ranks.
// The caller validates key syntax and uniqueness. A fact whose Own.Issue differs from its map
// key is a caller error. A nil visibility rule covers public requested keys only.
func RankEach(keys []string, facts map[string]Fact, visible func(project string, private bool) bool) (Each, error) {
	return rankEach(keys, facts, visible, MaxClosure)
}

func rankEach(keys []string, facts map[string]Fact, visible func(string, bool) bool, closureLimit int) (Each, error) {
	if len(keys) > MaxCandidates {
		return Each{}, ErrTooManyCandidates
	}
	each := Each{Ranked: make(map[string]Ranked, len(keys)), Unread: map[string]Unread{}}
	found := make([]string, 0, len(keys))
	for _, key := range keys {
		if fact, ok := facts[key]; ok && covers(fact.Own.Project, fact.Own.Private, visible) {
			found = append(found, key)
		} else {
			each.Unread[key] = Unread{Code: RankInputMissing, Reason: "the issue was not found"}
		}
	}
	if len(found) == 0 {
		return each, nil
	}
	inputs := make(map[string]*rankInput, len(facts))
	links := make(map[string][]string, len(facts))
	unknownLinks := false
	for key, fact := range facts {
		if fact.Own.Issue != key {
			return Each{}, fmt.Errorf("delivery rank fact key %q does not match its issue %q", key, fact.Own.Issue)
		}
		inputs[key] = &rankInput{
			base:   fact.Own,
			status: fact.Status,
			unread: fact.Unread != "" || fact.Own.Project == "" || fact.Own.Board == "" ||
				fact.Own.CreatedAt.IsZero() || fact.Status == "" || fact.BlockedBy == nil,
		}
		links[key] = fact.BlockedBy
		if fact.Status != "done" && fact.BlockedBy == nil {
			unknownLinks = true
		}
	}
	wireInputs(inputs, links)
	if unknownLinks {
		for _, input := range inputs {
			if input.status != "done" {
				input.unread = true
			}
		}
	}
	add := func(keys []string) {
		each.add(keys, resolveInputs(keys, inputs))
		for _, key := range keys {
			if inputs[key].unread {
				each.Unread[key] = Unread{Code: RankInputUnread, Reason: inputUnreadReason}
			}
		}
	}
	if inputClosure(found, inputs, closureLimit) == nil {
		add(found)
		return each, nil
	}
	for _, key := range found {
		one := []string{key}
		if refusal := inputClosure(one, inputs, closureLimit); refusal != nil {
			each.Unread[key] = *refusal
		} else {
			add(one)
		}
	}
	return each, nil
}

// inputClosure is the in-memory counterpart of readClosure's bounded SQL predicate: it counts
// only reached dependents, including a requested key if a dependency path reaches it again.
func inputClosure(keys []string, inputs map[string]*rankInput, limit int) *Unread {
	seen := make(map[*rankInput]bool)
	pending := make([]*rankInput, 0, len(keys))
	for _, key := range keys {
		pending = append(pending, inputs[key])
	}
	for len(pending) != 0 {
		input := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		for _, lender := range input.lenders {
			if !seen[lender] {
				seen[lender] = true
				if len(seen) > limit {
					return &Unread{Code: RankBound, Reason: closureBoundReason}
				}
				pending = append(pending, lender)
			}
		}
	}
	return nil
}

// wireInputs reverses each unfinished dependent's prerequisites into the graph the resolver and
// explanations share. Both ends must be unfinished. Missing inputs are outside this read's set.
func wireInputs(inputs map[string]*rankInput, links map[string][]string) {
	for dependent, prerequisites := range links {
		lender := inputs[dependent]
		if lender.status == "done" {
			continue
		}
		for _, key := range prerequisites {
			if prerequisite := inputs[key]; prerequisite != nil && prerequisite.status != "done" {
				prerequisite.lenders = append(prerequisite.lenders, lender)
			}
		}
	}
}

func resolveInputs(keys []string, inputs map[string]*rankInput) map[string]Ranked {
	ranked := make(map[string]Ranked, len(keys))
	for _, key := range keys {
		// A failed resolve leaves visiting set only on inputs that reach the cycle or unread
		// source, so a later key reaching one fails too, and every other key resolves.
		if input := inputs[key]; input.resolve() {
			ranked[key] = Ranked{Own: input.base, Effective: input.effective}
		}
	}
	return ranked
}

type rankInput struct {
	base      Base
	status    string
	lenders   []*rankInput // The unfinished issues blocked by this one.
	effective Base
	resolved  bool
	visiting  bool // Reaching an issue still being resolved means there is a cycle.
	unread    bool // Raw source facts, or a lender's source facts, are unknown.
}

// resolve sets the effective rank: the highest of the input's own rank and each lender's
// effective rank, so a rank passes through every unfinished link of a chain.
func (input *rankInput) resolve() bool {
	if input.unread {
		return false
	}
	if input.resolved {
		return true
	}
	if input.visiting {
		return false
	}
	input.visiting = true
	effective := input.base
	for _, lender := range input.lenders {
		if !lender.resolve() {
			input.unread = lender.unread
			return false
		}
		effective = Highest(effective, lender.effective)
	}
	input.effective, input.resolved, input.visiting = effective, true, false
	return true
}
