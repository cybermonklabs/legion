// Package subscribe tells the caller of a Dispatch write when the listener interest of its
// session holds no topic that receives every event on what the write names, and which topic to
// subscribe to.
package subscribe

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatchcli"
)

// Owner is what a write names, an issue or a document: its label in the text and the topic of
// every event on it.
type Owner struct {
	Label string
	Topic string
}

// IssueTopic is the owner of the events of the issue key.
func IssueTopic(key string) Owner { return Owner{} }

// DocumentTopic is the owner of the events of the project document slug.
func DocumentTopic(project, slug string) Owner { return Owner{} }

// Line is "For every event on LABEL: envoy_subscribe TOPIC" when the session's listener interest
// is known and none of its topics receives every event on owner, and empty otherwise.
func Line(ctx context.Context, x dispatchcli.Exec, owner Owner) string { return "" }

// NotSubscribed is the suffix of a write's line that names the topic of owner when Line does, and
// empty otherwise.
func NotSubscribed(ctx context.Context, x dispatchcli.Exec, owner Owner) string { return "" }
