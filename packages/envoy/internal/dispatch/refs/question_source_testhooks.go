//go:build testhooks

package refs

// QuestionHooks run between the reads of a question map, each where it is set. A nil set runs
// nothing. Step takes the name of each step of a list of the documents of texts, whose reads run side
// by side.
type QuestionHooks struct {
	BeforeDocument, AfterScope, BeforeCopy, BeforeCopySnapshot func()
	Step                                                       func(step string)
}

func (h *QuestionHooks) run(hook func(*QuestionHooks) func()) {
	if h == nil {
		return
	}
	if run := hook(h); run != nil {
		run()
	}
}

func (h *QuestionHooks) RunStep(step string) {
	if h != nil && h.Step != nil {
		h.Step(step)
	}
}

func (h *QuestionHooks) RunBeforeDocument() {
	h.run(func(h *QuestionHooks) func() { return h.BeforeDocument })
}

func (h *QuestionHooks) RunAfterScope() {
	h.run(func(h *QuestionHooks) func() { return h.AfterScope })
}

func (h *QuestionHooks) RunBeforeCopy() {
	h.run(func(h *QuestionHooks) func() { return h.BeforeCopy })
}

func (h *QuestionHooks) RunBeforeCopySnapshot() {
	h.run(func(h *QuestionHooks) func() { return h.BeforeCopySnapshot })
}
