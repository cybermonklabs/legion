package store

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

type subjectIndex struct {
	roots   map[string]*subjectNode
	all     *subjectNode
	entries map[string]indexedInterest
}

type indexedInterest struct {
	machineID string
	patterns  []string
}

type subjectNode struct {
	literal map[string]*subjectNode
	star    *subjectNode
	full    map[string]struct{}
	ends    map[string]struct{}
}

func newSubjectIndex() *subjectIndex {
	return &subjectIndex{roots: map[string]*subjectNode{}, all: &subjectNode{}, entries: map[string]indexedInterest{}}
}

func newPerMachineSubjectIndex() *subjectIndex {
	return &subjectIndex{roots: map[string]*subjectNode{}, entries: map[string]indexedInterest{}}
}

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

func (x *subjectIndex) match(machineID, subject string, visit func(key string)) (nodes int) {
	if root := x.roots[machineID]; root != nil {
		return root.match(subject, false, 0, contracts.IsGithubNamedOnlySubject(subject), false, visit)
	}
	return 0
}

func (x *subjectIndex) matchAllMachines(subject string, visit func(key string)) (nodes int) {
	if x.all == nil {
		return 0
	}
	return x.all.match(subject, false, 0, contracts.IsGithubNamedOnlySubject(subject), false, visit)
}

// matchAllMachinesAnyCase is matchAllMachines, except that the owner and repository segments of a
// GitHub subject also match a pattern's that differ from them only in letter case
// (strings.EqualFold), as GitHub compares repository names.
func (x *subjectIndex) matchAllMachinesAnyCase(subject string, visit func(key string)) (nodes int) {
	if x.all == nil {
		return 0
	}
	anyCase := strings.HasPrefix(subject, contracts.GithubTopicPrefix)
	return x.all.match(subject, false, 0, contracts.IsGithubNamedOnlySubject(subject), anyCase, visit)
}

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

const (
	githubLaneDepth  = 1
	githubOwnerDepth = 2
	githubRepoDepth  = 3
	githubKindDepth  = 4
)

func (n *subjectNode) match(rest string, exhausted bool, depth int, namedOnly, anyCase bool, visit func(string)) (nodes int) {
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
	if anyCase && (depth == githubOwnerDepth || depth == githubRepoDepth) {
		for literal, child := range n.literal {
			if strings.EqualFold(literal, token) {
				nodes += child.match(next, !more, depth+1, namedOnly, anyCase, visit)
			}
		}
	} else if child := n.literal[token]; child != nil {
		nodes += child.match(next, !more, depth+1, namedOnly, anyCase, visit)
	}
	if n.star != nil && (!namedOnly || depth > githubLaneDepth && depth != githubKindDepth) {
		nodes += n.star.match(next, !more, depth+1, namedOnly, anyCase, visit)
	}
	return nodes
}
