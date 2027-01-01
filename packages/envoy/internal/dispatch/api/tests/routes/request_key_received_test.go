//go:build testhooks

package routes_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/platform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files/filestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// The registry answers the body a key began receiving last, and forgets each body once it stops.
func TestReceivingBodiesAnswerTheLatestBodyOfAKeyUntilItStops(t *testing.T) {
	t.Parallel()
	var bodies core.ReceivingBodiesForTest
	if _, _, ok := core.ReceivingBodiesReceivedForTest(&bodies, *core.NewReceivingKeyForTest(core.ReceivingKeyFieldsForTest{Login: "alice", Key: "k"})); ok {
		t.Fatal("a key no body began reports one")
	}
	first, stopFirst := core.ReceivingBodiesStartForTest(&bodies, *core.NewReceivingKeyForTest(core.ReceivingKeyFieldsForTest{Login: "alice", Key: "k"}), io.NopCloser(strings.NewReader("abcdef")), 6)
	second, stopSecond := core.ReceivingBodiesStartForTest(&bodies, *core.NewReceivingKeyForTest(core.ReceivingKeyFieldsForTest{Login: "alice", Key: "k"}), io.NopCloser(strings.NewReader("xyz")), 3)
	if _, err := io.CopyN(io.Discard, first, 4); err != nil {
		t.Fatal(err)
	}
	if _, err := io.CopyN(io.Discard, second, 1); err != nil {
		t.Fatal(err)
	}
	if read, length, ok := core.ReceivingBodiesReceivedForTest(&bodies, *core.NewReceivingKeyForTest(core.ReceivingKeyFieldsForTest{Login: "alice", Key: "k"})); !ok || read != 1 || length != 3 {
		t.Fatalf("received = %d of %d (%v), want the later body's 1 of 3", read, length, ok)
	}
	if _, _, ok := core.ReceivingBodiesReceivedForTest(&bodies, *core.NewReceivingKeyForTest(core.ReceivingKeyFieldsForTest{Login: "bob", Key: "k"})); ok {
		t.Fatal("another login's key reports alice's body")
	}
	stopSecond()
	if read, length, ok := core.ReceivingBodiesReceivedForTest(&bodies, *core.NewReceivingKeyForTest(core.ReceivingKeyFieldsForTest{Login: "alice", Key: "k"})); !ok || read != 4 || length != 6 {
		t.Fatalf("received once the later body stopped = %d of %d (%v), want the first's 4 of 6", read, length, ok)
	}
	stopFirst()
	if _, _, ok := core.ReceivingBodiesReceivedForTest(&bodies, *core.NewReceivingKeyForTest(core.ReceivingKeyFieldsForTest{Login: "alice", Key: "k"})); ok {
		t.Fatal("a key whose every body stopped still reports one")
	}
}

