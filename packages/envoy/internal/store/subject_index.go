package store

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

type subjectIndex struct {
	root    subjectNode
	entries map[string][]string
}

type subjectNode struct {
	literal map[string]*subjectNode
	star    *subjectNode
	full    map[string]struct{}
	ends    map[string]struct{}
}

func newSubjectIndex() *subjectIndex {
	return &subjectIndex{entries: map[string][]string{}}
}

func (x *subjectIndex) set(key string, topics []string) {
	patterns := make([]string, 0, len(topics))
	for _, topic := range topics {
		patterns = append(patterns, contracts.TopicForms(topic)...)
	}
	slices.Sort(patterns)
	patterns = slices.Compact(patterns)
	if current, ok := x.entries[key]; ok {
		if slices.Equal(current, patterns) {
			return
		}
		x.remove(key)
	}
	for _, pattern := range patterns {
		x.root.insert(key, pattern)
	}
	x.entries[key] = patterns
}

func (x *subjectIndex) remove(key string) {
	for _, pattern := range x.entries[key] {
		x.root.delete(key, pattern)
	}
	delete(x.entries, key)
}

func (x *subjectIndex) match(subject string, visit func(key string)) (nodes int) {
	return x.root.match(subject, false, 0, contracts.IsGithubNamedOnlySubject(subject), visit)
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
	githubLaneDepth = 1
	githubKindDepth = 4
)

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
