//go:build !testhooks

package refs

// QuestionHooks is empty: the production build runs nothing between the reads of a question map.
type QuestionHooks struct{}

func (*QuestionHooks) RunStep(string) {}

func (*QuestionHooks) RunBeforeDocument() {}

func (*QuestionHooks) RunAfterScope() {}

func (*QuestionHooks) RunBeforeCopy() {}

func (*QuestionHooks) RunBeforeCopySnapshot() {}
