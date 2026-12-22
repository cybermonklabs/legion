package store

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

// subjectIndex indexes the cached interests' topic patterns by subject token, one tree per machine
// id and, beside them, one tree of every machine's keys, so a subject is matched against a
// machine's interests, or against every machine's, in time that follows the subject's tokens and
// the patterns that share them rather than every cached interest or the number of machines. Its
// wildcard rules are routing.Match's: a "*" token matches any one token, a ">" token matches one or
// more remaining tokens (and ends the pattern, whatever follows it), and tokens split on every ".",
// an empty token included. Registry holds it under its mu and keeps it in step with its cache.
//
// A subject of a kind of GitHub's lane a subscriber gets only by naming it, any subject under the
// CI kind (a CI delivery's copy among them) or an Event Streams event
// (contracts.IsGithubNamedOnlySubject), is matched only by a pattern of GitHub's lane that names its
// kind, ci or stream, in the kind's place (contracts.NamesGithubNamedOnlyKind): a pattern with a `*`
// before the owner's place or in the kind's, or a `>` at or before the kind's place, does not match
// it. So no session follows such a subject through a wildcard: no fan-out hands it one, no wake is
// owed it, no durable delivers one for it, and no publish counts it as a recipient (cmd/listener).
// A session's consumer filter on GitHub's lane leaves them out too (contracts.GithubSessionTopics);
// one with a `*` before the owner's place takes them, and the fan-out hands them to no session of
// it. The rule's cases are the shared fixture
// packages/contracts/fixtures/github-named-only-follow.json, which the client's reaches() reads too.
//
// Each topic is indexed under every form a reader takes it in (contracts.TopicForms), so an
// interest stored in the old form of an issue's or an agent's name matches a publish in the new
// form, and one stored in the new form matches a publish in the old, while every reader takes
// both; a topic of a family the rename leaves alone is its one pattern.
type subjectIndex struct {
	roots map[string]*subjectNode
	// all holds every key under the patterns its machine's tree holds it under, whatever its
	// machine, so a match for every machine (matchAllMachines) is one walk rather than one for each
	// machine's tree. The trees hold keys alone, and entries each key's patterns once. It is nil in
	// an index whose caller never matches across machines (newPerMachineSubjectIndex).
	all *subjectNode
	// entries is what each cache key is indexed under, so a change replaces it and an eviction
	// removes it.
	entries map[string]indexedInterest
}

// indexedInterest is one cache key's machine id and its distinct topic patterns.
type indexedInterest struct {
	machineID string
	patterns  []string
}

// subjectNode is one token position of a tree.
type subjectNode struct {
	literal map[string]*subjectNode
	star    *subjectNode
	// full holds the keys whose pattern has ">" at this position; ends those whose pattern ends here.
	full map[string]struct{}
	ends map[string]struct{}
}

func newSubjectIndex() *subjectIndex {
	return &subjectIndex{roots: map[string]*subjectNode{}, all: &subjectNode{}, entries: map[string]indexedInterest{}}
}

// newPerMachineSubjectIndex is a subjectIndex with each machine's tree and no tree of every
// machine's keys, for a caller that never matches across machines: TopicMatcher, whose keys all
// lie under one machine id, so that tree would hold each of them a second time. Its
// matchAllMachines matches nothing.
func newPerMachineSubjectIndex() *subjectIndex {
	return &subjectIndex{roots: map[string]*subjectNode{}, entries: map[string]indexedInterest{}}
}

// set indexes key under item's machine id and every form of its topics, in its machine's tree and
// in the tree of every machine's keys, replacing what key was indexed under.
func (x *subjectIndex) set(key string, item Interest) {
	patterns := make([]string, 0, len(item.Topics))
	for _, topic := range item.Topics {
		patterns = append(patterns, contracts.TopicForms(topic)...)
	}
	slices.Sort(patterns)
	patterns = slices.Compact(patterns)
	if current, ok := x.entries[key]; ok {
		if current.machineID == item.MachineID && slices.Equal(current.patterns, patterns) {
			return
		}
		x.remove(key)
	}
	root := x.roots[item.MachineID]
	if root == nil {
		root = &subjectNode{}
		x.roots[item.MachineID] = root
	}
	for _, pattern := range patterns {
		root.insert(key, pattern)
		if x.all != nil {
			x.all.insert(key, pattern)
		}
	}
	x.entries[key] = indexedInterest{machineID: item.MachineID, patterns: patterns}
}

// remove drops key from its machine's tree and from the tree of every machine's keys, and every
// node it alone kept.
func (x *subjectIndex) remove(key string) {
	current, ok := x.entries[key]
	if !ok {
		return
	}
	delete(x.entries, key)
	root := x.roots[current.machineID]
	for _, pattern := range current.patterns {
		if root != nil {
			root.delete(key, pattern)
		}
		if x.all != nil {
			x.all.delete(key, pattern)
		}
	}
	if root != nil && root.empty() {
		delete(x.roots, current.machineID)
	}
}

