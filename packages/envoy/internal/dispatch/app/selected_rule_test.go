//go:build testhooks

package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func newRuledRemarks(t *testing.T, kept routing.KeptAnswer) *keptRemarks {
	t.Helper()
	served := &keptRemarks{database: storetest.Open(t), committed: func() {}, keep: func(_ context.Context, bind func() error) error { return bind() }}
	served.exec(t, `insert into projects (key, name, default_assignee, visibility) values ('ACME', 'Acme', 'bob', 'public')`)
	served.exec(t, `create table scratch_remarks (id uuid primary key default gen_random_uuid(), text text not null)`)
	recovery := routing.Recover(served.read, routing.ReplaysEach)
	rules := map[string]routing.KeyedRule{
		"recovered": {Recovery: recovery},
		"resumed":   {Recovery: recovery, Resumes: true},
		"judged": {AuthorizeStoredSuccess: func(context.Context, *routing.Request, []byte) ([]byte, error) {
			return []byte(`{"id":"","text":"cut"}`), nil
		}},
		"held": {ReadsRow: func(context.Context, *routing.Request) error {
			return apicode.Refuse(apicode.NotFound, "the remark is out of sight")
		}},
		"barred": {ReadsRow: func(context.Context, *routing.Request) error {
			return apicode.Refuse(apicode.StatusWriteNotPermitted, "the remark takes another writer")
		}},
		"unkeyed": {Unkeyed: true},
	}
	hooks := scratchHooks
	hooks.KeyedFor = func(_ context.Context, request *routing.Request) (routing.KeyedRule, bool) {
		rule, selected := rules[request.Body.(newKeptRemark).Text]
		return rule, selected
	}
	binding := routing.Bind(routing.Declare(routing.NewSet("scratch", routing.Policy{}), routing.Operation[keepRemarkInput, keepRemarkOutput]{
		Huma: huma.Operation{Method: http.MethodPost, Path: "/projects/{key}/kept-remarks", DefaultStatus: http.StatusCreated, Description: "Keep a remark of a project."},
		Policy: routing.Policy{
			Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath, Kind: routing.KindCollection,
			Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject, Versions: routing.OnlyV2, KeptAnswer: kept,
		},
	}), func(ctx context.Context, in *keepRemarkInput) (*keepRemarkOutput, error) {
		return served.add(ctx, in.Body.Text)
	}, hooks)
	served.server = apptest.New(t, apptest.WithDatabase(served.database), apptest.WithModule(apptest.Serving("scratch", binding.AtServedAddress())))
	return served
}

// TestASelectedRuleAnswersTheRepeatOfItsRequestAlone sends each request twice. All of them go to one operation, whose
// own hooks answer the repeat of a request that selects no rule.
func TestASelectedRuleAnswersTheRepeatOfItsRequestAlone(t *testing.T) {
	t.Parallel()
	for _, sent := range []struct {
		text           string
		loses          bool
		status         int
		says           string
		runs, replayed int32
	}{
		{"plain", false, http.StatusCreated, `"plain"`, 1, 0},
		{"plain", true, apicode.KeyCommitted.Status(), apicode.KeyCommitted.Name(), 1, 0},
		{"recovered", false, http.StatusCreated, `"recovered"`, 1, 1},
		{"recovered", true, http.StatusCreated, `"recovered"`, 1, 1},
		{"resumed", true, http.StatusCreated, `"resumed"`, 2, 0},
		{"judged", false, http.StatusCreated, `"cut"`, 1, 0},
		{"held", false, apicode.NotFound.Status(), "out of sight", 1, 0},
		{"unkeyed", false, http.StatusCreated, `"unkeyed"`, 2, 0},
	} {
		name := sent.text
		if sent.loses {
			name += ", its answer lost"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			served := newRuledRemarks(t, routing.KeptUnstated)
			served.keep = func(ctx context.Context, bind func() error) error {
				core.MarkReadCheckPassed(ctx)
				if served.handled.Load() > 1 {
					return nil
				}
				return bind()
			}
			var written keptRemark
			if first := served.text(t.Context(), sent.text); json.Unmarshal(first.Body.Bytes(), &written) != nil || first.Code != http.StatusCreated || written.Text != sent.text {
				t.Fatalf("the write answered %d %s, want 201 and the remark", first.Code, first.Body)
			}
			if sent.loses {
				apitest.LoseAnswer(t, served.database, remarkKey)
			}
			repeat := served.text(t.Context(), sent.text)
			if runs, replayed := served.handled.Load(), served.replayed.Load(); repeat.Code != sent.status || !strings.Contains(repeat.Body.String(), sent.says) ||
				runs != sent.runs || replayed != sent.replayed {
				t.Errorf("the repeat answered %d %s after %d runs and %d replays, want %d with %s after %d and %d",
					repeat.Code, repeat.Body, runs, replayed, sent.status, sent.says, sent.runs, sent.replayed)
			}
		})
	}
}

// TestARepeatOfAHiddenRowIsMarkedAsAReplay: the caller sent the write under the same key, so the header tells it nothing
// of the row that it cannot read. A refusal for another reason is no answer to the repeat and carries no mark.
func TestARepeatOfAHiddenRowIsMarkedAsAReplay(t *testing.T) {
	t.Parallel()
	for _, sent := range []struct {
		text, mark string
		code       apicode.Code
	}{{"held", "?1", apicode.NotFound}, {"barred", "", apicode.StatusWriteNotPermitted}} {
		t.Run(sent.text, func(t *testing.T) {
			t.Parallel()
			served := newRuledRemarks(t, routing.KeptUnstated)
			served.keep = func(ctx context.Context, bind func() error) error {
				core.MarkReadCheckPassed(ctx)
				return bind()
			}
			if first := served.text(t.Context(), sent.text); first.Code != http.StatusCreated {
				t.Fatalf("the write answered %d %s, want 201", first.Code, first.Body)
			}
			repeat := served.text(t.Context(), sent.text)
			if mark := repeat.Header().Get(contracts.IdempotencyReplayedHeader); repeat.Code != sent.code.Status() || mark != sent.mark {
				t.Errorf("the repeat answered %d %s with %s %q, want %d with %q",
					repeat.Code, repeat.Body, contracts.IdempotencyReplayedHeader, mark, sent.code.Status(), sent.mark)
			}
		})
	}
}

// TestASelectedRuleNeverAnswersPastTheKeptAnswer: a rule that answers a repeat itself is refused before its first run
// where the operation states what its kept answer names, and is served where the operation states nothing.
func TestASelectedRuleNeverAnswersPastTheKeptAnswer(t *testing.T) {
	t.Parallel()
	for _, operation := range []struct {
		name   string
		kept   routing.KeptAnswer
		refuse bool
	}{{"names a project", routing.KeptProject, true}, {"names nothing", routing.KeptUnstated, false}} {
		for text, answersItself := range map[string]bool{"judged": true, "recovered": true, "held": false, "unkeyed": false, "plain": false} {
			t.Run(operation.name+", "+text, func(t *testing.T) {
				t.Parallel()
				served := newRuledRemarks(t, operation.kept)
				status, runs := http.StatusCreated, int32(1)
				if operation.refuse && answersItself {
					status, runs = http.StatusInternalServerError, 0
				}
				if answer := served.text(t.Context(), text); answer.Code != status || served.handled.Load() != runs {
					t.Errorf("the write answered %d %s after %d runs, want %d after %d", answer.Code, answer.Body, served.handled.Load(), status, runs)
				}
			})
		}
	}
}
