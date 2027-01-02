//go:build testhooks

package routes_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
	sent = append(sent, bytes.Repeat([]byte(" "), core.LargeBodyBytes+1)...)
	body := &endedBody{Reader: bytes.NewReader(sent), ended: make(chan struct{})}
	sending.Body, sending.ContentLength = body, int64(len(sent))
	return sending, body.ended
}

// storedState is what the database holds once the server and its relay rest.
type storedState struct {
	tables   map[string]string
	proofs   map[apitest.DpopProof]bool
	owners   map[string]bool
	sessions map[string]string
}

type fingerprintedTour struct {
	*testserver.RouteTour
	fingerprints *pgx.Conn
}

func fingerprinted(t *testing.T, tour *testserver.RouteTour) fingerprintedTour {
	t.Helper()
	conn, err := pgx.ConnectConfig(t.Context(), tour.Database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("open a connection for the fingerprints of the tour's database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return fingerprintedTour{RouteTour: tour, fingerprints: conn}
}

func storedStateOf(t *testing.T, tour fingerprintedTour) storedState {
	t.Helper()
	settleWrites(t, tour.Served)
	testserver.AwaitRelayAndOutboxIdle(t, tour.Database)
	return storedState{
		tables:   apitest.DatabaseFingerprintOn(t, tour.fingerprints),
		proofs:   apitest.DpopProofRows(t, tour.Database),
		owners:   apitest.SessionOwnerRows(t, tour.Database),
		sessions: apitest.AgentSessionRows(t, tour.Database),
	}
}

func noRoomForLargeBodies(t *testing.T, bodies *core.LargeBodies) (leave func()) {
	t.Helper()
	bodies.Wait = 0
	leave, err := bodies.Enter(t.Context(), core.LargeBodyRoom)
	if err != nil {
		t.Fatalf("fill the room: %v", err)
	}
	bodies.Wait = time.Millisecond
	return leave
}

// holdLargeBody holds one write to the room for large bodies: with no room it is refused with
// 503 REQUEST_BODIES_BUSY and stores nothing under each of keys, of which "" is none. Sent again under
// the last of them it waits, holding no database connection, and answers want once there is room. A
// want of 0 is any answer that is not for want of room.
func holdLargeBody(t *testing.T, tour fingerprintedTour, request testserver.TourRequest, keys []string, send func(key string) *http.Request, want int, hold func(*httptest.ResponseRecorder)) {
	t.Helper()
	bodies := api.ServerLargeBodiesForTest(tour.Served)
	leave := noRoomForLargeBodies(t, bodies)
	leaveOnce := sync.OnceFunc(leave)
	defer leaveOnce()
	if _, err := tour.Database.Pool.Exec(t.Context(), `update agent_tokens set last_used_at = now()`); err != nil {
		t.Fatalf("stamp the personal tokens' last use: %v", err)
	}
	before := storedStateOf(t, tour)
	for _, key := range keys {
		sending, _ := withLargeBody(t, send(key))
		proof, carried := apitest.DpopProofOf(t, sending)
		refused := tour.Serve(sending)
		hold(refused)
		if got := refused.Header().Get("Retry-After"); got != "5" {
			t.Errorf("Retry-After = %q, want 5", got)
		}
		after := storedStateOf(t, tour)
		next := after
		next.tables = maps.Clone(after.tables)
		apitest.AllowTheUseOf(tour.WriterSession(request), before.tables, after.tables, before.sessions, after.sessions)
		for _, problem := range apitest.RefusedWriteProblems(before.tables, after.tables, before.proofs, after.proofs,
			before.owners, after.owners, proof, carried, tour.ExpectedTie(request.As.Token)) {
			t.Errorf("the refused write under the key %q %s", key, problem)
		}
		before = next
	}

	bodies.Wait = time.Hour
	sending, ended := withLargeBody(t, send(keys[len(keys)-1]))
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
	answer := testwait.Receive(t, "the write's answer once there is room", answered)
	if want == 0 && answer.Code != http.StatusServiceUnavailable {
		want = answer.Code
	}
	if answer.Code != want || apitest.Replayed(answer) {
		t.Errorf("once there is room: answered %d %s (replayed %v), want %d", answer.Code, answer.Body.String(), apitest.Replayed(answer), want)
	}
	bodies.Wait = time.Second
	leave, err := bodies.Enter(t.Context(), core.LargeBodyRoom)
	if err != nil {
		t.Fatalf("the answered write kept its room: %v", err)
	}
	leave()
}

// refusesAnyBody is the route that refuses a request for having a body, before it reads one.
const refusesAnyBody = "PUT /api/v2/going-runs/{id}/reversal"

const heldGroups = 8

// A route that takes no body reads one only for the key of its request, so it waits only under a key.
func TestALargeBodyWaitsForRoomOnEveryV2Route(t *testing.T) {
	t.Parallel()
	reads := map[string]bool{}
	for _, route := range apptest.ReadOnlyTable() {
		reads[route.Method+" "+route.Pattern] = route.BodyLimit.Bytes >= 2*core.LargeBodyBytes &&
			(route.Body.Kind != requestkit.BodyNoneForTest || usecases.KeyedMethodForTest(route))
	}
	var waiting []string
	steps := map[string][]testserver.TourStep{}
	for _, step := range testserver.TourSteps() {
		if !reads[step.Route()] || step.Route() == refusesAnyBody {
			continue
		}
		if steps[step.Route()] == nil {
			waiting = append(waiting, step.Route())
		}
		steps[step.Route()] = append(steps[step.Route()], step)
	}
	contract := testserver.NewTourContract(t)
	for group := range heldGroups {
		t.Run(fmt.Sprintf("group %d of %d", group+1, heldGroups), func(t *testing.T) {
			t.Parallel()
			shared := testserver.NewRouteTourServing(t, apptest.RegisterModules)
			sharedHeld := fingerprinted(t, shared)
			for index := group; index < len(waiting); index += heldGroups {
				t.Run(waiting[index], func(t *testing.T) {
					step, tour, request := stepWithBody(t, shared, steps[waiting[index]])
					route := shared.StepRoute(t, step)
					keys := []string{""}
					if usecases.KeyedMethodForTest(route) {
						keys = append(keys, uuid.NewString())
					}
					if route.Body.Kind == requestkit.BodyNoneForTest {
						keys = keys[1:]
					}
					want := step.Status
					if request.Body == nil {
						want = 0
					}
					held := sharedHeld
					if tour != shared {
						held = fingerprinted(t, tour)
					}
					holdLargeBody(t, held, request, keys, func(key string) *http.Request { return tour.Request(t, route, request, key) }, want, func(refused *httptest.ResponseRecorder) {
						contract.HoldRefusalAnswer(t, route, refused, apicode.RequestBodiesBusy)
					})
				})
			}
		})
	}
}

// stepWithBody sets up the first of a route's steps that sends a body, or the last of them where none
// does: withLargeBody then gives that one a body of blanks, which its route may refuse.
func stepWithBody(t *testing.T, shared *testserver.RouteTour, steps []testserver.TourStep) (step testserver.TourStep, tour *testserver.RouteTour, request testserver.TourRequest) {
	t.Helper()
	for _, step = range steps {
		if tour, request = step.SetupMethod(t, shared); request.Body != nil {
			return step, tour, request
		}
	}
	return step, tour, request
}

func TestALargeBodyWaitsForRoomUnderV1(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules)
	held := fingerprinted(t, tour)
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
			send := func(key string) *http.Request {
				sending := httptest.NewRequest(http.MethodPost, row.target, strings.NewReader(row.body))
				sending.Header.Set("Content-Type", row.contentType)
				sending.Header.Set("X-Dispatch-User", "alice")
				if key != "" {
					sending.Header.Set(contracts.IdempotencyKeyHeader, key)
				}
				return sending
			}
			holdLargeBody(t, held, testserver.TourRequest{}, slices.Compact([]string{"", row.key}), send, http.StatusCreated, func(refused *httptest.ResponseRecorder) {
				if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusServiceUnavailable || code != "REQUEST_BODIES_BUSY" {
					t.Fatalf("with no room: answered %d %s, want 503 REQUEST_BODIES_BUSY", refused.Code, refused.Body.String())
				}
			})
			if row.key != "" {
				repeated, _ := withLargeBody(t, send(row.key))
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

	t.Run("a body past its route's limit", func(t *testing.T) {
		bodies := api.ServerLargeBodiesForTest(tour.Served)
		leave := noRoomForLargeBodies(t, bodies)
		defer leave()
		// The read of a body stops one byte past the limit, so only a body of that length shows its end there.
		sent := issue("Quarry")
		long := strings.NewReader(sent + strings.Repeat(" ", int(core.MaxJSONRequestBytes)+1-len(sent)))
		sending := httptest.NewRequest(http.MethodPost, "/api/v1/issues", iotest.DataErrReader(long))
		sending.Header.Set("Content-Type", "application/json")
		sending.Header.Set("X-Dispatch-User", "alice")
		if answer := tour.Serve(sending); answer.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("with no room: answered %d %s, want 413", answer.Code, answer.Body.String())
		}
	})

	t.Run("a whole form whose body ends in an error", func(t *testing.T) {
		form, formType := upload("harbour.md")
		send := func() *http.Request {
			sending := httptest.NewRequest(http.MethodPost, artifacts, io.MultiReader(
				strings.NewReader(form+strings.Repeat(" ", core.LargeBodyBytes+1)), iotest.ErrReader(io.ErrUnexpectedEOF)))
			sending.Header.Set("Content-Type", formType)
			sending.Header.Set("X-Dispatch-User", "alice")
			return sending
		}
		bodies := api.ServerLargeBodiesForTest(tour.Served)
		leave := noRoomForLargeBodies(t, bodies)
		refused := tour.Serve(send())
		leave()
		bodies.Wait = 0
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusServiceUnavailable || code != "REQUEST_BODIES_BUSY" {
			t.Errorf("with no room: answered %d %s, want 503 REQUEST_BODIES_BUSY", refused.Code, refused.Body.String())
		}
		if answer := tour.Serve(send()); answer.Code != http.StatusCreated {
			t.Errorf("with room: answered %d %s, want 201", answer.Code, answer.Body.String())
		}
	})

	t.Run("a body of the longest length that never waits", func(t *testing.T) {
		bodies := api.ServerLargeBodiesForTest(tour.Served)
		leave := noRoomForLargeBodies(t, bodies)
		defer leave()
		sending := httptest.NewRequest(http.MethodPost, "/api/v1/issues", strings.NewReader(fmt.Sprintf("%-*s", core.LargeBodyBytes, issue("Harbour"))))
		sending.Header.Set("Content-Type", "application/json")
		sending.Header.Set("X-Dispatch-User", "alice")
		if answer := tour.Serve(sending); answer.Code != http.StatusCreated {
			t.Errorf("with no room: answered %d %s, want 201", answer.Code, answer.Body.String())
		}
	})
}

//nolint:paralleltest // changes the process-wide default logger.
func TestALargeBodyThatIsRefusedIsLogged(t *testing.T) {
	logged, logger := apitest.ServerLog()
	previous := slog.Default()
	slog.SetDefault(logger)
	testcleanup.Add(t, func() { slog.SetDefault(previous) })
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Logger: logger, Register: apptest.RegisterModules})
	issue := testserver.CreateTestIssue(t, handler, "LARGE", "Refused bodies")
	bodies := api.ServerLargeBodiesForTest(served)
	leave := noRoomForLargeBodies(t, bodies)
	defer leave()

	form, contentType, err := apitest.MultipartUpload(map[string]string{"name": "scan.bin"}, "scan.bin", "application/octet-stream", make([]byte, 2*core.MaxJSONRequestBytes))
	if err != nil {
		t.Fatal(err)
	}
	comment := fmt.Sprintf("%-*s", 2*core.LargeBodyBytes, `{"body":"Noted."}`)
	settleWrites(t, served)
	before := apitest.DatabaseFingerprint(t, database)
	for _, row := range []struct {
		name, target, contentType, body, key string
		most                                 int64
		carries                              []string
	}{
		{"no room", "/api/v1/issues/" + issue + "/artifacts", contentType, form.String(), "", 0, []string{fmt.Sprintf(" bytes=%d", form.Len()), " waited=", " operation="}},
		{"no room, under a key", "/api/v2/issues/" + issue + "/comments", "application/json", comment, uuid.NewString(), 0, []string{" bytes=", " waited=", " operation="}},
		{"too many bytes", "/api/v2/issues/" + issue + "/comments", "application/json", comment, "", core.LargeBodyBytes, []string{" bytes=", " kept=0", " operation="}},
		{"too many bytes after a part was kept", "/api/v2/issues/" + issue + "/comments", "application/json", fmt.Sprintf("%-*s", 8*core.LargeBodyBytes, comment), "", 3 * core.LargeBodyBytes, []string{" kept=", " operation="}},
	} {
		t.Run(row.name, func(t *testing.T) {
			written, registry := logged.Len(), metrics.New()
			bodies.MostKept = row.most
			sending := httptest.NewRequest(http.MethodPost, row.target, strings.NewReader(row.body))
			sending.Header.Set("Content-Type", row.contentType)
			sending.Header.Set("X-Dispatch-User", "alice")
			if row.key != "" {
				sending.Header.Set(contracts.IdempotencyKeyHeader, row.key)
			}
			sending = sending.WithContext(accesslog.WithObserver(sending.Context(), accesslog.NewObserver(registry, []accesslog.TimedRoute{{Method: http.MethodPost}})))
			refused := httptest.NewRecorder()
			handler.ServeHTTP(refused, sending)
			if refused.Code != http.StatusServiceUnavailable {
				t.Fatalf("answered %d %s, want 503", refused.Code, refused.Body.String())
			}
			if counted := string(registry.Text(accesslog.OverloadRefusalsMetric)); strings.Count(counted, `error="REQUEST_BODIES_BUSY"} 1`+"\n") != 1 {
				t.Errorf("the count of refused answers is not one REQUEST_BODIES_BUSY:\n%s", counted)
			}
			settleWrites(t, served)
			apitest.AssertUnchanged(t, "the refused write", before, apitest.DatabaseFingerprint(t, database))

			var lines []string
			for line := range strings.Lines(logged.String()[written:]) {
				if strings.Contains(line, "refuse a large request body") {
					lines = append(lines, line)
				}
				if strings.Contains(line, "level=ERROR") || strings.Contains(line, "could not be read") {
					t.Errorf("the refusal was logged as a failure too: %s", line)
				}
			}
			if len(lines) != 1 {
				t.Fatalf("one refusal wrote %d lines: %q", len(lines), lines)
			}
			for _, part := range row.carries {
				if !strings.Contains(lines[0], part) {
					t.Errorf("the line %q has no %q", lines[0], part)
				}
			}
			var arrived int64
			_, size, _ := strings.Cut(lines[0], " bytes=")
			if _, err := fmt.Sscan(size, &arrived); err != nil {
				t.Fatalf("read the size in %q: %v", lines[0], err)
			}
			if arrived <= row.most {
				t.Errorf("the line names %d bytes of a body that passed a limit of %d", arrived, row.most)
			}
		})
	}
}

