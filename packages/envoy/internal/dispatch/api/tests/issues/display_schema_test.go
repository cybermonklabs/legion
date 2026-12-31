//go:build testhooks

package issues_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

//nolint:paralleltest // it installs the process-wide block schema.
func TestDisplayStagesKeepOnlyTheAttemptThatTheResponseAccepts(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	runs, keeps := 0, 0
	handler := (&core.Server{}).GuardDisplayAnswer(func(w http.ResponseWriter, r *http.Request) {
		answer, _, err := texttrees.UnderDisplaySchema(r.Context(), func(ctx context.Context, _ pmdoc.Schema) (int, error) {
			runs++
			attempt := runs
			texttrees.KeepDisplayAnswer(ctx, func() { keeps += attempt })
			if runs == 1 {
				if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
					t.Fatal(err)
				}
			}
			return runs, nil
		})
		if err != nil || answer != 2 || keeps != 0 {
			t.Fatalf("before response: answer %d error %v keeps %d, want the second answer with nothing kept", answer, err, keeps)
		}
		core.WriteJSON(w, http.StatusOK, answer)
	})
	response := httptest.NewRecorder()
	handler(response, httptest.NewRequest(http.MethodGet, "/api/v1/test", nil))
	if response.Code != http.StatusOK || runs != 2 || keeps != 2 {
		t.Fatalf("response=%d runs=%d kept=%d, want 200, two attempts and only the second attempt kept", response.Code, runs, keeps)
	}
}

type displayPart struct {
	runs    int
	kept    []int
	respond func(w http.ResponseWriter, run int)
	parts   int
	install func(point string)
}

func (p *displayPart) serve(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p.runs++
		run := p.runs
		for part := range p.parts {
			if _, _, err := texttrees.UnderDisplaySchema(r.Context(), func(ctx context.Context, _ pmdoc.Schema) (bool, error) {
				texttrees.KeepDisplayAnswer(ctx, func() { p.kept = append(p.kept, run) })
				return true, nil
			}); err != nil {
				t.Error(err)
			}
			if part == 0 && p.parts > 1 {
				p.install("between its parts")
			}
		}
		p.respond(w, run)
	}
}

// A read that an install overtakes before its first byte runs again. What a write committed and
// what a begun answer sent stays, so neither runs again nor is refused, and nothing it read is kept
// for a later reader.
//
//nolint:paralleltest // it installs the process-wide block schema.
func TestOnlyAReadThatHasNotBegunRunsAgainAfterAnInstall(t *testing.T) {
	for _, tc := range []struct {
		name, method, installs string
		parts, runs            int
		begun                  bool
		body                   string
		kept                   []int
	}{
		{"a read before its first byte", http.MethodGet, "before the answer", 1, 3, false, "run 3 ends", []int{3}},
		{"a read whose parts stand under two schemas", http.MethodGet, "between its parts", 2, 3, false, "run 3 ends", []int{3, 3}},
		{"a read that has begun", http.MethodGet, "after the first byte", 1, 1, true, "run 1 begins, run 1 ends", []int{1}},
		{"a write", http.MethodPost, "before the answer", 1, 1, false, "run 1 ends", nil},
		{"a write whose parts stand under two schemas", http.MethodPost, "between its parts", 2, 1, false, "run 1 ends", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			installs := 0
			install := func(point string) {
				if point != tc.installs || installs == 2 {
					return
				}
				since := []int{1, pmdoc.BuiltSchemaVersion() + 1}[installs]
				installs++
				if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
					t.Error(err)
				}
			}
			part := &displayPart{parts: tc.parts, install: install}
			part.respond = func(w http.ResponseWriter, run int) {
				if tc.begun {
					_, _ = fmt.Fprintf(w, "run %d begins, ", run)
					install("after the first byte")
				}
				install("before the answer")
				w.Header().Set("ETag", fmt.Sprintf(`"%d"`, run))
				w.Header().Add("Vary", "Accept")
				if _, err := fmt.Fprintf(w, "run %d ends", run); err != nil {
					t.Errorf("run %d: the write of the answer returned %v", run, err)
				}
			}
			response := httptest.NewRecorder()
			response.Header().Set("Vary", "Cookie")
			(&core.Server{}).GuardDisplayAnswer(part.serve(t))(response, httptest.NewRequest(tc.method, "/api/v1/test", nil))
			if response.Code != http.StatusOK || part.runs != tc.runs || response.Body.String() != tc.body {
				t.Errorf("status=%d after %d runs, body %q; want 200 after %d, %q", response.Code, part.runs, response.Body.String(), tc.runs, tc.body)
			}
			if !slices.Equal(part.kept, tc.kept) {
				t.Errorf("runs %v kept what they read, want %v", part.kept, tc.kept)
			}
			if sent := response.Result().Header; !tc.begun && (sent.Get("ETag") != fmt.Sprintf(`"%d"`, tc.runs) || !slices.Equal(sent.Values("Vary"), []string{"Cookie", "Accept"})) {
				t.Errorf("the answer names ETag %q and Vary %q, want those of its last run alone", sent.Get("ETag"), sent.Values("Vary"))
			}
		})
	}
}

