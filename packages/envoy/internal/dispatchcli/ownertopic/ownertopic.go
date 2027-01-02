// Package ownertopic names the Envoy topic of an issue or a document, and the note that a write
// prints when the calling session does not follow that topic. It is the Go form of OwnerTopic,
// issueTopic, documentTopicOf, subscriptionCovers, ownerSubscribeLine and notSubscribed of the
// TypeScript dispatch.
package ownertopic

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

// Owner is an issue or a document as a write names it: Label is what the text prints, such as
// DSP-1 or DSP/notes-md, and Topic is the Envoy topic that carries every event on it.
type Owner struct {
	Label string
	Topic string
}

// Issue is the owner of an issue key.
func Issue(key string) Owner {
	canonical, _ := contracts.CanonicalTopic(contracts.LegacyDispatchIssueSubject(key, ">"))
	return Owner{Label: key, Topic: canonical}
}

// Document is the owner of a project document.
func Document(project, slug string) Owner {
	return Owner{Label: project + "/" + slug, Topic: contracts.DispatchDocumentSubject(project, slug, ">")}
}

// Covers reports whether a subscription to topic receives every event on owner. It compares each
// form of topic with each form of owner's topic, the canonical one under the project and the legacy
// one without it, so a subscription to every issue of a project covers each issue of that project.
func Covers(topic string, owner Owner) bool {
	subjects := []string{owner.Topic}
	if twin, ok := contracts.LegacyTwin(owner.Topic); ok {
		subjects = append(subjects, twin)
	}
	for _, subject := range subjects {
		base := strings.Split(strings.TrimSuffix(subject, ".>"), ".")
		for _, filter := range contracts.TopicForms(topic) {
			if filterCovers(strings.Split(filter, "."), base) {
				return true
			}
		}
	}
	return false
}

func filterCovers(filter, base []string) bool {
	for i, part := range filter {
		if part == ">" {
			return true
		}
		if i >= len(base) || part != "*" && part != base[i] {
			return false
		}
	}
	return false
}

// SubscribeLine is the sentence that tells the session how to follow owner, with no final stop.
// It is empty when the topics are not known or one of them covers owner.
func SubscribeLine(owner Owner, topics []string, known bool) string {
	if !known {
		return ""
	}
	for _, topic := range topics {
		if Covers(topic, owner) {
			return ""
		}
	}
	return "For every event on " + owner.Label + ": envoy_subscribe " + owner.Topic
}

// NotSubscribed is the clause that a write adds after its first sentence when the calling session
// does not follow owner, with its leading space; it is empty when the session follows owner or its
// subscriptions are not known.
func NotSubscribed(ctx context.Context, x dispatchcli.Exec, owner Owner) string {
	topics, known := x.Subscriptions(ctx)
	if SubscribeLine(owner, topics, known) == "" {
		return ""
	}
	return " (not subscribed to " + owner.Label + "; envoy_subscribe " + owner.Topic + " for every event on it)"
}
