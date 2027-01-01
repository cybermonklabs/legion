//go:build testhooks

package routes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestWriteRecipientCaptureIsolatedDeduplicatedAndSealed(t *testing.T) {
	t.Parallel()
	first, second := &core.WriteEventCaptureForTest{}, &core.WriteEventCaptureForTest{}
	one := events.WithCommittedObserver(context.Background(), core.WriteEventCaptureObserveFuncForTest(first))
	two := events.WithCommittedObserver(context.Background(), core.WriteEventCaptureObserveFuncForTest(second))
	events.ObserveCommitted(one, model.Event{ID: 1}, model.Event{ID: 1})
	events.ObserveCommitted(two, model.Event{ID: 2})
	sealed := core.WriteEventCaptureFinishForTest(first)
	var late sync.WaitGroup
	for range 8 {
		late.Go(func() { events.ObserveCommitted(context.WithoutCancel(one), model.Event{ID: 3}) })
	}
	late.Wait()
	if !slices.Equal(sealed, []int64{1}) || !slices.Equal(core.WriteEventCaptureFinishForTest(first), []int64{1}) || !slices.Equal(core.WriteEventCaptureFinishForTest(second), []int64{2}) {
		t.Fatalf("capture crossed requests, repeated an event or changed after sealing: %v %v %v", sealed, core.WriteEventCaptureIdsForTest(first), core.WriteEventCaptureIdsForTest(second))
	}
}

func TestAKeptAnswerLinksTheDocumentOfTheRequestInHand(t *testing.T) {
	t.Parallel()
	const next, public, internal = `</api/v2/next>; rel="next"`, "</api/v2/openapi>" + core.ServiceDescRel, "</api/internal/openapi>" + core.ServiceDescRel
	for _, answer := range []struct {
		name                 string
		current, kept, links []string
	}{
		{"its own document and the kept links", []string{internal}, []string{public, next}, []string{internal, next}},
		{"no document of its own", nil, []string{public, next}, []string{next}},
		{"no kept link", []string{internal}, nil, []string{internal}},
	} {
		t.Run(answer.name, func(t *testing.T) {
			t.Parallel()
			response := httptest.NewRecorder()
			if answer.current != nil {
				response.Header()["Link"] = answer.current
			}
			kept := http.Header{"Content-Type": {"application/json"}}
			if answer.kept != nil {
				kept["Link"] = answer.kept
			}
			request := httptest.NewRequest(http.MethodPost, "/api/internal/made-up", nil)
			if err := core.DeliverWriteAnswerForTest(response, request, http.StatusOK, kept, []byte("{}\n"), nil); err != nil {
				t.Fatal(err)
			}
			if links := response.Header().Values("Link"); !slices.Equal(links, answer.links) {
				t.Errorf("the answer carries Link %q, want %q", links, answer.links)
			}
		})
	}
}

func TestWriteRecipientsCanonicalArrayNegotiation(t *testing.T) {
	t.Parallel()
	for _, count := range []int{0, 1, 5000} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			value := make([]string, count)
			for index := range value {
				value[index] = fmt.Sprintf("receiving séance 雪 %04d", index)
			}
			original, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			original = append(original, '\n')
			request := httptest.NewRequest(http.MethodPost, "/api/v1/array-write", nil)
			canonical := core.NewKeyedAnswerForTest(core.KeyedAnswerFieldsForTest{W: httptest.NewRecorder(), Request: request})
			api.ServerNameWriteRecipientsForTest((&api.ServerForTest{Server: &core.Server{}}), func(w http.ResponseWriter, r *http.Request) { core.WriteJSON(w, http.StatusOK, value) })(canonical, request)
			stored := bytes.Clone(core.KeyedAnswerBodyForTest(canonical).Bytes())
			if core.KeyedAnswerFinalStatusForTest(canonical) != http.StatusOK || !bytes.Equal(stored, original) {
				t.Fatalf("old SQL reader would receive %d %q, want 200 %q", core.KeyedAnswerFinalStatusForTest(canonical), stored, original)
			}
			for _, preference := range []bool{false, true, false, true} {
				request.Header.Del("Prefer")
				if preference {
					request.Header.Set("Prefer", core.RecipientPreference)
				}
				response := httptest.NewRecorder()
				if err := core.DeliverWriteAnswerForTest(response, request, core.KeyedAnswerFinalStatusForTest(canonical), canonical.Header(), stored, core.KeyedAnswerRecipientsForTest(canonical)); err != nil {
					t.Fatal(err)
				}
				if response.Header().Get(core.CanonicalWriteValueHeaderForTest) != "" {
					t.Fatal("internal canonical marker reached a client")
				}
				if !preference {
					if !bytes.Equal(response.Body.Bytes(), original) || response.Header().Get("Preference-Applied") != "" {
						t.Fatalf("unpreferred answer: %q %v, want %q", response.Body.Bytes(), response.Header(), original)
					}
				} else {
					var answer struct {
						Value      []string               `json:"value"`
						Recipients *model.WriteRecipients `json:"write_recipients"`
					}
					if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(answer.Value, value) || answer.Recipients == nil || !answer.Recipients.Known {
						t.Fatalf("negotiated answer lost its value or audience: %#v", answer)
					}
				}
			}
			if !bytes.Equal(stored, core.KeyedAnswerBodyForTest(canonical).Bytes()) {
				t.Fatal("negotiation changed the kept canonical answer")
			}
		})
	}
}