//nolint:paralleltest // it installs the process-wide block schema inside the projection.
func TestDisplayProjectionPublishesOnlyItsWinningSchema(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	var field displaymodel.DisplayTree
	runs := 0
	reader := texttrees.Built(t.Context(), true)
	reader.Project(pmdoc.DisplayLatest, &field, apitest.SchemaCommentBody, func(schema pmdoc.Schema, tree json.RawMessage) json.RawMessage {
		runs++
		if field != nil {
			t.Error("an overtaken projection assigned the response field")
		}
		if runs == 1 {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				t.Fatal(err)
			}
		}
		return tree
	})
	reader.Resolve()
	if reader.Err() != nil || runs != 2 || !bytes.Contains(field, []byte(`"kind":"note"`)) {
		t.Fatalf("projection attempts=%d error=%v tree=%s, want only the installed schema's second projection", runs, reader.Err(), field)
	}
}

type refusalCodeSeen struct {
	http.ResponseWriter
	code apicode.Code
}

func (w *refusalCodeSeen) RecordRefusalCode(code apicode.Code, callStatus int) {
	w.code = code
	apirefusal.RecordCode(w.ResponseWriter, code, callStatus)
}

func (w *refusalCodeSeen) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// A refusal is named on its request's line, and its code is handed to the request's writer, only
// when that refusal goes out: not when an install overtook the attempt that made it.
//
//nolint:paralleltest // it installs the process-wide block schema and replaces the process's default logger.
func TestARefusalThatAnInstallOvertakesIsNamedNowhere(t *testing.T) {
	for name, refusesAgain := range map[string]bool{"the next attempt answers": false, "the next attempt refuses too": true} {
		t.Run(name, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			attempts := 0
			guarded := (&core.Server{}).GuardDisplayAnswer(func(w http.ResponseWriter, r *http.Request) {
				attempts++
				if _, _, err := texttrees.UnderDisplaySchema(r.Context(), func(context.Context, pmdoc.Schema) (int, error) { return 0, nil }); err != nil {
					t.Fatal(err)
				}
				if attempts == 1 {
					if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
						t.Fatal(err)
					}
					core.WriteError(w, r, apicode.TargetNotFound, "the overtaken attempt's refusal")
					return
				}
				if refusesAgain {
					core.WriteError(w, r, apicode.NotFound, "the refusal that goes out")
					return
				}
				core.WriteJSON(w, http.StatusOK, attempts)
			})
			logged := apitest.CaptureLog(t)
			seen := &refusalCodeSeen{}
			accesslog.HandlerFunc("/api/v1/test", func(w http.ResponseWriter, r *http.Request) {
				seen.ResponseWriter = w
				guarded(seen, r)
			}, nil)(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/test", nil))
			lines := apitest.RouteLines(t, logged, http.MethodGet, "/api/v1/test")
			if attempts != 2 || len(lines) != 1 {
				t.Fatalf("the read made %d attempts and wrote %d request lines, want two and one", attempts, len(lines))
			}
			want, code := "", apicode.Code{}
			if refusesAgain {
				want, code = apicode.NotFound.Name(), apicode.NotFound
			}
			if got := accesslogtest.Field(lines[0], "code"); got != want || seen.code != code {
				t.Errorf("the request's line names %q and its writer kept the code %q, want %q and %q", got, seen.code, want, code)
			}
		})
	}
}
