package refs

import (
	"context"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// QuestionSourceKinds are the kinds of the items whose questions QuestionSources reads.
var QuestionSourceKinds = []string{"artifact", "ask", "comment", "message"}

// QuestionSources reads the questions in the blocks of the document that the text of an item
// belongs to.
type QuestionSources struct {
	Blocks *QuestionBlocksCache
	// Hooks is nil outside tests.
	Hooks *QuestionHooks
}

// QuestionHooks run between the reads of QuestionSources, each where it is set.
type QuestionHooks struct{ AfterScope, BeforeCopy, BeforeCopySnapshot func() }

func (h *QuestionHooks) run(hook func(*QuestionHooks) func()) {
	if h == nil {
		return
	}
	if run := hook(h); run != nil {
		run()
	}
}

// Of reads the questions of an item from the snapshot of q. The scope names no document where the
// item belongs to none, and where viewer may not see the project of it.
func (s QuestionSources) Of(ctx context.Context, q store.Queryer, viewer model.Viewer, who model.Actor, kind, id string) (ScopeMeta, QuestionMapMeta, error) {
	var scope ScopeMeta
	if kind == "artifact" {
		parsed, err := uuid.Parse(id)
		if err != nil {
			return ScopeMeta{}, QuestionMapMeta{}, nil
		}
		scope.Document = parsed.String()
	} else {
		var err error
		if scope, err = ScopeOf(ctx, q, who, kind, id); err != nil || scope.Document == "" {
			return scope, QuestionMapMeta{}, err
		}
		s.Hooks.run(func(h *QuestionHooks) func() { return h.AfterScope })
	}
	found, err := QuestionMap(ctx, q, who, scope.Document, s.Blocks)
	if err != nil {
		return ScopeMeta{}, QuestionMapMeta{}, err
	}
	if found.HasPendingCopies() {
		s.Hooks.run(func(h *QuestionHooks) func() { return h.BeforeCopy })
		if found, err = QuestionMapCopies(ctx, q, who, found); err != nil {
			return ScopeMeta{}, QuestionMapMeta{}, err
		}
	}
	scope, found = found.HeldTo(viewer, kind, scope)
	return scope, found, nil
}

// HeldTo is the questions and the scope of an item of a kind as viewer may see them.
func (m QuestionMapMeta) HeldTo(viewer model.Viewer, kind string, scope ScopeMeta) (ScopeMeta, QuestionMapMeta) {
	if m.ProjectKey == "" || viewer.Reads(m.ProjectKey) {
		return scope, m
	}
	if kind != "artifact" {
		scope.Document = ""
	}
	return scope, QuestionMapMeta{}
}

// Sorted lists the questions by their blocks.
func (m QuestionMapMeta) Sorted() []displaymodel.ReferenceQuestion {
	questions := make([]displaymodel.ReferenceQuestion, 0, len(m.Questions))
	for block, ask := range m.Questions {
		questions = append(questions, displaymodel.ReferenceQuestion{BlockID: block, Ask: ask.ID, Reference: AskRef(ask)})
	}
	slices.SortFunc(questions, func(left, right displaymodel.ReferenceQuestion) int {
		return strings.Compare(left.BlockID, right.BlockID)
	})
	return questions
}