// A handler that takes the refusal of its body for a broken connection still stores nothing.
func TestARefusedBodyEndsEachWriteOfItsRequest(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules)
	bodies := api.ServerLargeBodiesForTest(tour.Served)
	leave := noRoomForLargeBodies(t, bodies)
	defer leave()

	var written, outliving error
	handler := api.ServerDrainBeforeAnswerForTest(tour.Served, tour.RequireMounted(t, http.MethodPost, "/issues"), func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, written = tour.Database.Pool.Exec(r.Context(), "select 1")
		_, outliving = tour.Database.Pool.Exec(core.OutlivingTheClient(r), "select 1")
	})
	answer := httptest.NewRecorder()
	handler(answer, httptest.NewRequest(http.MethodPost, "/api/v2/issues", strings.NewReader(strings.Repeat(" ", core.LargeBodyBytes+1))))
	if written == nil || outliving == nil {
		t.Errorf("after the refusal the database answered the request with %v, and what outlives its client with %v, want an error for both", written, outliving)
	}
	if answer.Code != http.StatusServiceUnavailable {
		t.Errorf("a handler that wrote no answer: %d %s, want 503", answer.Code, answer.Body.String())
	}
}

// The server reads the rest of a refused body for up to a minute, and keeps none of it meanwhile.
//
//nolint:paralleltest // it sets the process-wide TMPDIR with t.Setenv.
func TestARefusedBodyIsNotKeptWhileItsRestArrives(t *testing.T) {
	spool := t.TempDir()
	t.Setenv("TMPDIR", spool)
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules)
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues", map[string]string{"project": tour.Project(t), "title": "Refused uploads"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue: %d %s", created.Code, created.Body.String())
	}
	form, formType, err := apitest.MultipartUpload(map[string]string{"name": "scan.bin"}, "scan.bin", "application/octet-stream", make([]byte, 4*requestkit.KeyedBodyInMemoryForTest))
	if err != nil {
		t.Fatal(err)
	}
	bodies := api.ServerLargeBodiesForTest(tour.Served)
	bodies.MostKept = 2 * requestkit.KeyedBodyInMemoryForTest
	keptAtTheEnd, files := int64(-1), []os.DirEntry(nil)
	atTheEnd := readerFunc(func([]byte) (int, error) {
		keptAtTheEnd = bodies.Kept()
		files, err = os.ReadDir(spool)
		return 0, io.EOF
	})
	sending := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+apitest.DecodeBody[model.Issue](t, created).Key+"/artifacts", io.MultiReader(form, atTheEnd))
	sending.Header.Set("Content-Type", formType)
	sending.Header.Set("X-Dispatch-User", "alice")
	sending.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	if answer := tour.Serve(sending); answer.Code != http.StatusServiceUnavailable {
		t.Errorf("answered %d %s, want 503", answer.Code, answer.Body.String())
	}
	if err != nil || keptAtTheEnd != 0 || len(files) != 0 {
		t.Errorf("while the rest of the refused body arrives, %d bytes count and the files %v are on disk (%v), want none", keptAtTheEnd, files, err)
	}
}