// A terminal read or Close removes a body before the caller's deferred stop runs.
// Another body under the same key remains visible, and late cleanup cannot remove it.
func TestReceivingBodiesForgetABodyOnceItEndsOrIsClosedBeforeItsStop(t *testing.T) {
	t.Parallel()
	var bodies core.ReceivingBodiesForTest
	reading, stopReading := core.ReceivingBodiesStartForTest(&bodies, *core.NewReceivingKeyForTest(core.ReceivingKeyFieldsForTest{Login: "alice", Key: "k"}), io.NopCloser(strings.NewReader("abcdef")), 6)
	if _, err := io.CopyN(io.Discard, reading, 2); err != nil {
		t.Fatal(err)
	}
	stillReading := func(after string) {
		t.Helper()
		if read, length, ok := core.ReceivingBodiesReceivedForTest(&bodies, *core.NewReceivingKeyForTest(core.ReceivingKeyFieldsForTest{Login: "alice", Key: "k"})); !ok || read != 2 || length != 6 {
			t.Fatalf("received %s = %d of %d (%v), want the body still read's 2 of 6", after, read, length, ok)
		}
	}
	ends := []struct {
		name string
		body io.Reader
		err  error
	}{
		{name: "the later body's last bytes came with its end", body: iotest.DataErrReader(strings.NewReader("xyz"))},
		{name: "the later body's end came after its last bytes", body: strings.NewReader("xyz")},
		{name: "a read of the later body failed", body: io.MultiReader(strings.NewReader("xyz"), iotest.ErrReader(io.ErrUnexpectedEOF)),
			err: io.ErrUnexpectedEOF},
	}
	for _, end := range ends {
		ended, stopEnded := core.ReceivingBodiesStartForTest(&bodies, *core.NewReceivingKeyForTest(core.ReceivingKeyFieldsForTest{Login: "alice", Key: "k"}), io.NopCloser(end.body), 3)
		if read, length, ok := core.ReceivingBodiesReceivedForTest(&bodies, *core.NewReceivingKeyForTest(core.ReceivingKeyFieldsForTest{Login: "alice", Key: "k"})); !ok || read != 0 || length != 3 {
			t.Fatalf("%s: received before its first read = %d of %d (%v), want the later body's 0 of 3", end.name, read, length, ok)
		}
		got, err := io.ReadAll(ended)
		if string(got) != "xyz" || !errors.Is(err, end.err) {
			t.Fatalf("%s: read %q, %v, want %q, %v", end.name, got, err, "xyz", end.err)
		}
		stillReading("once " + end.name + ", before its stop ran")
		stopEnded()
		stillReading("once " + end.name + " and its stop ran")
	}
	closed, stopClosed := core.ReceivingBodiesStartForTest(&bodies, *core.NewReceivingKeyForTest(core.ReceivingKeyFieldsForTest{Login: "alice", Key: "k"}), io.NopCloser(strings.NewReader("uvw")), 3)
	if _, err := io.CopyN(io.Discard, closed, 1); err != nil {
		t.Fatal(err)
	}
	if read, length, ok := core.ReceivingBodiesReceivedForTest(&bodies, *core.NewReceivingKeyForTest(core.ReceivingKeyFieldsForTest{Login: "alice", Key: "k"})); !ok || read != 1 || length != 3 {
		t.Fatalf("received = %d of %d (%v), want the later body's 1 of 3", read, length, ok)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	stillReading("once the later body was closed part read")
	stopClosed()
	stillReading("once the closed body's stop ran")
	if err := reading.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := core.ReceivingBodiesReceivedForTest(&bodies, *core.NewReceivingKeyForTest(core.ReceivingKeyFieldsForTest{Login: "alice", Key: "k"})); ok {
		t.Fatal("a key whose every body ended or was closed still reports one")
	}
	stopReading()
	if _, _, ok := core.ReceivingBodiesReceivedForTest(&bodies, *core.NewReceivingKeyForTest(core.ReceivingKeyFieldsForTest{Login: "alice", Key: "k"})); ok {
		t.Fatal("a stop after its body was closed brought a body back")
	}
}

// An upload's keyed body is counted as it arrives: GET /api/v1/request-keys/{key}/received, and
// its /api/v2 path, answers its owner how much of it Dispatch has read while it still comes,
// answers anyone else 404, and answers 404 once the upload has been answered. An invocation's step
// that arrives under the same name is not that key's upload. The body comes through a pipe, so the
// test decides how much of it has arrived.
func TestAKeyedUploadSaysHowMuchOfItsBodyHasArrivedWhileItArrives(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	issue := apitest.CreateArtifactIssue(t, handler)
	body, bodyType, err := apitest.MultipartUpload(map[string]string{"name": "arriving.bin"}, "arriving.bin",
		"application/octet-stream", bytes.Repeat([]byte("a"), 2<<20))
	if err != nil {
		t.Fatal(err)
	}
	whole := body.Bytes()
	reader, writer := io.Pipe()
	testcleanup.Add(t, func() { writer.CloseWithError(io.ErrUnexpectedEOF) })
	request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", reader)
	request.ContentLength = int64(len(whole))
	request.Header.Set("Content-Type", bodyType)
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set(contracts.IdempotencyKeyHeader, "arriving-upload")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	asked := func(version, login string) (*httptest.ResponseRecorder, platform.RequestKeyReceivedForTest) {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/request-keys/arriving-upload/received", nil, login)
		var answer platform.RequestKeyReceivedForTest
		if response.Code == http.StatusOK {
			if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
				t.Fatalf("the answer %s: %v", response.Body.String(), err)
			}
		}
		return response, answer
	}
	half := len(whole) / 2
	if _, err := writer.Write(whole[:half]); err != nil {
		t.Fatal(err)
	}
	answer := testwait.Until(t, "the route to answer the half of the body the pipe took", func() (platform.RequestKeyReceivedForTest, bool) {
		response, answer := asked("v1", "alice")
		return answer, response.Code == http.StatusOK && answer.Received == int64(half)
	})
	if answer.Length != int64(len(whole)) {
		t.Fatalf("length = %d, want the request's %d", answer.Length, len(whole))
	}
	if response, read := asked("v2", "alice"); response.Code != http.StatusOK || read != answer {
		t.Fatalf("the /api/v2 path: status=%d body=%s, want the /api/v1 path's %+v", response.Code, response.Body.String(), answer)
	}
	step, stepWriter := io.Pipe()
	stepRequest := httptest.NewRequest(http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", step)
	stepRequest.ContentLength = int64(len(whole)) + 1
	stepRequest.Header = request.Header.Clone()
	stepRequest.Header.Set("Dispatch-Invocation-Id", "arriving-call")
	stepRequest.Header.Set("Dispatch-Invocation-Digest", strings.Repeat("a", 64))
	stepEnded := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, stepRequest)
		stepEnded <- response
	}()
	testcleanup.Add(t, func() {
		stepWriter.CloseWithError(io.ErrUnexpectedEOF)
		testwait.Receive(t, "the step's upload to end", stepEnded)
	})
	if _, err := stepWriter.Write(whole[:1]); err != nil {
		t.Fatal(err)
	}
	if response, read := asked("v2", "alice"); response.Code != http.StatusOK || read != answer {
		t.Fatalf("beside a step of the same name: status=%d body=%s, want the plain key's %+v", response.Code, response.Body.String(), answer)
	}
	if other, _ := asked("v1", "bob"); other.Code != http.StatusNotFound {
		t.Fatalf("bob asking of alice's key: status=%d body=%s, want 404", other.Code, other.Body.String())
	}
	if _, err := writer.Write(whole[half:]); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if response := testwait.Receive(t, "the upload's answer", answered); response.Code != http.StatusCreated {
		t.Fatalf("the upload: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	if after, _ := asked("v1", "alice"); after.Code != http.StatusNotFound {
		t.Fatalf("once the upload was answered: status=%d body=%s, want 404", after.Code, after.Body.String())
	}
}

