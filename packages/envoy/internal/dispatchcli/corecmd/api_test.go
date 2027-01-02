package corecmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func TestAPIRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, method, path, key, body, prefer string
		flags                                 []string
	}{
		{name: "default GET", method: "GET", path: "/api/v2/openapi?x=a%2Fb&x=c"},
		{name: "explicit GET", method: "GET", path: "/api/v2/lenses?on=node-id", flags: []string{"--method", "GET"}},
		{name: "caller key", method: "POST", path: "/api/v1/issues/EX-1/comments", key: "caller-key", body: "{ \"text\": \"example\" }\n", prefer: dispatchwire.RecipientPreference, flags: []string{"--method", "POST", "--idempotency-key", "caller-key", "--body", "{ \"text\": \"example\" }\n"}},
		{name: "no generated key", method: "PATCH", path: "/api/v2/issues/EX-1", body: "not JSON", prefer: dispatchwire.RecipientPreference, flags: []string{"--method", "PATCH", "--body", "not JSON"}},
		{name: "delete", method: "DELETE", path: "/api/v2/asks/01942af2-2000-7000-8000-000000000043/followers/s-1", prefer: dispatchwire.RecipientPreference, flags: []string{"--method", "DELETE"}},
		{name: "session move reservation", method: "POST", path: "/api/v2/session-moves", body: "{}", flags: []string{"--method", "POST", "--body", "{}"}},
		{name: "internal session move", method: "PUT", path: "/api/internal/session-moves/move-1", body: "{}", flags: []string{"--method", "PUT", "--body", "{}"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte("answer\x00\xff\n")
			x := &cmdtest.Exec{RawReplies: []cmdtest.Reply{{Status: http.StatusOK, Body: body}}}
			if err := callAPI(t, x, append([]string{"--path", tc.path}, tc.flags...)...); err != nil {
				t.Fatal(err)
			}
			if len(x.RawCalls) != 1 || len(x.Calls) != 0 || x.SessionReads != 1 {
				t.Fatalf("wanted one identity read and one raw request, got %d identity reads, %d raw and %d declared requests", x.SessionReads, len(x.RawCalls), len(x.Calls))
			}
			call := x.RawCalls[0]
			if call.Method != tc.method || call.Path != tc.path || string(call.Body) != tc.body || call.Header.Get("Idempotency-Key") != tc.key || call.Header.Get("Prefer") != tc.prefer || len(call.Header.Values("Prefer")) > 1 {
				t.Errorf("request = %#v", call)
			}
			if call.Header.Get("Dispatch-Invocation-Id") != "" || call.Header.Get("Dispatch-Invocation-Digest") != "" {
				t.Errorf("raw request has invocation headers: %v", call.Header)
			}
			if len(x.Printed) != 1 || x.Printed[0].Kind != clikit.Bytes || !bytes.Equal(x.Printed[0].Body, body) || x.Printed[0].Text != string(body) {
				t.Errorf("raw response changed: %#v", x.Printed)
			}
		})
	}
}

func TestAPIFileBound(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"body.dat", "-"} {
		for _, size := range []int{1048577, 26214401, 27262976, 27262977, 27262978} {
			t.Run(fmt.Sprintf("%s/%d", path, size), func(t *testing.T) {
				body := bytes.Repeat([]byte{'x'}, size)
				body[0], body[size-1] = 0, 0xff
				x := &cmdtest.Exec{Files: map[string][]byte{path: body}, RawReplies: []cmdtest.Reply{{Status: http.StatusNoContent}}}
				err := callAPI(t, x, "--path", "/api/v1/issues/EX-1/artifacts", "--method", "POST", "--body-file", path)
				if size > 27262976 {
					assertAPIUsage(t, x, err, "--body-file", "27262976")
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if len(x.RawCalls) != 1 || !bytes.Equal(x.RawCalls[0].Body, body) {
					t.Errorf("wanted one raw request with all %d input bytes", size)
				}
			})
		}
	}
}

func TestAPIUsage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		params []string
		want   []string
	}{
		{[]string{"--body", "/dev/stdin"}, []string{"--body-file -"}},
		{[]string{"--body=/dev/fd/0"}, []string{"--body-file -"}},
		{[]string{"--body", "/proc/self/fd/0"}, []string{"--body-file -"}},
		{[]string{"--path", "https://example.test/api/v2/openapi"}, []string{"--path"}},
		{[]string{"--path", "/api/v21/openapi"}, []string{"--path"}},
		{[]string{"--path", "/api/v2/%2e./internal/openapi"}, []string{"--path"}},
		{[]string{"--path", "/api/v2/../internal/openapi"}, []string{"--path"}},
		{[]string{"--path", "/api/v2/foo#part"}, []string{"--path"}},
		{[]string{"--method", "CONNECT"}, []string{"--method"}},
		{[]string{"--body", "x", "--body-file", "-"}, []string{"--body", "--body-file"}},
	} {
		t.Run(strings.Join(tc.params, " "), func(t *testing.T) {
			x := &cmdtest.Exec{}
			err := callAPI(t, x, append([]string{"--path", "/api/v2/issues/EX-1", "--method", "PATCH"}, tc.params...)...)
			assertAPIUsage(t, x, err, tc.want...)
		})
	}
}

func TestAPIPropagatesFailureWithoutResending(t *testing.T) {
	t.Parallel()
	failure := &dispatchclient.Error{Sent: true, Outcome: dispatchclient.Unknown}
	x := &cmdtest.Exec{RawReplies: []cmdtest.Reply{{Err: failure}, {Status: http.StatusOK}}}
	err := callAPI(t, x, "--path", "/api/v2/issues/EX-1", "--method", "PATCH")
	if !errors.Is(err, failure) || len(x.RawCalls) != 1 || len(x.Printed) != 0 {
		t.Fatalf("error = %v, requests = %d, output = %d", err, len(x.RawCalls), len(x.Printed))
	}
}

func callAPI(t *testing.T, x *cmdtest.Exec, flags ...string) error {
	t.Helper()
	x.Cmd = newAPICommand()
	if err := x.Cmd.ParseFlags(flags); err != nil {
		t.Fatal(err)
	}
	return runAPI(context.Background(), x, x.Cmd.Flags().Args())
}

func assertAPIUsage(t *testing.T, x *cmdtest.Exec, err error, want ...string) {
	t.Helper()
	var refusal *clikit.CommandError
	if !errors.As(err, &refusal) || refusal.Exit != clikit.BadUsage {
		t.Fatalf("wanted a usage refusal, got %v", err)
	}
	message := strings.Join(refusal.Problem.Problems, "\n")
	for _, text := range want {
		if !strings.Contains(message, text) {
			t.Errorf("refusal %q does not name %q", message, text)
		}
	}
	if len(x.RawCalls) != 0 || len(x.Calls) != 0 || len(x.Printed) != 0 || x.SessionReads != 0 {
		t.Errorf("invalid usage reached the executor: %d raw requests, %d declared steps, %d outputs, %d identity reads", len(x.RawCalls), len(x.Calls), len(x.Printed), x.SessionReads)
	}
}