func TestARefusedFormKeepsNoneOfItsFields(t *testing.T) {
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	form, formType, err := apitest.MultipartUpload(map[string]string{"name": strings.Repeat("n", core.LargeBodyBytes)}, "scan.bin", "application/octet-stream", []byte("scanned"))
	if err != nil {
		t.Fatal(err)
	}
	refused := core.RefusedBodyError{Refusal: core.ErrRequestBodiesBusy}
	sending := httptest.NewRequest(http.MethodPost, "/api/v1/issues/ANY-1/artifacts", io.MultiReader(form, iotest.ErrReader(refused)))
	sending.Header.Set("Content-Type", formType)
	var prepared documentkit.ArtifactUploadPreparation
	documentkit.Of(served.Server).PrepareArtifactUpload(httptest.NewRecorder(), sending, &prepared, documentkit.ArtifactUploadMediaType(sending))
	if prepared.Err == nil {
		t.Fatal("the form was taken, though the end of its body was refused")
	}
	if sending.Form != nil || sending.PostForm != nil || sending.MultipartForm != nil {
		t.Errorf("the request still holds %d values and the form %v, want none", len(sending.Form), sending.MultipartForm)
	}
}

type readerFunc func(p []byte) (int, error)

func (read readerFunc) Read(p []byte) (int, error) { return read(p) }

