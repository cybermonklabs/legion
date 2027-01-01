package route

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

type topicIndex struct{ root *topicNode }

type topicNode struct {
	children  map[string]*topicNode
	star      *topicNode
	end, tail topicMembers
}

type topicMembers struct {
	sessions  map[string]int32
	more      map[string][]int32
	namesKind bool
}

type topicPattern struct {
	text  string
	topic int32
}

func newTopicIndex() topicIndex { return topicIndex{root: &topicNode{}} }

func topicPatterns(patterns []topicPattern, topics []string) []topicPattern {
	for i, topic := range topics {
		for _, form := range contracts.TopicForms(topic) {
			patterns = append(patterns, topicPattern{text: form, topic: int32(i)})
		}
	}
	return patterns
}

func (x topicIndex) add(id string, patterns []topicPattern) {
	for _, pattern := range patterns {
		members := x.root.grow(pattern.text)
		if members.sessions == nil {
			members.sessions = map[string]int32{}
			members.namesKind = contracts.NamesGithubNamedOnlyKind(pattern.text)
		}
		if _, held := members.sessions[id]; !held {
			members.sessions[id] = pattern.topic
			continue
		}
		if members.more == nil {
			members.more = map[string][]int32{}
		}
		members.more[id] = append(members.more[id], pattern.topic)
	}
}

func (m *topicMembers) remove(id string) {
	delete(m.sessions, id)
	delete(m.more, id)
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

func (x topicIndex) remove(id string, patterns []topicPattern) {
	for _, pattern := range patterns {
		x.root.removeFrom(pattern.text, id)
	}
}

func (n *topicNode) removeFrom(pattern, id string) bool {
	token, rest, more := strings.Cut(pattern, ".")
	if token == ">" && !more {
		n.tail.remove(id)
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
		next.end.remove(id)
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
	var found [8]*topicMembers
	for _, m := range x.root.collect(found[:0], subject, true) {
		if namedOnly && !m.namesKind {
			continue
		}
		for id := range m.sessions {
			out = append(out, id)
		}
	}
	return out
}

func (x topicIndex) topics(subject string) map[string][]int32 {
	matched := map[string][]int32{}
	for _, name := range contracts.PublicSpellings(subject) {
		namedOnly := contracts.IsGithubNamedOnlySubject(name)
		for _, m := range x.root.collect(nil, name, true) {
			if namedOnly && !m.namesKind {
				continue
			}
			for id, topic := range m.sessions {
				matched[id] = append(append(matched[id], topic), m.more[id]...)
			}
		}
	}
	return matched
}

func (n *topicNode) collect(out []*topicMembers, rest string, more bool) []*topicMembers {
	if !more {
		return append(out, &n.end)
	}
	out = append(out, &n.tail)
	token, after, deeper := strings.Cut(rest, ".")
	if next := n.children[token]; next != nil {
		out = next.collect(out, after, deeper)
	}
	if n.star != nil {
		out = n.star.collect(out, after, deeper)
	}
	return out
}
