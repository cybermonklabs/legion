//go:build testhooks

package routes_test

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// endedBody says when the server has read a body to its end.
type endedBody struct {
	io.Reader
	once  sync.Once
	ended chan struct{}
}

func (b *endedBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err != nil {
		b.once.Do(func() { close(b.ended) })
	}
	return n, err
}

func (b *endedBody) Close() error { return nil }

// withLargeBody makes the body of sending longer than core.LargeBodyBytes with bytes that no reader
// takes for content: spaces after a JSON value, or after a form's last boundary.
func withLargeBody(t *testing.T, sending *http.Request) (*http.Request, <-chan struct{}) {
	t.Helper()
	sent, err := io.ReadAll(sending.Body)
	if err != nil {
		t.Fatal(err)
	}
	sent = append(sent, bytes.Repeat([]byte(" "), core.LargeBodyBytes)...)
	body := &endedBody{Reader: bytes.NewReader(sent), ended: make(chan struct{})}
	sending.Body, sending.ContentLength = body, int64(len(sent))
	return sending, body.ended
}

// holdLargeBody holds one write to the room for large bodies: with no room it is refused with
// 503 REQUEST_BODIES_BUSY, and sent again under its key it waits, holding no database connection,
// and answers want once there is room.
func holdLargeBody(t *testing.T, tour *testserver.RouteTour, send func() *http.Request, want int, hold func(*httptest.ResponseRecorder)) {
	t.Helper()
	bodies := api.ServerLargeBodiesForTest(tour.Served)
	leave, err := bodies.Enter(t.Context(), core.LargeBodyRoom)
	if err != nil {
		t.Fatalf("fill the room: %v", err)
	}
	leaveOnce := sync.OnceFunc(leave)
	defer leaveOnce()

	bodies.Wait = time.Millisecond
	sending, _ := withLargeBody(t, send())
	refused := tour.Serve(sending)
	hold(refused)
	if got := refused.Header().Get("Retry-After"); got != "5" {
		t.Errorf("Retry-After = %q, want 5", got)
	}

	bodies.Wait = time.Hour
	sending, ended := withLargeBody(t, send())
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- tour.Serve(sending) }()
	select {
	case <-ended:
	case answer := <-answered:
		t.Fatalf("with no room it answered %d %s before it read its body to the end", answer.Code, answer.Body.String())
	}
	testwait.UntilBeforeAnswer(t, "the waiting request holds no database connection", "the write", answered, func() (struct{}, bool) {
		return struct{}{}, tour.Database.Pool.Stat().AcquiredConns() == 0
	})
	leaveOnce()
	if answer := testwait.Receive(t, "the write's answer once there is room", answered); answer.Code != want || apitest.Replayed(answer) {
		t.Errorf("once there is room: answered %d %s (replayed %v), want %d", answer.Code, answer.Body.String(), apitest.Replayed(answer), want)
	}
	bodies.Wait = time.Second
	leave, err = bodies.Enter(t.Context(), core.LargeBodyRoom)
	if err != nil {
		t.Fatalf("the answered write kept its room: %v", err)
	}
	leave()
}

func TestALargeBodyWaitsForRoomOnEveryV2Route(t *testing.T) {
	t.Parallel()
	limits := map[string]int64{}
	for _, route := range apptest.ReadOnlyTable() {
		limits[route.Method+" "+route.Pattern] = route.BodyLimit.Bytes
	}
	for group := range heldGroups {
		t.Run(fmt.Sprintf("group %d of %d", group+1, heldGroups), func(t *testing.T) {
			t.Parallel()
			shared := testserver.NewRouteTourServing(t, apptest.RegisterModules)
			contract := testserver.NewTourContract(t)
			seen := map[string]bool{}
			for _, step := range testserver.TourSteps() {
				if seen[step.Route()] || limits[step.Route()] < 2*core.LargeBodyBytes {
					continue
				}
				seen[step.Route()] = true
				if len(seen)%heldGroups != group {
					continue
				}
				t.Run(step.NameMethod(), func(t *testing.T) {
					route := shared.StepRoute(t, step)
					tour, request := step.SetupMethod(t, shared)
					if request.Body == nil {
						return
					}
					key := ""
					if core.KeyedMethodForTest(route) {
						key = uuid.NewString()
					}
					holdLargeBody(t, tour, func() *http.Request { return tour.Request(t, route, request, key) }, step.Status, func(refused *httptest.ResponseRecorder) {
						contract.HoldRefusalAnswer(t, route, refused, apicode.RequestBodiesBusy)
					})
				})
			}
		})
	}
}