// Bodies that arrive slowly and bodies that wait for room fill the limit between them, so it is not
// only what a handler uses that counts.
func TestLargeBodiesCountWhileTheyArriveAndWait(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules)
	project := tour.Project(t)
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues", map[string]string{"project": project, "title": "Held bodies"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue: %d %s", created.Code, created.Body.String())
	}
	artifacts := "/api/v1/issues/" + apitest.DecodeBody[model.Issue](t, created).Key + "/artifacts"
	const size = 4 * core.LargeBodyBytes
	issue := func(title string) string {
		return fmt.Sprintf("%-*s", size, `{"project":"`+project+`","title":"`+title+`"}`)
	}
	upload := func(name string) (body, contentType string) {
		form, contentType, err := apitest.MultipartUpload(map[string]string{"name": name}, name, "application/octet-stream", make([]byte, size))
		if err != nil {
			t.Fatal(err)
		}
		return form.String(), contentType
	}
	serve := func(target, contentType string, body io.Reader) <-chan *httptest.ResponseRecorder {
		sending := httptest.NewRequest(http.MethodPost, target, body)
		sending.Header.Set("Content-Type", contentType)
		sending.Header.Set("X-Dispatch-User", "alice")
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- tour.Serve(sending) }()
		return answered
	}

	bodies := api.ServerLargeBodiesForTest(tour.Served)
	leave, err := bodies.Enter(t.Context(), core.LargeBodyRoom)
	if err != nil {
		t.Fatal(err)
	}
	leaveOnce := sync.OnceFunc(leave)
	defer leaveOnce()
	const held = 3 * size
	bodies.Wait, bodies.MostKept = time.Hour, held+core.LargeBodyBytes

	waiting, waitingType := upload("waits.bin")
	slow, slowType := upload("slow.bin")
	rest, finish := io.Pipe()
	finishOnce := sync.OnceFunc(func() { _ = finish.Close() })
	defer finishOnce()
	accepted := map[string]<-chan *httptest.ResponseRecorder{
		"the JSON body that waits": serve("/api/v1/issues", "application/json", strings.NewReader(issue("Kettle"))),
		"the form that waits":      serve(artifacts, waitingType, strings.NewReader(waiting)),
		"the form that arrives":    serve(artifacts, slowType, io.MultiReader(strings.NewReader(slow), rest)),
	}
	testwait.Until(t, "three large bodies are in memory", func() (struct{}, bool) {
		return struct{}{}, bodies.Kept() >= held
	})

	settleWrites(t, tour.Served)
	before := apitest.DatabaseFingerprint(t, tour.Database)
	var more []<-chan *httptest.ResponseRecorder
	for number := range 8 {
		body, contentType := issue(fmt.Sprintf("Harbour %d", number)), "application/json"
		target := "/api/v1/issues"
		if number%2 == 1 {
			body, contentType = upload(fmt.Sprintf("more-%d.bin", number))
			target = artifacts
		}
		more = append(more, serve(target, contentType, strings.NewReader(body)))
	}
	for _, answered := range more {
		refused := testwait.Receive(t, "the answer to a body past the limit", answered)
		code, _ := testserver.RefusalOf(t, refused)
		if refused.Code != http.StatusServiceUnavailable || code != "REQUEST_BODIES_BUSY" || refused.Header().Get("Retry-After") != "5" {
			t.Errorf("past the limit: answered %d %s with Retry-After %q, want 503 REQUEST_BODIES_BUSY and 5", refused.Code, refused.Body.String(), refused.Header().Get("Retry-After"))
		}
		if kept := bodies.Kept(); kept > bodies.MostKept {
			t.Errorf("the process keeps %d bytes, and its limit is %d", kept, bodies.MostKept)
		}
	}
	settleWrites(t, tour.Served)
	apitest.AssertUnchanged(t, "the refused writes", before, apitest.DatabaseFingerprint(t, tour.Database))
	small := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues", map[string]string{"project": project, "title": "Lantern"}, "alice")
	if small.Code != http.StatusCreated {
		t.Errorf("a small body beside them: answered %d %s, want 201", small.Code, small.Body.String())
	}

	leaveOnce()
	finishOnce()
	for name, answered := range accepted {
		if answer := testwait.Receive(t, "the answer to "+name, answered); answer.Code != http.StatusCreated {
			t.Errorf("%s: answered %d %s, want 201", name, answer.Code, answer.Body.String())
		}
	}
	requireNoLargeBody(t, bodies)
}

