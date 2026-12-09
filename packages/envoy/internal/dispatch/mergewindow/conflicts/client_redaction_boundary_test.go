package conflicts_test

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAConflictWorkerTransportErrorDoesNotExposeACredential(t *testing.T) {
	t.Parallel()
	const token = "ghs_transport_boundary_fixture_credential_must_not_leak"
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	served := make(chan struct{})
	go func() {
		defer close(served)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		req, err := http.ReadRequest(bufio.NewReader(conn))
		if err == nil {
			_, _ = io.Copy(io.Discard, req.Body)
			_ = req.Body.Close()
		}
		_, _ = fmt.Fprintf(conn, "HTTP/1.1 %s\r\n\r\n", token)
	}()

	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	client := conflicts.NewClient("http://"+listener.Addr().String(), &http.Client{Transport: transport})
	_, err = client.Conflicts(t.Context(), conflicts.Request{
		Repo:       "acme/widgets",
		FetchToken: token,
		Base:       strings.Repeat("a", 40),
		Questions:  []conflicts.Question{{Head: strings.Repeat("1", 40), Protected: strings.Repeat("2", 40)}},
	})
	testwait.Receive(t, "the peer to finish its malformed status line", served)
	if err == nil {
		t.Fatal("malformed HTTP status line succeeded, want transport error")
	}
	if strings.Contains(err.Error(), token) {
		t.Fatal("conflict client transport error exposed the request fetch credential")
	}
}

func TestAConflictWorkerHTTPErrorKeepsValidUTF8WithEmptyToken(t *testing.T) {
	t.Parallel()
	const prefix = "worker refused: "
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, prefix+strings.Repeat("x", 511-len(prefix))+"€tail")
	}))
	t.Cleanup(worker.Close)

	client := conflicts.NewClient(worker.URL, worker.Client())
	_, err := client.Conflicts(t.Context(), conflicts.Request{
		Repo:      "acme/widgets",
		Base:      strings.Repeat("a", 40),
		Questions: []conflicts.Question{{Head: strings.Repeat("1", 40), Protected: strings.Repeat("2", 40)}},
	})
	if err == nil || !strings.Contains(err.Error(), "502") {
		t.Fatalf("worker HTTP error = %v, want status 502", err)
	}
	if !utf8.ValidString(err.Error()) {
		t.Fatalf("empty-token worker HTTP error left invalid UTF-8: %q", err.Error())
	}
}
