package store

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/routing"
)

// Interest is the topics that one session follows, as its newest list states them, and when it stated them.
type Interest struct {
	SessionID string
	Topics    []string
	UpdatedAt int64
}

func MatchingTopics(topics []string, subject string) []string {
	matched := []string{}
	if len(topics) == 0 {
		return matched
	}
	tokens := strings.Split(subject, ".")
	for _, topic := range topics {
		if slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return routing.MatchTokens(form, tokens) }) {
			matched = append(matched, topic)
		}
	}
	return matched
}
