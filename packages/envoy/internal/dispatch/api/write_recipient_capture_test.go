package api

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

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestWriteRecipientCaptureIsolatedDeduplicatedAndSealed(t *testing.T) {
	t.Parallel()
	first, second := &writeEventCapture{}, &writeEventCapture{}
	one := events.WithCommittedObserver(context.Background(), first.observe)
	two := events.WithCommittedObserver(context.Background(), second.observe)
	events.ObserveCommitted(one, model.Event{ID: 1}, model.Event{ID: 1})
	events.ObserveCommitted(two, model.Event{ID: 2})
	sealed := first.finish()
	var late sync.WaitGroup
	for range 8 {
		late.Go(func() { events.ObserveCommitted(context.WithoutCancel(one), model.Event{ID: 3}) })
	}
	late.Wait()
	if !slices.Equal(sealed, []int64{1}) || !slices.Equal(first.finish(), []int64{1}) || !slices.Equal(second.finish(), []int64{2}) {
		t.Fatalf("capture crossed requests, repeated an event or changed after sealing: %v %v %v", sealed, first.ids, second.ids)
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
			canonical := &keyedAnswer{w: httptest.NewRecorder(), request: request}
			(&server{}).nameWriteRecipients(func(w http.ResponseWriter, r *http.Request) { WriteJSON(w, http.StatusOK, value) })(canonical, request)
			stored := bytes.Clone(canonical.body.Bytes())
			if canonical.finalStatus() != http.StatusOK || !bytes.Equal(stored, original) {
				t.Fatalf("old SQL reader would receive %d %q, want 200 %q", canonical.finalStatus(), stored, original)
			}
			for _, preference := range []bool{false, true, false, true} {
				request.Header.Del("Prefer")
				if preference {
					request.Header.Set("Prefer", recipientPreference)
				}
				response := httptest.NewRecorder()
				if err := deliverWriteAnswer(response, request, canonical.finalStatus(), canonical.Header(), stored, canonical.recipients); err != nil {
					t.Fatal(err)
				}
				if response.Header().Get(canonicalWriteValueHeader) != "" {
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
			if !bytes.Equal(stored, canonical.body.Bytes()) {
				t.Fatal("negotiation changed the kept canonical answer")
			}
		})
	}
}