func requireNoLargeBody(t *testing.T, bodies *core.LargeBodies) {
	t.Helper()
	if kept := bodies.Kept(); kept != 0 {
		t.Errorf("%d bytes are kept after every answer, want none", kept)
	}
	bodies.Wait = 0
	leave, err := bodies.Enter(t.Context(), core.LargeBodyRoom)
	if err != nil {
		t.Fatalf("a body still has room after every answer: %v", err)
	}
	leave()
}

// A server that keeps as many bytes as it may still answers what it needs no body for.
func TestABodyThatIsThrownAwayIsNotCounted(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules)
	bodies := api.ServerLargeBodiesForTest(tour.Served)
	leave, err := bodies.Enter(t.Context(), core.LargeBodyRoom)
	if err != nil {
		t.Fatal(err)
	}
	defer leave()
	bodies.Wait, bodies.MostKept = time.Millisecond, 1
	large := strings.Repeat(" ", 4*core.LargeBodyBytes)

	t.Run("the rest of a body after its answer", func(t *testing.T) {
		handler := api.ServerDrainBeforeAnswerForTest(tour.Served, tour.RequireMounted(t, http.MethodPost, "/issues"), func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusCreated)
		})
		answer, rest := httptest.NewRecorder(), strings.NewReader(large)
		handler(answer, httptest.NewRequest(http.MethodPost, "/api/v2/issues", rest))
		if answer.Code != http.StatusCreated || rest.Len() != 0 {
			t.Errorf("answered %d %s with %d bytes unread, want the handler's 201 and none", answer.Code, answer.Body.String(), rest.Len())
		}
	})
	t.Run("the repeat of a write that still runs", func(t *testing.T) {
		const target = "/api/v1/issues"
		key := uuid.NewString()
		apitest.HoldKeyInFlight(t, tour.Database, "alice", key, target, "the digest of another request")
		repeat := httptest.NewRequest(http.MethodPost, target, strings.NewReader(large))
		repeat.Header.Set("Content-Type", "application/json")
		repeat.Header.Set("X-Dispatch-User", "alice")
		repeat.Header.Set(contracts.IdempotencyKeyHeader, key)
		answer := tour.Serve(repeat)
		if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusUnprocessableEntity || code != contracts.IdempotencyKeyReused {
			t.Errorf("answered %d %s, want 422 %s", answer.Code, answer.Body.String(), contracts.IdempotencyKeyReused)
		}
	})
}

