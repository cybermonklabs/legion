package model

// MentionCopyRuleSQL is the rule as one statement, built of the two in model.go.
const MentionCopyRuleSQL = `with holder as materialized (` + MentionCopyHolderSQL + `)
	select owed_key, id from (` + MentionCopyRolesSQL + `) roles` // allowed: the rule's own definition, in another file of package model, which names the other two

// plantedPartReader is a second reader beside the rule's definition in that file.
func plantedPartReader(query func(string, ...any)) {
	query(MentionCopyRuleSQL) // want `^copyrule: internal/dispatch/model/mention_model\.go names model\.MentionCopyRuleSQL`
}