func TestWriteRecipientsCanonical204Negotiation(t *testing.T) {
	t.Parallel()
	for _, firstPrefers := range []bool{false, true} {
		request := httptest.NewRequest(http.MethodDelete, "/api/v2/follower", nil)
		if firstPrefers {
			request.Header.Set("Prefer", core.RecipientPreference)
		}
		canonical := core.NewKeyedAnswerForTest(core.KeyedAnswerFieldsForTest{W: httptest.NewRecorder(), Request: request})
		api.ServerNameWriteRecipientsForTest((&api.ServerForTest{Server: &core.Server{}}), func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})(canonical, request)
		if core.KeyedAnswerFinalStatusForTest(canonical) != http.StatusNoContent || core.KeyedAnswerBodyForTest(canonical).Len() != 0 || canonical.Header().Get("Content-Type") != "" {
			t.Fatalf("old SQL reader would receive %d %q %v", core.KeyedAnswerFinalStatusForTest(canonical), core.KeyedAnswerBodyForTest(canonical).Bytes(), canonical.Header())
		}
		for _, preferred := range []bool{false, true} {
			request.Header.Del("Prefer")
			if preferred {
				request.Header.Set("Prefer", core.RecipientPreference)
			}
			response := httptest.NewRecorder()
			if err := core.DeliverWriteAnswerForTest(response, request, core.KeyedAnswerFinalStatusForTest(canonical), canonical.Header(), core.KeyedAnswerBodyForTest(canonical).Bytes(), core.KeyedAnswerRecipientsForTest(canonical)); err != nil {
				t.Fatal(err)
			}
			if !preferred {
				if response.Code != http.StatusNoContent || response.Body.Len() != 0 || response.Header().Get("Content-Type") != "" {
					t.Fatalf("unpreferred 204: %d %q %v", response.Code, response.Body.Bytes(), response.Header())
				}
			} else {
				var answer struct {
					Value      json.RawMessage        `json:"value"`
					Recipients *model.WriteRecipients `json:"write_recipients"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != http.StatusOK ||
					string(answer.Value) != "null" || answer.Recipients == nil || !answer.Recipients.Known {
					t.Fatalf("preferred 204: %d %q (%v)", response.Code, response.Body.Bytes(), err)
				}
			}
		}
	}
}

func TestWriteAnswerMergesVaryWithoutLeakingMetadata(t *testing.T) {
	t.Parallel()
	for _, preferred := range []bool{false, true} {
		request := httptest.NewRequest(http.MethodPost, "/", nil)
		if preferred {
			request.Header.Set("Prefer", core.RecipientPreference)
		}
		response := httptest.NewRecorder()
		response.Header().Add("Vary", "Accept-Encoding")
		response.Header().Add("Vary", "Dispatch-Trees, X-Outer")
		headers := http.Header{
			"Vary":                                {"X-Handler, prefer", "Prefer"},
			core.CanonicalWriteValueHeaderForTest: {"OK"},
		}
		if err := core.DeliverWriteAnswerForTest(response, request, http.StatusOK, headers, []byte("[]\n"), &model.WriteRecipients{Known: true}); err != nil {
			t.Fatal(err)
		}
		counts := map[string]int{}
		for _, line := range response.Header().Values("Vary") {
			for _, name := range strings.Split(line, ",") {
				counts[strings.ToLower(strings.TrimSpace(name))]++
			}
		}
		for _, name := range []string{"accept-encoding", "dispatch-trees", "x-outer", "x-handler", "prefer"} {
			if counts[name] != 1 {
				t.Errorf("Vary %s occurs %d times: %v", name, counts[name], response.Header().Values("Vary"))
			}
		}
		if response.Header().Get(core.CanonicalWriteValueHeaderForTest) != "" {
			t.Fatal("internal canonical marker reached a client")
		}
	}
}

func TestKeyedRecipientAnswersKeepRollbackWireShape(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		status int
		body   any
		want   string
	}{
		{"204", http.StatusNoContent, nil, ""},
		{"array", http.StatusOK, []string{"<>&", "séance 雪"}, "[\"\\u003c\\u003e\\u0026\",\"séance 雪\"]\n"},
	} {
		for _, firstPrefers := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/firstPrefers=%t", row.name, firstPrefers), func(t *testing.T) {
				var rig *testserver.KeyedRig
				rig = testserver.NewKeyedRig(t, func(_ int32, w http.ResponseWriter, r *http.Request) {
					api.ServerNameWriteRecipientsForTest(rig.Server, func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Add("Vary", "X-Handler")
						if row.status == http.StatusNoContent {
							w.WriteHeader(row.status)
						} else {
							core.WriteJSON(w, row.status, row.body)
						}
					})(w, r)
				})
				handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Add("Vary", "Accept-Encoding")
					w.Header().Add("Vary", "Dispatch-Trees")
					rig.Handler.ServeHTTP(w, r)
				})
				for attempt, preferred := range []bool{firstPrefers, !firstPrefers, firstPrefers} {
					request := httptest.NewRequest(http.MethodPost, "/test/a/writes", nil)
					request.Header.Set("X-Dispatch-User", "alice")
					request.Header.Set("Idempotency-Key", "wire-shape")
					if preferred {
						request.Header.Set("Prefer", core.RecipientPreference)
					}
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request)
					if !preferred {
						if response.Code != row.status || response.Body.String() != row.want {
							t.Fatalf("unpreferred answer: %d %q; want %d %q", response.Code, response.Body.String(), row.status, row.want)
						}
					} else {
						var envelope struct {
							Value      json.RawMessage        `json:"value"`
							Recipients *model.WriteRecipients `json:"write_recipients"`
						}
						if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || response.Code != http.StatusOK ||
							envelope.Recipients == nil || !envelope.Recipients.Known {
							t.Fatalf("preferred answer: %d %q (%v)", response.Code, response.Body.String(), err)
						}
					}
					if apitest.Replayed(response) != (attempt > 0) || rig.Runs.Load() != 1 {
						t.Fatalf("attempt %d: replayed=%t runs=%d", attempt, apitest.Replayed(response), rig.Runs.Load())
					}
					var status int
					var headers http.Header
					var body []byte
					if err := rig.Database.Pool.QueryRow(t.Context(), `
						select status, headers, response from request_keys where login = 'alice' and idempotency_key = 'wire-shape'
					`).Scan(&status, &headers, &body); err != nil {
						t.Fatal(err)
					}
					if status != row.status || string(body) != row.want {
						t.Fatalf("rollback SQL reader: %d %q; want %d %q", status, body, row.status, row.want)
					}
					requestkit.TakeSuccessorValuesForTest(headers)
					requestkit.TakeFilePickerUploadForTest(headers)
					for name := range headers {
						if strings.Contains(name, " ") || strings.EqualFold(name, core.CanonicalWriteValueHeaderForTest) {
							t.Fatalf("rollback reader exposes private metadata: %q", name)
						}
					}
					for _, name := range []string{"Accept-Encoding", "Dispatch-Trees", "X-Handler", "Prefer"} {
						if !strings.Contains(strings.Join(headers.Values("Vary"), ","), name) {
							t.Fatalf("rollback reader loses Vary %s: %v", name, headers)
						}
					}
				}
			})
		}
	}
}

func TestWriteRecipientsDeliverAnArrayPastTheKeptLimit(t *testing.T) {
	t.Parallel()
	value := []string{strings.Repeat("x", core.KeyedAnswerKeptForTest)}
	for _, preferred := range []bool{false, true} {
		request := httptest.NewRequest(http.MethodPost, "/array", nil)
		if preferred {
			request.Header.Set("Prefer", core.RecipientPreference)
		}
		response := httptest.NewRecorder()
		answer := core.NewKeyedAnswerForTest(core.KeyedAnswerFieldsForTest{W: response, Request: request})
		api.ServerNameWriteRecipientsForTest((&api.ServerForTest{Server: &core.Server{}}), func(w http.ResponseWriter, _ *http.Request) {
			core.WriteJSON(w, http.StatusOK, value)
		})(answer, request)
		core.KeyedAnswerDeliverForTest(answer)
		if !core.KeyedAnswerPassedForTest(answer) || core.KeyedAnswerBodyForTest(answer).Len() != 0 || response.Code != http.StatusOK {
			t.Fatalf("large answer: passed=%t kept=%d status=%d", core.KeyedAnswerPassedForTest(answer), core.KeyedAnswerBodyForTest(answer).Len(), response.Code)
		}
		if !preferred {
			want := "[\"" + value[0] + "\"]\n"
			if response.Body.String() != want {
				t.Fatal("large unpreferred array lost its bytes")
			}
		} else {
			var envelope struct {
				Value      []string               `json:"value"`
				Recipients *model.WriteRecipients `json:"write_recipients"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil ||
				!slices.Equal(envelope.Value, value) || envelope.Recipients == nil || !envelope.Recipients.Known {
				t.Fatalf("large preferred answer lost its value or recipients (%v)", err)
			}
		}
	}
}