// timedConnection answers a request whose body comes in parts of LargeBodyBytes, before each of which
// the clock passes pause. Its reads end at their deadline, as a socket's do.
type timedConnection struct {
	*httptest.ResponseRecorder
	clock    *clocktest.Fake
	pause    time.Duration
	parts    int
	deadline time.Time
}

func (c *timedConnection) SetReadDeadline(at time.Time) error {
	c.deadline = at
	return nil
}

func (c *timedConnection) Read(p []byte) (int, error) {
	if c.parts == 0 {
		return 0, io.EOF
	}
	c.clock.Set(c.clock.Now().Add(c.pause))
	if !c.deadline.IsZero() && c.deadline.Before(c.clock.Now()) {
		return 0, os.ErrDeadlineExceeded
	}
	c.parts--
	return copy(p, strings.Repeat(" ", core.LargeBodyBytes)), nil
}

func (c *timedConnection) Close() error { return nil }

// lateClock makes each deadline of bodyDrainLimit end one second after it is set.
type lateClock struct{ clock.Clock }

func (c lateClock) Now() time.Time {
	return c.Clock.Now().Add(time.Second - requestkit.BodyDrainLimitForTest)
}

func TestALargeBodyEndsWhereItsClientStopsSending(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules)
	bodies := api.ServerLargeBodiesForTest(tour.Served)
	fake := clocktest.New(time.Now())
	tour.Served.Deps.BodyDrainClock = fake
	handler := api.ServerDrainBeforeAnswerForTest(tour.Served, tour.RequireMounted(t, http.MethodPost, "/issues"), func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.CopyBuffer(struct{ io.Writer }{io.Discard}, r.Body, make([]byte, core.LargeBodyBytes)); err == nil {
			w.WriteHeader(http.StatusCreated)
		}
	})
	for _, row := range []struct {
		name  string
		pause time.Duration
		want  int
	}{
		{"a slow client that goes on", requestkit.BodyDrainLimitForTest - time.Second, http.StatusCreated},
		{"a client that stops", requestkit.BodyDrainLimitForTest + time.Second, http.StatusServiceUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			connection := &timedConnection{ResponseRecorder: httptest.NewRecorder(), clock: fake, pause: row.pause, parts: 10}
			handler(connection, httptest.NewRequest(http.MethodPost, "/api/v2/issues", connection))
			if connection.Code != row.want {
				t.Errorf("answered %d %s, want %d", connection.Code, connection.Body.String(), row.want)
			}
			if row.want == http.StatusCreated && !connection.deadline.IsZero() {
				t.Errorf("a body that is whole leaves the connection's read deadline at %s, want none: it would end the request", connection.deadline)
			}
			if row.want != http.StatusCreated {
				if code, _ := testserver.RefusalOf(t, connection.ResponseRecorder); code != "REQUEST_BODIES_BUSY" {
					t.Errorf("refused with %s, want REQUEST_BODIES_BUSY", code)
				}
			}
			requireNoLargeBody(t, bodies)
		})
	}

	t.Run("a client that stops on a real connection", func(t *testing.T) {
		tour.Served.Deps.BodyDrainClock = lateClock{clock.Real()}
		server := httptest.NewServer(handler)
		testcleanup.Add(t, server.Close)
		sent := bytes.Repeat([]byte(" "), core.LargeBodyBytes+1)
		stopped := apitest.SendPartOfBody(t, server.Listener.Addr().String(), http.MethodPost, "/api/v2/issues", http.Header{}, 2*len(sent), sent)
		if answer, body := stopped.Answer(); answer.StatusCode != http.StatusServiceUnavailable || apitest.RefusalCode(body) != "REQUEST_BODIES_BUSY" {
			t.Errorf("answered %d %s, want 503 REQUEST_BODIES_BUSY", answer.StatusCode, body)
		}
		if !stopped.ClosedByServer() {
			t.Error("the connection stays open behind a body that did not arrive")
		}
	})
}

