package route

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

type topicIndex struct{ root *topicNode }

type topicNode struct {
	children  map[string]*topicNode
	star      *topicNode
	end, tail topicMembers
}

type topicMembers struct {
	sessions  map[string]struct{}
	namesKind bool
}

func newTopicIndex() topicIndex { return topicIndex{root: &topicNode{}} }

// MatchingTopics is the topics of a list, as the list writes them and in its order, by which a message
// stored on subject comes to its session.
func MatchingTopics(topics []string, subject string) []string {
	var matching []string
	for _, topic := range topics {
		index := newTopicIndex()
		index.add(topic, topicPatterns(nil, []string{topic}))
		if len(index.matchPublic(nil, subject)) > 0 {
			matching = append(matching, topic)
		}
	}
	return matching
}

func topicPatterns(patterns, topics []string) []string {
	for _, topic := range topics {
		for _, form := range contracts.TopicForms(topic) {
			if !slices.Contains(patterns, form) {
				patterns = append(patterns, form)
			}
		}
	}
	return patterns
}

func (x topicIndex) add(id string, patterns []string) {
	for _, pattern := range patterns {
		members := x.root.grow(pattern)
		if members.sessions == nil {
			members.sessions = map[string]struct{}{}
			members.namesKind = contracts.NamesGithubNamedOnlyKind(pattern)
		}
		members.sessions[id] = struct{}{}
	}
}

func (n *topicNode) grow(pattern string) *topicMembers {
	for {
		token, rest, more := strings.Cut(pattern, ".")
		if token == ">" && !more {
			return &n.tail
		}
		n = n.child(token)
		if !more {
			return &n.end
		}
		pattern = rest
	}
}

func (n *topicNode) child(token string) *topicNode {
	if token == "*" {
		if n.star == nil {
			n.star = &topicNode{}
		}
		return n.star
	}
	next := n.children[token]
	if next == nil {
		if n.children == nil {
			n.children = map[string]*topicNode{}
		}
		next = &topicNode{}
		n.children[token] = next
	}
	return next
}

func (x topicIndex) remove(id string, patterns []string) {
	for _, pattern := range patterns {
		x.root.removeFrom(pattern, id)
	}
}

func (n *topicNode) removeFrom(pattern, id string) bool {
	token, rest, more := strings.Cut(pattern, ".")
	if token == ">" && !more {
		delete(n.tail.sessions, id)
		return n.empty()
	}
	next := n.children[token]
	if token == "*" {
		next = n.star
	}
	if next == nil {
		return false
	}
	if more {
		next.removeFrom(rest, id)
	} else {
		delete(next.end.sessions, id)
	}
	if next.empty() {
		if token == "*" {
			n.star = nil
		} else {
			delete(n.children, token)
		}
	}
	return n.empty()
}

func (n *topicNode) empty() bool {
	return len(n.children) == 0 && n.star == nil && len(n.end.sessions) == 0 && len(n.tail.sessions) == 0
}

func (x topicIndex) matchPublic(out []string, subject string) []string {
	for _, name := range contracts.PublicSpellings(subject) {
		out = x.match(out, name, contracts.IsGithubNamedOnlySubject(name))
	}
	return out
}

func (x topicIndex) match(out []string, subject string, namedOnly bool) []string {
	return x.root.collect(out, subject, true, namedOnly)
}

func (n *topicNode) collect(out []string, rest string, more, namedOnly bool) []string {
	if !more {
		return n.end.appendTo(out, namedOnly)
	}
	out = n.tail.appendTo(out, namedOnly)
	token, after, deeper := strings.Cut(rest, ".")
	if next := n.children[token]; next != nil {
		out = next.collect(out, after, deeper, namedOnly)
	}
	if n.star != nil {
		out = n.star.collect(out, after, deeper, namedOnly)
	}
	return out
}

func (m *topicMembers) appendTo(out []string, namedOnly bool) []string {
	if namedOnly && !m.namesKind {
		return out
	}
	for id := range m.sessions {
		out = append(out, id)
	}
	return out
}
