package api

import "github.com/sjawhar/envoy/internal/dispatch/model"

// runTheRule runs a statement of the rule on rows of its own, as a test does on purpose.
func runTheRule(query func(string, ...any)) {
	query(model.MentionCopyRuleSQL, 1, "s1")                      // allowed: a test file is outside the rule
	query(`select 1 from events k where k.owed_keys && $1`, "s1") // allowed: a test file is outside the rule
}