// match calls visit with each key of machineID whose patterns match subject; a key with several
// matching patterns is visited once per pattern. It returns how many nodes the walk entered
// (subjectNode.match).
func (x *subjectIndex) match(machineID, subject string, visit func(key string)) (nodes int) {
	if root := x.roots[machineID]; root != nil {
		return root.match(subject, false, 0, contracts.IsGithubNamedOnlySubject(subject), visit)
	}
	return 0
}

// matchAllMachines calls visit with each key, on whatever machine, whose patterns match subject,
// in one walk of the tree of every machine's keys; a key with several matching patterns is visited
// once per pattern. It returns how many nodes the walk entered (subjectNode.match), as many
// whatever the machines the keys lie on.
func (x *subjectIndex) matchAllMachines(subject string, visit func(key string)) (nodes int) {
	if x.all == nil {
		return 0
	}
	return x.all.match(subject, false, 0, contracts.IsGithubNamedOnlySubject(subject), visit)
}

// oncePerKey wraps visit so that each key reaches it once, however many times the index visits
// that key: match and matchAllMachines visit a key once per matching pattern. The set of keys
// seen is made on the first visit, so a walk that matches nothing allocates nothing.
func oncePerKey(visit func(key string)) func(key string) {
	var seen map[string]struct{}
	return func(key string) {
		if _, dup := seen[key]; dup {
			return
		}
		if seen == nil {
			seen = map[string]struct{}{}
		}
		seen[key] = struct{}{}
		visit(key)
	}
}

func (n *subjectNode) insert(key, pattern string) {
	node := n
	for token := range strings.SplitSeq(pattern, ".") {
		switch token {
		case ">":
			if node.full == nil {
				node.full = map[string]struct{}{}
			}
			node.full[key] = struct{}{}
			return
		case "*":
			if node.star == nil {
				node.star = &subjectNode{}
			}
			node = node.star
		default:
			child := node.literal[token]
			if child == nil {
				if node.literal == nil {
					node.literal = map[string]*subjectNode{}
				}
				child = &subjectNode{}
				node.literal[token] = child
			}
			node = child
		}
	}
	if node.ends == nil {
		node.ends = map[string]struct{}{}
	}
	node.ends[key] = struct{}{}
}

// delete drops key's pattern from the subtree at n, pruning the nodes left empty.
func (n *subjectNode) delete(key, pattern string) {
	token, rest, more := strings.Cut(pattern, ".")
	switch {
	case token == ">":
		delete(n.full, key)
		return
	case token == "*":
		if n.star == nil {
			return
		}
		n.star.deleteRest(key, rest, more)
		if n.star.empty() {
			n.star = nil
		}
	default:
		child := n.literal[token]
		if child == nil {
			return
		}
		child.deleteRest(key, rest, more)
		if child.empty() {
			delete(n.literal, token)
		}
	}
}

// deleteRest drops key's pattern from n, which its tokens before rest led to; more reports whether
// rest holds any.
func (n *subjectNode) deleteRest(key, rest string, more bool) {
	if !more {
		delete(n.ends, key)
		return
	}
	n.delete(key, rest)
}

func (n *subjectNode) empty() bool {
	return len(n.literal) == 0 && n.star == nil && len(n.full) == 0 && len(n.ends) == 0
}

// githubLaneDepth and githubKindDepth are the places, from 0, of the lane token and the kind token
// of a subject of GitHub's lane, notifications.github.<owner>.<repo>.<kind>: github, and ci for a
// CI delivery's copy or stream for an Event Streams event.
const (
	githubLaneDepth = 1
	githubKindDepth = 4
)

// match visits the keys of n's subtree that the subject's remaining tokens match: rest holds them,
// exhausted reports that none remain, and depth is the place of rest's first token in the subject.
// For a subject of a kind a subscriber gets only by naming it (namedOnly) it leaves out the
// patterns that do not name its kind on GitHub's lane: a `>` at or before the kind's place, and a
// `*` before the owner's place or in the kind's. It returns how many nodes it entered, n among
// them: the walk's work, which a test reads and every other caller drops.
func (n *subjectNode) match(rest string, exhausted bool, depth int, namedOnly bool, visit func(string)) (nodes int) {
	nodes = 1
	if exhausted {
		for key := range n.ends {
			visit(key)
		}
		return nodes
	}
	if !namedOnly || depth > githubKindDepth {
		for key := range n.full {
			visit(key)
		}
	}
	token, next, more := strings.Cut(rest, ".")
	if child := n.literal[token]; child != nil {
		nodes += child.match(next, !more, depth+1, namedOnly, visit)
	}
	if n.star != nil && (!namedOnly || depth > githubLaneDepth && depth != githubKindDepth) {
		nodes += n.star.match(next, !more, depth+1, namedOnly, visit)
	}
	return nodes
}