// A success answer that names its recipients is held until the handler has returned
// (answerNamed), and it holds the bytes the handler answered with: a handler that changes the value
// it answered with before it returns changes nothing of its answer.
func TestAHeldWriteAnswerKeepsTheValueAsTheHandlerAnsweredIt(t *testing.T) {
	t.Parallel()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/array-write", nil)
	canonical := &keyedAnswer{w: httptest.NewRecorder(), request: request}
	(&server{}).nameWriteRecipients(func(w http.ResponseWriter, r *http.Request) {
		value := []string{"as answered"}
		WriteJSON(w, http.StatusOK, value)
		value[0] = "changed after the answer"
	})(canonical, request)
	// A kept answer holds the canonical value itself, with its recipients beside it
	// (keyedAnswer.recipients), so the bytes held are the value.
	var answer []string
	if err := json.Unmarshal(canonical.body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(answer, []string{"as answered"}) {
		t.Fatalf("the held answer holds %q, want the value as the handler answered it: %s", answer, canonical.body.Bytes())
	}
}

// An attempt's answer past writeAttemptAnswerHeld passes through as it comes (writeHeader), and its
// Vary values join the client's, which compressAnswers and varyOnDisplayTrees named, rather than
// replacing them (copyAnswerHeaders).
func TestAnAnswerPastTheHeldBoundKeepsTheClientsVary(t *testing.T) {
	t.Parallel()
	client := httptest.NewRecorder()
	client.Header().Add("Vary", "Accept-Encoding")
	client.Header().Add("Vary", displayTreesHeader)
	answer := &keyedAnswer{w: client, request: httptest.NewRequest(http.MethodPost, "/api/v1/array-write", nil), followsClient: true}
	answer.Header().Add("Vary", "Prefer")
	body := bytes.Repeat([]byte("x"), writeAttemptAnswerHeld+1)
	if _, err := answer.Write(body); err != nil {
		t.Fatal(err)
	}
	if client.Body.Len() != len(body) {
		t.Fatalf("the client got %d bytes, want the %d the answer wrote past the bound", client.Body.Len(), len(body))
	}
	if got := slices.Sorted(slices.Values(client.Header().Values("Vary"))); !slices.Equal(got, []string{"Accept-Encoding", displayTreesHeader, "Prefer"}) {
		t.Fatalf("Vary = %q, want Accept-Encoding, Dispatch-Trees and Prefer, each once", got)
	}
}

func TestWriteRecipientsCanonical204Negotiation(t *testing.T) {
	t.Parallel()
	for _, firstPrefers := range []bool{false, true} {
		request := httptest.NewRequest(http.MethodDelete, "/api/v2/follower", nil)
		if firstPrefers {
			request.Header.Set("Prefer", recipientPreference)
		}
		canonical := &keyedAnswer{w: httptest.NewRecorder(), request: request}
		(&server{}).nameWriteRecipients(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})(canonical, request)
		if canonical.finalStatus() != http.StatusNoContent || canonical.body.Len() != 0 || canonical.Header().Get("Content-Type") != "" {
			t.Fatalf("old SQL reader would receive %d %q %v", canonical.finalStatus(), canonical.body.Bytes(), canonical.Header())
		}
		for _, preferred := range []bool{false, true} {
			request.Header.Del("Prefer")
			if preferred {
				request.Header.Set("Prefer", recipientPreference)
			}
			response := httptest.NewRecorder()
			if err := deliverWriteAnswer(response, request, canonical.finalStatus(), canonical.Header(), canonical.body.Bytes(), canonical.recipients); err != nil {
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
			request.Header.Set("Prefer", recipientPreference)
		}
		response := httptest.NewRecorder()
		response.Header().Add("Vary", "Accept-Encoding")
		response.Header().Add("Vary", "Dispatch-Trees, X-Outer")
		headers := http.Header{
			"Vary":                    {"X-Handler, prefer", "Prefer"},
			canonicalWriteValueHeader: {"OK"},
		}
		if err := deliverWriteAnswer(response, request, http.StatusOK, headers, []byte("[]\n"), &model.WriteRecipients{Known: true}); err != nil {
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
		if response.Header().Get(canonicalWriteValueHeader) != "" {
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
				var rig *keyedRig
				rig = newKeyedRig(t, func(_ int32, w http.ResponseWriter, r *http.Request) {
					rig.server.nameWriteRecipients(func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Add("Vary", "X-Handler")
						if row.status == http.StatusNoContent {
							w.WriteHeader(row.status)
						} else {
							WriteJSON(w, row.status, row.body)
						}
					})(w, r)
				})
				handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Add("Vary", "Accept-Encoding")
					w.Header().Add("Vary", "Dispatch-Trees")
					rig.handler.ServeHTTP(w, r)
				})
				for attempt, preferred := range []bool{firstPrefers, !firstPrefers, firstPrefers} {
					request := httptest.NewRequest(http.MethodPost, "/test/a/writes", nil)
					request.Header.Set("X-Dispatch-User", "alice")
					request.Header.Set("Idempotency-Key", "wire-shape")
					if preferred {
						request.Header.Set("Prefer", recipientPreference)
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
					if replayed(response) != (attempt > 0) || rig.runs.Load() != 1 {
						t.Fatalf("attempt %d: replayed=%t runs=%d", attempt, replayed(response), rig.runs.Load())
					}
					var status int
					var headers http.Header
					var body []byte
					if err := rig.database.Pool.QueryRow(t.Context(), `
						select status, headers, response from request_keys where login = 'alice' and idempotency_key = 'wire-shape'
					`).Scan(&status, &headers, &body); err != nil {
						t.Fatal(err)
					}
					if status != row.status || string(body) != row.want {
						t.Fatalf("rollback SQL reader: %d %q; want %d %q", status, body, row.status, row.want)
					}
					takeSuccessorValues(headers)
					takeFilePickerUpload(headers)
					for name := range headers {
						if strings.Contains(name, " ") || strings.EqualFold(name, canonicalWriteValueHeader) {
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
	value := []string{strings.Repeat("x", keyedAnswerKept)}
	for _, preferred := range []bool{false, true} {
		request := httptest.NewRequest(http.MethodPost, "/array", nil)
		if preferred {
			request.Header.Set("Prefer", recipientPreference)
		}
		response := httptest.NewRecorder()
		answer := &keyedAnswer{w: response, request: request}
		(&server{}).nameWriteRecipients(func(w http.ResponseWriter, _ *http.Request) {
			WriteJSON(w, http.StatusOK, value)
		})(answer, request)
		answer.deliver()
		if !answer.passed || answer.body.Len() != 0 || response.Code != http.StatusOK {
			t.Fatalf("large answer: passed=%t kept=%d status=%d", answer.passed, answer.body.Len(), response.Code)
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
