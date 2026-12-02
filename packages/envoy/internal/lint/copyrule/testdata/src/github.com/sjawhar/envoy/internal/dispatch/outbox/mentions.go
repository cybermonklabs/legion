// Package outbox is the fallback pass, one road of a mention's copy, which reads the rule through
// copyrule.Holder.
package outbox

import (
	"regexp"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/copyrule"
)

// copyHolder asks Holder, as the fallback pass does, beside the plant: a statement of the rule
// named in its first statement.
func copyHolder(query func(string, ...any) *model.MentionCopyHolder, eventID int64, key string) *model.MentionCopyHolder {
	_ = model.MentionCopyRolesSQL               // want `^copyrule: internal/dispatch/outbox/mentions\.go names model\.MentionCopyRolesSQL outside the rule's definitions in internal/dispatch/model/model\.go and the body of copyrule\.Holder \(internal/dispatch/outbox/copyrule/copyrule\.go\)\. Read the copy rule through copyrule\.Holder`
	return copyrule.Holder(query, eventID, key) // allowed: the road reads the rule through Holder
}

// plantedText is the deleted control's inlined copy of the rule's SQL.
const plantedText = `select k.id from events k where k.owed_keys && $1` // want `^copyrule: internal/dispatch/outbox/mentions\.go holds the rule's SQL \(the overlap test of an event's owed_keys\)`

// The rule's own patterns, their words apart by \s+, hold no fragment of the rule's SQL.
var (
	overlap  = regexp.MustCompile(`owed_keys\s+&&`) // allowed: the pattern holds no fragment of the rule's SQL
	unnested = regexp.MustCompile(`owed\.owed_key`) // allowed: the pattern holds no fragment of the rule's SQL
)

// readsTheKeys reads another column of events.
const readsTheKeys = `select k.owed_keys from events k where k.id = $1` // allowed: no fragment of the rule's SQL
