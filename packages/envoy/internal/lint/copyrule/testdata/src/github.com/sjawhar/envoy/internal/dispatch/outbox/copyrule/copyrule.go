// Package copyrule holds Holder, the one reader of the mention copy rule.
package copyrule

import "github.com/sjawhar/envoy/internal/dispatch/model"

// Holder reads the rule in one statement.
func Holder(query func(string, ...any) *model.MentionCopyHolder, eventID int64, key string) *model.MentionCopyHolder {
	return query(model.MentionCopyRuleSQL, eventID, key) // allowed: the body of Holder, the rule's one reader
}

// plantedHolderReader is the deleted control's second reader beside Holder.
func plantedHolderReader(query func(string, ...any)) {
	query(model.MentionCopyHolderSQL, 1, "") // want `^copyrule: internal/dispatch/outbox/copyrule/copyrule\.go names model\.MentionCopyHolderSQL`
}

type reader struct{}

// Holder is a method of the name, which is no reader the rule allows.
func (reader) Holder(query func(string, ...any)) {
	query(model.MentionCopyRuleSQL) // want `^copyrule: internal/dispatch/outbox/copyrule/copyrule\.go names model\.MentionCopyRuleSQL`
}
