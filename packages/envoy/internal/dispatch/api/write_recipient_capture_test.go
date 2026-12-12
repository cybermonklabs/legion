package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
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
			request := httptest.NewRequest(http.MethodPost, "/api/v1/array-write", nil)
			canonical := &keyedAnswer{w: httptest.NewRecorder(), request: request}
			(&server{}).nameWriteRecipients(func(w http.ResponseWriter, r *http.Request) { WriteJSON(w, http.StatusOK, value) })(canonical, request)
			stored := bytes.Clone(canonical.body.Bytes())
			for _, preference := range []bool{false, true, false, true} {
				request.Header.Del("Prefer")
				if preference {
					request.Header.Set("Prefer", recipientPreference)
				}
				response := httptest.NewRecorder()
				if err := deliverWriteAnswer(response, request, canonical.finalStatus(), canonical.Header().Clone(), stored); err != nil {
					t.Fatal(err)
				}
				if response.Header().Get(canonicalWriteValueHeader) != "" {
					t.Fatal("internal canonical marker reached a client")
				}
				if !preference {
					if !bytes.Equal(bytes.TrimSpace(response.Body.Bytes()), original) {
						t.Fatal("old reader received a representation envelope")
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
	var answer struct {
		Value []string `json:"value"`
	}
	if err := json.Unmarshal(canonical.body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(answer.Value, []string{"as answered"}) {
		t.Fatalf("the held answer holds %q, want the value as the handler answered it: %s", answer.Value, canonical.body.Bytes())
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
