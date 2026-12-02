// Package api is the API's send of a mention, one road of a mention's copy, which names
// copyrule.Holder as a value.
package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/copyrule"
)

// mentionCopyHolder is Holder, which the send calls.
var mentionCopyHolder = copyrule.Holder // allowed: the road reads the rule through Holder

// plantedRule is the deleted control's caller that runs a statement of the rule itself.
func plantedRule(query func(string, ...any)) {
	query(model.MentionCopyRolesSQL, 1) // want `^copyrule: internal/dispatch/api/comment_delivery\.go names model\.MentionCopyRolesSQL`
}