// An upload the keyed layer answers before reading it whole has the rest of its body read and
// discarded outside the count (DrainBeforeAnswer), so its count ends with that answer rather than
// stand at what the layer had read while the rest still arrives. Here the layer cannot spool the
// body past the megabyte it holds in memory, and the ask made while the rest arrives is answered
// 404.
func TestAKeyedUploadAnsweredBeforeItsBodyIsReadWholeIsNoLongerCounted(t *testing.T) {
	// Not parallel: it sets the environment variable TMPDIR of the whole process (t.Setenv).
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	issue := apitest.CreateArtifactIssue(t, handler)
	body, bodyType, err := apitest.MultipartUpload(map[string]string{"name": "unspooled.bin"}, "unspooled.bin",
		"application/octet-stream", bytes.Repeat([]byte("a"), 2<<20))
	if err != nil {
		t.Fatal(err)
	}
	whole := body.Bytes()
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	reader, writer := io.Pipe()
	testcleanup.Add(t, func() { writer.CloseWithError(io.ErrUnexpectedEOF) })
	request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", reader)
	request.ContentLength = int64(len(whole))
	request.Header.Set("Content-Type", bodyType)
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set(contracts.IdempotencyKeyHeader, "unspooled-upload")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	part := requestkit.KeyedBodyInMemoryForTest + 512<<10
	if _, err := writer.Write(whole[:part]); err != nil {
		t.Fatal(err)
	}
	if asked := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/request-keys/unspooled-upload/received", nil, "alice"); asked.Code != http.StatusNotFound {
		t.Fatalf("asked while the rest of the body is discarded: status=%d body=%s, want 404", asked.Code, asked.Body.String())
	}
	if _, err := writer.Write(whole[part:]); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if response := testwait.Receive(t, "the upload's answer", answered); response.Code != http.StatusInternalServerError {
		t.Fatalf("the upload the layer could not spool: status=%d body=%s, want 500", response.Code, response.Body.String())
	}
}
