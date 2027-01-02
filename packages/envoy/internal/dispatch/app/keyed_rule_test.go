//go:build testhooks

package app_test

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type ruledRemark struct {
	Ruled string `json:"ruled"`
}

type ruledRemarkOutput struct{ Body ruledRemark }

func selecting(t *testing.T, reader string, rules map[string]routing.KeyedRule) func(*routing.Hooks) {
	return func(hooks *routing.Hooks) {
		hooks.KeyedFor = func(_ context.Context, request *routing.Request) (routing.KeyedRule, bool) {
			var sent newKeptRemark
			if reader == byTheDecoder {
				sent = request.Body.(newKeptRemark)
			} else if err := routing.ReadJSON(request.Raw, &sent); err != nil {
				t.Errorf("the hook cannot read %q: %v", request.Raw, err)
			}
			rule, selected := rules[sent.Text]
			return rule, selected
		}
	}
}

func judgedAs(word string) func(context.Context, *routing.Request, []byte) ([]byte, error) {
	return func(_ context.Context, _ *routing.Request, stored []byte) ([]byte, error) {
		return bytes.Replace(stored, []byte("say why"), []byte(word), 1), nil
	}
}

// TestARepeatIsAnsweredByTheRuleThatItsRequestSelects, and by the binding's own hook where the request selects
// none. The Recovery of a rule answers a form of its own, which the operation's output does not have.
func TestARepeatIsAnsweredByTheRuleThatItsRequestSelects(t *testing.T) {
	t.Parallel()
	for _, reader := range []string{byTheDecoder, byHuma} {
		for _, form := range []struct {
			text, answer string
			keep         func(context.Context, func() error) error
		}{
			{text: "no rule", answer: `"text":"no rule","advice":"own"`},
			{text: "a judge", answer: `"text":"a judge","advice":"ruled"`},
			{text: "a recovery", answer: `"ruled":"edited"`},
			{text: "both", answer: `"ruled":"edited"`},
			{text: "both", answer: `"text":"both","advice":"ruled"`, keep: noPointOnPurpose},
		} {
			t.Run(reader+", "+form.text+", "+form.answer, func(t *testing.T) {
				t.Parallel()
				var served *keptRemarks
				recovery := routing.Recover(func(ctx context.Context, request *routing.Request, point core.DefinitionRecovery) (*ruledRemarkOutput, error) {
					read, err := served.read(ctx, request, point)
					if err != nil {
						return nil, err
					}
					return &ruledRemarkOutput{Body: ruledRemark{Ruled: read.Body.Text}}, nil
				}, routing.ReplaysEach)
				served = newKeptRemarks(t, reader, 0, selecting(t, reader, map[string]routing.KeyedRule{
					"a judge":    {AuthorizeStoredSuccess: judgedAs("ruled")},
					"a recovery": {Recovery: recovery},
					"both":       {Recovery: recovery, AuthorizeStoredSuccess: judgedAs("ruled")},
				}), func(hooks *routing.Hooks) { hooks.AuthorizeStoredSuccess = judgedAs("own") })
				if form.keep != nil {
					served.keep = form.keep
				}
				if first := served.text(t.Context(), form.text); first.Code != http.StatusCreated || !strings.Contains(first.Body.String(), `"advice":"say why"`) {
					t.Fatalf("the write answered %d %s, want 201 and the remark", first.Code, first.Body)
				}
				served.exec(t, `update scratch_remarks set text = 'edited'`)
				repeat := served.text(t.Context(), form.text)
				if repeat.Code != http.StatusCreated || !strings.Contains(repeat.Body.String(), form.answer) || repeat.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
					t.Errorf("the repeat answered %d %v %s, want a replay that says %s", repeat.Code, repeat.Header(), repeat.Body, form.answer)
				}
				served.wroteOnce(t, "after the repeat")
			})
		}
	}
}

// TestARuleReadsTheRowBeforeARepeatIsToldOfTheWrite. A refusal that the handler wrote before its own check of
// the caller tells nothing of the row, so it goes back as it was kept.
func TestARuleReadsTheRowBeforeARepeatIsToldOfTheWrite(t *testing.T) {
	t.Parallel()
	refusal := apicode.Refuse(apicode.NotFound, "the remark takes no text")
	for _, reader := range []string{byTheDecoder, byHuma} {
		for _, form := range []struct {
			name         string
			keep         func(ctx context.Context, bind func() error) error
			lost         bool
			hidden, seen apicode.Code
		}{
			{name: "a kept success", hidden: apicode.ProjectNotFound},
			{name: "a lost answer", lost: true, hidden: apicode.ProjectNotFound, seen: apicode.KeyCommitted},
			{name: "a refusal after the check", hidden: apicode.ProjectNotFound, seen: apicode.NotFound, keep: func(ctx context.Context, _ func() error) error {
				core.MarkReadCheckPassed(ctx)
				return refusal
			}},
			{name: "a refusal before the check", hidden: apicode.NotFound, seen: apicode.NotFound, keep: func(context.Context, func() error) error { return refusal }},
		} {
			t.Run(reader+", "+form.name, func(t *testing.T) {
				t.Parallel()
				var hides atomic.Bool
				served := newKeptRemarks(t, reader, 0, selecting(t, reader, map[string]routing.KeyedRule{"first": {ReadsRow: func(_ context.Context, request *routing.Request) error {
					if hides.Load() {
						return apicode.Refuse(apicode.ProjectNotFound, "no project has the key %s", request.PathValue("key"))
					}
					return nil
				}}}))
				if form.keep != nil {
					served.keep = form.keep
				}
				first := served.text(t.Context(), "first")
				if form.lost {
					apitest.LoseAnswer(t, served.database, remarkKey)
				}
				hides.Store(true)
				hidden := served.text(t.Context(), "first")
				refusedAs(t, "the repeat of a caller who reads the row no more", hidden, form.hidden)
				if hidden.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
					t.Errorf("that repeat answered with %v, want it marked as a replay", hidden.Header())
				}
				hides.Store(false)
				if seen := served.text(t.Context(), "first"); !form.seen.IsZero() {
					refusedAs(t, "the repeat of a caller who reads the row", seen, form.seen)
				} else if seen.Code != first.Code || seen.Body.String() != first.Body.String() {
					t.Errorf("the repeat of a caller who reads the row answered %d %s, want the first answer %d %s", seen.Code, seen.Body, first.Code, first.Body)
				}
				if runs := served.handled.Load(); runs != 1 {
					t.Errorf("the handler ran %d times, want once", runs)
				}
			})
		}
	}
}

// TestARuleThatCannotHoldRunsNothing: a judge of the kept answer beside a Recovery that gives that answer back
// itself would never be asked.
func TestARuleThatCannotHoldRunsNothing(t *testing.T) {
	t.Parallel()
	var served *keptRemarks
	recovery := routing.Recover(func(ctx context.Context, request *routing.Request, point core.DefinitionRecovery) (*keepRemarkOutput, error) {
		return served.read(ctx, request, point)
	}, routing.ReplaysLost)
	served = newKeptRemarks(t, byHuma, 0, selecting(t, byHuma, map[string]routing.KeyedRule{"first": {Recovery: recovery, AuthorizeStoredSuccess: judgedAs("ruled")}}))
	refusedAs(t, "the write", served.text(t.Context(), "first"), apicode.InternalError)
	if runs := served.handled.Load(); runs != 0 {
		t.Errorf("the handler ran %d times, want none", runs)
	}
}