func TestALargeBodyWaitsForRoomUnderV1(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules)
	project := tour.Project(t)
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues", map[string]string{"project": project, "title": "Large bodies"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue: %d %s", created.Code, created.Body.String())
	}
	// Each issue has a title that shares no word with another's, or its create is refused as a near copy.
	issue := func(title string) string { return `{"project":"` + project + `","title":"` + title + `"}` }
	upload := func(name string) (body, contentType string) {
		form, contentType, err := apitest.MultipartUpload(map[string]string{"name": name}, name, "text/markdown", []byte("# Notes\n"))
		if err != nil {
			t.Fatal(err)
		}
		return form.String(), contentType
	}
	form, formType := upload("notes.md")
	keyedForm, keyedFormType := upload("plans.md")
	artifacts := "/api/v1/issues/" + apitest.DecodeBody[model.Issue](t, created).Key + "/artifacts"
	const issues, documents = `select count(*) from issues where title = $1`, `select count(*) from artifacts where name = $1`
	for _, row := range []struct{ name, target, contentType, body, key, count, saved string }{
		{"an issue", "/api/v1/issues", "application/json", issue("Kettle"), "", issues, "Kettle"},
		{"an issue under a key", "/api/v1/issues", "application/json", issue("Lantern"), uuid.NewString(), issues, "Lantern"},
		{"a form", artifacts, formType, form, "", documents, "notes.md"},
		{"a form under a key", artifacts, keyedFormType, keyedForm, uuid.NewString(), documents, "plans.md"},
	} {
		t.Run(row.name, func(t *testing.T) {
			send := func() *http.Request {
				sending := httptest.NewRequest(http.MethodPost, row.target, strings.NewReader(row.body))
				sending.Header.Set("Content-Type", row.contentType)
				sending.Header.Set("X-Dispatch-User", "alice")
				if row.key != "" {
					sending.Header.Set(contracts.IdempotencyKeyHeader, row.key)
				}
				return sending
			}
			holdLargeBody(t, tour, send, http.StatusCreated, func(refused *httptest.ResponseRecorder) {
				if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusServiceUnavailable || code != "REQUEST_BODIES_BUSY" {
					t.Fatalf("with no room: answered %d %s, want 503 REQUEST_BODIES_BUSY", refused.Code, refused.Body.String())
				}
			})
			if row.key != "" {
				repeated, _ := withLargeBody(t, send())
				if again := tour.Serve(repeated); again.Code != http.StatusCreated || !apitest.Replayed(again) {
					t.Errorf("sent once more under its key: answered %d %s (replayed %v), want the saved 201", again.Code, again.Body.String(), apitest.Replayed(again))
				}
			}
			var saved int
			if err := tour.Database.Pool.QueryRow(t.Context(), row.count, row.saved).Scan(&saved); err != nil {
				t.Fatal(err)
			}
			if saved != 1 {
				t.Errorf("the database holds %d of %q, want one", saved, row.saved)
			}
		})
	}

	t.Run("a body of the longest length that never waits", func(t *testing.T) {
		bodies := api.ServerLargeBodiesForTest(tour.Served)
		leave, err := bodies.Enter(t.Context(), core.LargeBodyRoom)
		if err != nil {
			t.Fatal(err)
		}
		defer leave()
		bodies.Wait = time.Millisecond
		sending := httptest.NewRequest(http.MethodPost, "/api/v1/issues", strings.NewReader(fmt.Sprintf("%-*s", core.LargeBodyBytes, issue("Harbour"))))
		sending.Header.Set("Content-Type", "application/json")
		sending.Header.Set("X-Dispatch-User", "alice")
		if answer := tour.Serve(sending); answer.Code != http.StatusCreated {
			t.Errorf("with no room: answered %d %s, want 201", answer.Code, answer.Body.String())
		}
	})
}

func TestALargeBodyThatIsRefusedIsLogged(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Logger: logger, Register: apptest.RegisterModules})
	issue := testserver.CreateTestIssue(t, handler, "LARGE", "Refused bodies")
	bodies := api.ServerLargeBodiesForTest(served)
	leave, err := bodies.Enter(t.Context(), core.LargeBodyRoom)
	if err != nil {
		t.Fatal(err)
	}
	defer leave()
	bodies.Wait = time.Millisecond

	form, contentType, err := apitest.MultipartUpload(map[string]string{"name": "scan.bin"}, "scan.bin", "application/octet-stream", make([]byte, 2*core.MaxJSONRequestBytes))
	if err != nil {
		t.Fatal(err)
	}
	size := form.Len()
	sending := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", form)
	sending.Header.Set("Content-Type", contentType)
	sending.Header.Set("X-Dispatch-User", "alice")
	refused := httptest.NewRecorder()
	handler.ServeHTTP(refused, sending)
	if refused.Code != http.StatusServiceUnavailable {
		t.Fatalf("with no room: answered %d %s, want 503", refused.Code, refused.Body.String())
	}

	var lines []string
	for line := range strings.Lines(logged.String()) {
		if strings.Contains(line, "refuse a large request body") {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("one refusal wrote %d lines: %q", len(lines), lines)
	}
	apitest.Carries(t, lines[0], fmt.Sprintf("bytes=%d", size))
	if !strings.Contains(lines[0], " waited=") || !strings.Contains(lines[0], " operation=") {
		t.Errorf("the line %q names no wait or no operation", lines[0])
	}
}
