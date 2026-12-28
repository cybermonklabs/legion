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
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func TestWriteRecipientsReadCommittedEventsWithTheCurrentViewer(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: routeViewerTracer{}})
	create := func(t *testing.T, version, project string, resolves int) {
		t.Helper()
		census := &routeViewerCensus{}
		request := newDispatchRequest(t, http.MethodPost, "/api/"+version+"/projects",
			map[string]string{"key": project, "name": "Committed receipt"}, "alice")
		request = request.WithContext(context.WithValue(request.Context(), routeViewerCensusKey{}, census))
		response := serveAnswer(t, handler, request)
		if response.Code != http.StatusCreated {
			t.Fatalf("create project: %d %s", response.Code, response.Body)
		}
		var answer writeRecipientFields
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		var eventID int64
		if err := database.Pool.QueryRow(t.Context(), `select id from events where project_key = $1 and type = 'project.created'`, project).Scan(&eventID); err != nil {
			t.Fatal(err)
		}
		if answer.Recipients == nil || !slices.Equal(answer.Recipients.EventIDs, []int64{eventID}) {
			t.Fatalf("created project lost its committed event %d: %s", eventID, response.Body)
		}
		ordinary, snapshots := census.resolutions()
		if ordinary != resolves || len(snapshots) != 0 {
			t.Fatalf("create resolved its viewer %d ordinary times and %v times in snapshots, want %d and none",
				ordinary, snapshots, resolves)
		}
	}
	for _, version := range []string{"v1", "v2"} {
		t.Run(version+", every project public", func(t *testing.T) { create(t, version, "OPEN"+strings.TrimPrefix(version, "v"), 1) })
	}
	seedExec(t, database, "seed a private project",
		`insert into projects (key, name, default_assignee, visibility, owner) values ('CLOSED', 'Closed', 'alice', 'private', 'alice')`)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version+", a private project", func(t *testing.T) { create(t, version, "RECEIPT"+strings.TrimPrefix(version, "v"), 2) })
	}
	ctx := withRequestViewer(served.requestContext(t.Context()), model.BrowserActor("bob"))
	before, err := served.requestViewer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seedExec(t, database, "make an existing receipt private",
		`update projects set visibility = 'private', owner = 'alice' where key = 'RECEIPT1'`)
	var hidden, visible int64
	if err := database.Pool.QueryRow(t.Context(), `
		select (select id from events where project_key = 'RECEIPT1' and type = 'project.created'),
			(select id from events where project_key = 'RECEIPT2' and type = 'project.created')
	`).Scan(&hidden, &visible); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(before.Sees, "RECEIPT1") {
		t.Fatal("the request did not cache its viewer before access changed")
	}
	receipt := served.writeRecipients(ctx, []int64{hidden, visible})
	if receipt.Known || !slices.Equal(receipt.EventIDs, []int64{visible}) || len(receipt.Items) != 0 {
		t.Fatalf("current reader's receipt disclosed a hidden event or lost its visible event: %+v", receipt)
	}
	var role string
	if err := served.deps.Store.Pool.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
		t.Fatalf("the receipt's request store runs as %q, %v; want %s", role, err, store.RequestRole)
	}
	failed, cancel := context.WithCancel(ctx)
	cancel()
	receipt = served.writeRecipients(failed, []int64{hidden, visible})
	if receipt.Known || len(receipt.EventIDs) != 0 || len(receipt.Items) != 0 {
		t.Fatalf("a failed current-reader read exposed receipt data: %+v", receipt)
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
