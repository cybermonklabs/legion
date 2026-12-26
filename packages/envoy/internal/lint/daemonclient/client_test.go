package daemonclient_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/daemonclient"
)

const clientRoot = "testdata"

func readClient(t *testing.T) ([]daemonclient.Call, []string) {
	t.Helper()
	calls, problems, err := daemonclient.Read(clientRoot)
	if err != nil {
		t.Fatalf("read the stand-in client under %s: %v", clientRoot, err)
	}
	return calls, problems
}

func TestTheClientReaderReadsEachWriteCallOfTheClient(t *testing.T) {
	t.Parallel()
	calls, _ := readClient(t)
	const (
		client  = "packages/daemon/internal/dispatch/client.go"
		replies = "packages/daemon/internal/dispatch/replies.go"
		fence   = "/api/v2/projects/{}/legion/fence"
		tokens  = "/api/v1/tokens"
	)
	want := []daemonclient.Call{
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
	if shape := daemonclient.Shape("PUT", "/api/v2/projects/{key}/legion/fence"); shape != "PUT "+fence {
		t.Errorf("the raise's Shape is %q, want %q, the method and pattern of each call of it", shape, "PUT "+fence)
	}
}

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
