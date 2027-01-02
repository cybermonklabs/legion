// Package subscribe tells the caller of a Dispatch write when the listener interest of its
// session holds no topic that receives every event on what the write names, and which topic to
// subscribe to.
package subscribe

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

// Owner is what a write names, an issue or a document: its label in the text and the topic of
// every event on it.
type Owner struct {
	Label string
	Topic string
}

// IssueTopic is the owner of the events of the issue key.
func IssueTopic(key string) Owner {
	topic, _ := contracts.CanonicalTopic(contracts.LegacyDispatchIssueSubject(key, ">"))
	return Owner{Label: key, Topic: topic}
}

// DocumentTopic is the owner of the events of the project document slug.
func DocumentTopic(project, slug string) Owner {
	return Owner{Label: project + "/" + slug, Topic: contracts.DispatchDocumentSubject(project, slug, ">")}
}

// Line is "For every event on LABEL: envoy_subscribe TOPIC" when the session's listener interest
// is known and none of its topics receives every event on owner, and empty otherwise.
func Line(ctx context.Context, x dispatchcli.Exec, owner Owner) string {
	if !missing(ctx, x, owner) {
		return ""
	}
	return "For every event on " + owner.Label + ": envoy_subscribe " + owner.Topic
}

// NotSubscribed is the suffix of a write's line that names the topic of owner when Line does, and
// empty otherwise.
func NotSubscribed(ctx context.Context, x dispatchcli.Exec, owner Owner) string {
	if !missing(ctx, x, owner) {
		return ""
	}
	return " (not subscribed to " + owner.Label + "; envoy_subscribe " + owner.Topic + " for every event on it)"
}

func missing(ctx context.Context, x dispatchcli.Exec, owner Owner) bool {
	topics, known := x.Subscriptions(ctx)
	if !known {
		return false
	}
	for _, topic := range topics {
		if covers(topic, owner) {
			return false
		}
	}
	return true
}

func covers(topic string, owner Owner) bool {
	subject := owner.Topic
	if twin, ok := contracts.LegacyTwin(owner.Topic); ok {
		subject = twin
	}
	base := strings.Split(strings.TrimSuffix(subject, ".>"), ".")
	for _, filter := range contracts.TopicForms(topic) {
		if filterCovers(strings.Split(filter, "."), base) {
			return true
		}
	}
	return false
}

func filterCovers(parts, base []string) bool {
	for i, part := range parts {
		if part == ">" {
			return true
		}
		if i >= len(base) || (part != "*" && part != base[i]) {
			return false
		}
	}
	return false
}
