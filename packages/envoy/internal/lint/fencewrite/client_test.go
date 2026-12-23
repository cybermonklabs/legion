package fencewrite_test

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/fencewrite"
)

// clientRoot stands in for the repository root: its fencewrite.ClientDir holds the stand-in of the
// Legion daemon's client.
var clientRoot = filepath.Join("testdata", "client")

// readClient is what fencewrite.ReadClient reads of the stand-in client.
func readClient(t *testing.T) ([]fencewrite.ClientCall, []string) {
	t.Helper()
	calls, problems, err := fencewrite.ReadClient(clientRoot)
	if err != nil {
		t.Fatalf("read the stand-in client under %s: %v", clientRoot, err)
	}
	return calls, problems
}

// Each write call of the daemon's client is read with its file, line, transport, method and
// pattern: in any non-test file of the client and through any receiver, a variable or a field,
// with a path a local variable holds, a function of the client's package returns or a fmt.Sprintf
// of a literal format builds, and through each of its six transports, the two that take an
// *http.Client before the method (requestThrough, callThrough) among them, its method and pattern
// the Shape of the route it calls. A GET, a call in a transport's own body and a call in a test
// file of the client are not.
func TestTheClientReaderReadsEachWriteCallOfTheClient(t *testing.T) {
	t.Parallel()
	calls, _ := readClient(t)
	const (
		client  = "packages/daemon/internal/dispatch/client.go"
		replies = "packages/daemon/internal/dispatch/replies.go"
		fence   = "/api/v2/projects/{}/legion/fence"
		tokens  = "/api/v1/tokens"
	)
	want := []fencewrite.ClientCall{
		{File: client, Line: 23, Transport: "request", Method: "POST", Pattern: "/api/v1/comments"},
		{File: client, Line: 31, Transport: "requestKeyed", Method: "PUT", Pattern: fence},
		{File: client, Line: 36, Transport: "request", Method: "POST", Pattern: tokens},
		{File: client, Line: 53, Transport: "requestThrough", Method: "PUT", Pattern: fence},
		{File: client, Line: 57, Transport: "callThrough", Method: "POST", Pattern: tokens},
		{File: client, Line: 74, Transport: "call", Method: "PUT", Pattern: fence},
		{File: client, Line: 79, Transport: "callKeyed", Method: "POST", Pattern: tokens},
		{File: client, Line: 85, Transport: "request", Method: "PUT", Pattern: fence},
		{File: replies, Line: 10, Transport: "request", Method: "POST", Pattern: tokens},
		{File: replies, Line: 16, Transport: "request", Method: "POST", Pattern: tokens},
		{File: replies, Line: 24, Transport: "request", Method: "PUT", Pattern: fence},
	}
	if !slices.Equal(calls, want) {
		t.Errorf("the reader reads the write calls\n%v\nwant\n%v", calls, want)
	}
	if shape := fencewrite.Shape("PUT", "/api/v2/projects/{key}/legion/fence"); shape != "PUT "+fence {
		t.Errorf("the raise's Shape is %q, want %q, the method and pattern of each call of it", shape, "PUT "+fence)
	}
}

// Each write of the daemon's client the reader cannot read is a problem naming its file and line.
// So is each of these shapes of a send that no transport call shows: a method named like a
// transport on another type than HTTPClient (retry's call), and the request it builds and sends; a
// transport used as a value; a method of HTTPClient that builds and sends its own request; a send
// through a method of *http.Client other than Do (Post); a send of *http.Client or of net/http
// used as a value (client.Post and http.Post stored and called); a request a RoundTripper builds as
// a literal, which its RoundTrip hands on (poster's); a send in a file of a subdirectory of the
// client's package; a method value of a variable named http in a file that imports no net/http,
// the variable declared in another file of its package (names/send.go); and a request built
// through the first of two names a file imports net/http under (names/twice.go). A transport call
// whose fmt.Sprintf path holds a % the reader cannot read as a verb (an [n] index) is one it cannot
// read.
// The sends in a transport's own body (callThrough's), a RoundTrip call in a RoundTrip method
// (bearer's), a call in a transport's body, and a file under testdata, which the go command
// ignores, are not.
func TestEachSendTheClientReaderCannotReadIsAProblem(t *testing.T) {
	t.Parallel()
	_, problems := readClient(t)
	want := []string{
		"packages/daemon/internal/dispatch/client.go:89: c.request's POST path is no concatenation of string literals and operands, starting with a literal, nor a fmt.Sprintf of a literal format whose every % starts a verb the reader reads, one for each argument, that builds a path starting with /",
		"packages/daemon/internal/dispatch/names/send.go:4: the send http.Do is used other than as the function of a call, so the reader cannot read the method and path it sends",
		"packages/daemon/internal/dispatch/names/twice.go:10: g.NewRequestWithContext builds or sends a request outside the bodies of the client's transports (clientTransports), so the reader cannot read its method and path",
		"packages/daemon/internal/dispatch/names/twice.go:14: client.Do builds or sends a request outside the bodies of the client's transports (clientTransports), so the reader cannot read its method and path",
		"packages/daemon/internal/dispatch/sender/sender.go:9: http.NewRequestWithContext builds or sends a request outside the bodies of the client's transports (clientTransports), so the reader cannot read its method and path",
		"packages/daemon/internal/dispatch/sender/sender.go:13: client.Do builds or sends a request outside the bodies of the client's transports (clientTransports), so the reader cannot read its method and path",
		"packages/daemon/internal/dispatch/sends.go:13: the method call of retry is named like a transport of the client, which only HTTPClient of packages/daemon/internal/dispatch declares: the reader reads a call of that name as a call of the client's transport, and this method's body as no transport's",
		"packages/daemon/internal/dispatch/sends.go:14: http.NewRequestWithContext builds or sends a request outside the bodies of the client's transports (clientTransports), so the reader cannot read its method and path",
		"packages/daemon/internal/dispatch/sends.go:18: r.client.Do builds or sends a request outside the bodies of the client's transports (clientTransports), so the reader cannot read its method and path",
		"packages/daemon/internal/dispatch/sends.go:23: the transport c.requestKeyed is used other than as the function of a call, so the reader cannot read the method and path it sends",
		"packages/daemon/internal/dispatch/sends.go:28: http.NewRequestWithContext builds or sends a request outside the bodies of the client's transports (clientTransports), so the reader cannot read its method and path",
		"packages/daemon/internal/dispatch/sends.go:32: client.Do builds or sends a request outside the bodies of the client's transports (clientTransports), so the reader cannot read its method and path",
		"packages/daemon/internal/dispatch/sends.go:41: client.Post builds or sends a request outside the bodies of the client's transports (clientTransports), so the reader cannot read its method and path",
		"packages/daemon/internal/dispatch/sends.go:58: an http.Request built outside the bodies of the client's transports, so the reader cannot read its method and path",
		"packages/daemon/internal/dispatch/sends.go:62: the send client.Post is used other than as the function of a call, so the reader cannot read the method and path it sends",
		"packages/daemon/internal/dispatch/sends.go:68: the send http.Post is used other than as the function of a call, so the reader cannot read the method and path it sends",
	}
	if !slices.Equal(problems, want) {
		t.Errorf("the reader's problems are\n%q\nwant\n%q", problems, want)
	}
}