func TestAClientThatDoesNotReadItsAnswerGivesItsLargeBodyBack(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules)
	bodies := api.ServerLargeBodiesForTest(tour.Served)

	ended := make(chan error, 1)
	handler := api.ServerDrainBeforeAnswerForTest(tour.Served, tour.RequireMounted(t, http.MethodPost, "/issues"), func(w http.ResponseWriter, r *http.Request) {
		_, err := io.Copy(io.Discard, r.Body)
		for part := make([]byte, core.MaxJSONRequestBytes); err == nil; {
			_, err = w.Write(part)
		}
		ended <- err
	})
	answered := make(chan struct{})
	server := httptest.NewServer(httpanswer.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(answered)
		handler(w, r)
	}), httpanswer.Options{Bounds: httpanswer.Bounds{Whole: 250 * time.Millisecond}}))
	testcleanup.Add(t, server.Close)
	client, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := fmt.Fprintf(client, "POST /api/v2/issues HTTP/1.1\r\nHost: dispatch\r\nContent-Length: %d\r\n\r\n%*s", core.LargeBodyBytes+1, core.LargeBodyBytes+1, " "); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the end of an answer that nobody reads", ended); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("the answer ended with %v, want %v", err, os.ErrDeadlineExceeded)
	}
	testwait.Receive(t, "the handler's end", answered)
	requireNoLargeBody(t, bodies)
}
