// Package model declares the mention copy rule's three statements, which only their own
// declarations and copyrule.Holder may name.
package model

// MentionCopyHolderSQL is the earlier event a copy waits behind.
const MentionCopyHolderSQL = `select k.id from events k
	where k.owed_keys && array[$2::text]::text[]` // allowed: the rule's own definition

// MentionCopyRolesSQL is the role routes the earlier events still owe.
const MentionCopyRolesSQL = `select distinct on (owed.owed_key) owed.owed_key, k.id
	from events k cross join lateral unnest(k.owed_keys) as owed(owed_key)` // allowed: the rule's own definition

// MentionCopyRuleSQL is the rule as one statement, built of the two above.
const MentionCopyRuleSQL = `with holder as materialized (` + MentionCopyHolderSQL + `)
	select owed_key, id from (` + MentionCopyRolesSQL + `) roles` // allowed: the rule's own definition, which names the other two

// MentionCopyHolder is the row the rule answers.
type MentionCopyHolder struct{ ID int64 }

// plantedRuleText copies a statement of the rule beside its definitions: only a constant that
// declares one of the three is the rule's own.
const plantedRuleText = MentionCopyRolesSQL // want `^copyrule: internal/dispatch/model/model\.go names model\.MentionCopyRolesSQL outside the rule's definitions`

// plantedRuleCopy is the deleted control's copy of the rule's SQL beside its definitions.
const plantedRuleCopy = `select owed.owed_key from events k cross join lateral unnest(k.owed_keys) as owed(owed_key)` // want `^copyrule: internal/dispatch/model/model\.go holds the rule's SQL \(an event's owed key unnested as owed\)`

// plantedRuleReader is the deleted control's second reader beside the rule's definitions.
func plantedRuleReader(query func(string, ...any)) {
	query(MentionCopyRolesSQL, 1) // want `^copyrule: internal/dispatch/model/model\.go names model\.MentionCopyRolesSQL`
}
