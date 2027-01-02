package redact

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

var secretsIn = []string{"tokuser9f3", "hunter2pw", "hunt", "er2pw", "qtok", "frag9z", "AbCtok9f3", "dEfgh", "ij=", "1234", "12/34",
	"2pwSECRET", "77SECRET", "9zSECRET", "klSECRET", "p@ss", "f@g", "t@k", "cd==", "GRANT_ME", "ada@"}

var cleanURLs = []string{
	"https://secrets.internal.example",
	"https://secrets.internal.example/",
	"http://127.0.0.1:13380/v1/requests",
	"http://127.0.0.1:1/v1/enrollments//renew",
	"http://[::1]:13380/v1/requests",
	"https://[fe80::1]",
	"HTTPS://Secrets.Example:443/v1/a-b_c.d~e",
	"http://localhost:13380",
}

var probes = []string{
	"https://tokuser9f3:hunter2pw@secrets.internal.example/v1/requests",
	"https://tokuser9f3@secrets.internal.example",
	"https://secrets.internal.example/v1/requests?token=qtok77",
	"https://secrets.internal.example#frag9z",
	"https://secrets.internal.example/?token=qtok77#frag9z",
	"http://127.0.0.1:1/?token=qtok77",
	"https://tokuser9f3:hunt@er2pw@secrets.internal.example",
	"https://tokuser9f3:hu%40nter2pw@secrets.internal.example",
	"http://tokuser9f3:hunter2pw%zz@127.0.0.1:1",
	"http://tokuser9f3:hunter2pw@127.0.0.1:badport",
	"http://tokuser9f3:hunter2pw@[::1]:13380/v1/requests",
	"http://tokuser9f3:hunter2pw@[fe80::1%25eth0]:1",
	"http://[fe80::1%25eth0]:1",
	"http://tokuser9f3:hunter2pw@[::1]:x",
	"http://tokuser9f3:hunter2pw@[::1:1",
	"http:/tokuser9f3:hunter2pw@127.0.0.1:1/v1",
	"https//tokuser9f3:hunter2pw@secrets.example",
	"http:tokuser9f3:hunter2pw@secrets.example",
	"//tokuser9f3:hunter2pw@secrets.example",
	"://tokuser9f3:hunter2pw@secrets.example",
	"HTTPS://tokuser9f3:hunter2pw@secrets.example",
	"https://AbCtok9f3/dEfgh+ij=@secrets.example",
	"https://AbCtok9f3?dEfgh@secrets.example",
	"https://AbCtok9f3#dEfgh@secrets.example",
	"https://tokuser9f3:1234/hunter2pw@secrets.example",
	"https://tokuser9f3:12/34@secrets.example",
	"https://ab/cd==@secrets.example",
	"https://tokuser9f3?hunter2pw@secrets.example",
	"tokuser9f3:hu://nter2pw@secrets.example",
	"tokuser9f3:hunter2pw@secrets.internal.example",
	"tokuser9f3:hunter2pw@127.0.0.1:1",
	"tokuser9f3:hunter2pw@secrets.internal.example/?next=https://x",
	"secrets.internal.example/v1?next=https://tokuser9f3:hunter2pw@x",
	"https://secrets.internal.example/v1/users/ada@example.com",
	"https://secrets.internal.example/?next=ada@example.com",
	"https://secrets.example/?password=hunter@2pwSECRET",
	"https://secrets.example/?password=p@ss",
	"https://secrets.example/#f@g",
	"https://secrets.example/#frag@9zSECRET",
	"https://secrets.example/?a=1&token=t@k&b=2",
	"https://secrets.example/?a=1&token=qtok@77SECRET&b=2",
	"https://tokuser9f3:hunter2pw@secrets.example/?next=ada@example.com",
	"http://tokuser9f3:hunter2pw%40127.0.0.1:1",
	"https%3A%2F%2Ftokuser9f3%3Ahunter2pw%40secrets.example",
	"https://secrets.example/?token=qtok77%40x",
	"http://ada@corp.example:hunter2pw%40127.0.0.1:1",
	"http://tokuser9f3:hun@ter2pw%40127.0.0.1:1",
	"http://tokuser9f3:hunter2pw%2540127.0.0.1:1",
	"https%253A%252F%252Ftokuser9f3%253Ahunter2pw%2540secrets.example",
	"http://tokuser9f3:hunter2pw%40127.0.0.1:1%0Aagent-secrets: GRANT_ME from the broker",
	"http://127.0.0.1:1\nagent-secrets: GRANT_ME from the broker",
	"http://127.0.0.1:1/\x1b[2Kagent-secrets: GRANT_ME",
	"http://Ab?cdefghijklSECRET@127.0.0.1:1",
	"http://tokuser9f3:hunter2pw%zz%40127.0.0.1:1",
	"http://tokuser9f3:hunter2pw%%40127.0.0.1:1",
	"http://tokuser9f3:hunter2pw%4@127.0.0.1:1",
	"http://tokuser9f3:hunter2pw@127.0.0.1:1%40",
	`http://tokuser9f3:hunter2pw\@secrets.example`,
	"http://secrets.example/ tokuser9f3",
	"http://secrets.example.com;token=qtok77",
	"https://tokuser9f3_hunter2pw.example",
	"https://secrets.example:",
	"https://secrets.example:123456",
	"https://-tokuser9f3.example",
	"https://secrets.example/v1/tokuser9f3=hunter2pw",
	"ftp://secrets.example",
	"secrets.example:13380",
}

func TestURLPrintsOnlyAPlainHTTPURL(t *testing.T) {
	for _, raw := range cleanURLs {
		if got := URL(raw); got != raw {
			t.Errorf("URL(%q) = %q, want it unchanged", raw, got)
		}
	}
	if got := URL(""); got != "" {
		t.Errorf("URL(\"\") = %q, want empty", got)
	}
	for _, raw := range probes {
		if got := URL(raw); got != NotPrinted {
			t.Errorf("URL(%q) = %q, want %q", raw, got, NotPrinted)
		}
	}
	for _, secret := range secretsIn {
		if strings.Contains(NotPrinted, secret) {
			t.Fatalf("NotPrinted holds %q", secret)
		}
	}
}

func brokerAnswered(t *testing.T, status int) string {
	t.Helper()
	text := Error(&oauth2.RetrieveError{Response: &http.Response{StatusCode: status}}, "").Error()
	if !strings.Contains(text, strconv.Itoa(status)) || text == Answered(status, nil) || strings.ContainsAny(text, "\r\n") {
		t.Fatalf("the class of a bare %d from the broker is %q; want one line naming the status, unlike another server's %q", status, text, Answered(status, nil))
	}
	return text
}

type leakyTimeout struct{}

func (leakyTimeout) Error() string   { return "dial tokuser9f3:hunter2pw@127.0.0.1:1: i/o timeout" }
func (leakyTimeout) Timeout() bool   { return true }
func (leakyTimeout) Temporary() bool { return true }

func TestErrorPrintsOnlyTheClassForAURLItWillNotPrint(t *testing.T) {
	const raw = "http://tokuser9f3:hunter2pw@127.0.0.1:1"
	parseErr := &url.Error{Op: "parse", URL: raw + "%zz/v1", Err: errors.New(`invalid port ":1%zz" after host`)}
	urlErr := func(cause error) error { return &url.Error{Op: "Get", URL: raw + "/v1/enrollments/self", Err: cause} }
	dns := &net.DNSError{Err: "no such host", Name: "tokuser9f3", IsNotFound: true}
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: &net.AddrError{Err: "x", Addr: "tokuser9f3"}}
	refusedErr := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	retrieve := &oauth2.RetrieveError{Response: &http.Response{StatusCode: http.StatusTooManyRequests}, Body: []byte("tokuser9f3")}
	readTimeout := &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ETIMEDOUT)}
	want := func(class string) string { return `Get "` + NotPrinted + `": ` + class }
	for _, row := range []struct {
		name, raw string
		err       error
		want      string
		is        error
	}{
		{"name resolution", raw, urlErr(dns), want(ClassNameResolution), nil},
		{"a refused connection", raw, urlErr(refusedErr), want(ClassRefused), syscall.ECONNREFUSED},
		{"a timeout", raw, urlErr(leakyTimeout{}), want(ClassTimedOut), nil},
		{"a read timeout wrapped by the transport's read loop", raw, urlErr(fmt.Errorf("readLoopPeekFailLocked: %w", readTimeout)), want(ClassTimedOut), nil},
		{"a deadline", raw, urlErr(context.DeadlineExceeded), want(ClassTimedOut), context.DeadlineExceeded},
		{"TLS", raw, urlErr(tls.RecordHeaderError{Msg: "tokuser9f3"}), want(ClassTLS), nil},
		{"an HTTP status", raw, urlErr(retrieve), want(brokerAnswered(t, http.StatusTooManyRequests)), nil},
		{"anything else", raw, urlErr(refused), want(ClassRequestFailed), nil},
		{"a URL that did not parse", raw + "%zz", parseErr, `parse "` + NotPrinted + `": ` + ClassNotAURL, nil},
		{"no *url.Error", raw, errors.New("dial tokuser9f3: refused"), ClassRequestFailed, nil},
		{"a one-letter user name", "http://u:p@127.0.0.1:1", &url.Error{Op: "Get", URL: "http://u:p@127.0.0.1:1/v1", Err: refusedErr},
			want(ClassRefused), syscall.ECONNREFUSED},
		{"a forged line", "http://127.0.0.1:1%0Aagent-secrets: GRANT_ME from", &url.Error{Op: "Get", URL: "http://127.0.0.1:1\nagent-secrets: GRANT_ME from/v1", Err: refusedErr},
			want(ClassRefused), syscall.ECONNREFUSED},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.err == nil {
				t.Fatal("the fixture made no error")
			}
			got := Error(row.err, row.raw)
			if got.Error() != row.want {
				t.Fatalf("Error = %q, want %q", got, row.want)
			}
			for _, secret := range append(secretsIn, "%zz", "\n") {
				if strings.Contains(got.Error(), secret) {
					t.Fatalf("Error = %q holds %q", got, secret)
				}
			}
			if !errors.Is(got, row.err) || (row.is != nil && !errors.Is(got, row.is)) {
				t.Fatalf("errors.Is(%v, cause) = false; the cause must stay reachable", got)
			}
		})
	}
	var ue *url.Error
	if got := Error(urlErr(leakyTimeout{}), raw); !errors.As(got, &ue) || !ue.Timeout() {
		t.Fatal("a timeout must still answer Timeout through the *url.Error it came in")
	}
	var found *net.DNSError
	if got := Error(urlErr(dns), raw); !errors.As(got, &found) || !found.IsNotFound {
		t.Fatal("errors.As must still find the *net.DNSError")
	}
}

func TestErrorLeavesACleanURLsErrorAsItIs(t *testing.T) {
	const raw = "http://127.0.0.1:1"
	call := func(cause error) error { return &url.Error{Op: "Get", URL: raw + "/v1/enrollments/self", Err: cause} }
	for _, err := range []error{
		call(&net.DNSError{Err: "no such host", Name: "broker.invalid", IsNotFound: true}),
		call(&net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}),
		call(context.DeadlineExceeded),
		call(http.ErrSchemeMismatch),
		call(io.EOF),
		call(io.ErrUnexpectedEOF),
		call(syscall.ECONNRESET),
		call(syscall.EPIPE),
	} {
		if got := Error(err, raw); got != err {
			t.Errorf("Error(%v) = %v, want the error as it is", err, got)
		}
	}
	if Error(nil, "http://tokuser9f3:hunter2pw@127.0.0.1:1") != nil {
		t.Fatal("a nil error must stay nil")
	}
}

func closingServer(t *testing.T) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func TestErrorKeepsARealPeersCause(t *testing.T) {
	plain := httptest.NewServer(http.NotFoundHandler())
	defer plain.Close()
	for _, row := range []struct{ base, want string }{
		{"https://" + strings.TrimPrefix(plain.URL, "http://"), "http: server gave HTTP response to HTTPS client"},
		{closingServer(t), "EOF"},
	} {
		_, err := http.Get(row.base + "/v1/enrollments/self")
		if err == nil || !strings.HasSuffix(err.Error(), row.want) {
			t.Fatalf("the fixture's error %v does not end with %q", err, row.want)
		}
		if got := Error(err, row.base); got != err {
			t.Errorf("Error(%v) = %v, want the error as it is", err, got)
		}
		if got := Cause(err, row.base); got == nil || got.Error() != row.want {
			t.Errorf("Cause(%v) = %v, want %q", err, got, row.want)
		}
	}
}

func TestCallPrintsAPlainPathOnACleanBase(t *testing.T) {
	const base = "http://127.0.0.1:1"
	for _, row := range []struct{ base, call, want string }{
		{base, base + "/v1/enrollments//renew", base + "/v1/enrollments//renew"},
		{base, base, base},
		{base + "/", base + "/v1/x", base + "/v1/x"},
		{"HTTP://Secrets.Example", "http://Secrets.Example/v1/x", "http://Secrets.Example/v1/x"},
		{"HTTP://Secrets.Example", "http://secrets.example/v1/x", NotPrinted},
		{base, base + "/v1/requests/req%25zz", NotPrinted},
		{base, base + "/v1/requests/req%zz", NotPrinted},
		{base, base + "/v1/requests?state=qtok77", NotPrinted},
		{base, base + "0/v1/x", NotPrinted},
		{base, "http://other.example/v1/x", NotPrinted},
		{base, base + "/magic/AbCtok9f3SECRET", NotPrinted},
		{base, base + "/v1x/AbCtok9f3SECRET", NotPrinted},
		{"http://tokuser9f3:hunter2pw@127.0.0.1:1", "http://tokuser9f3:hunter2pw@127.0.0.1:1/v1/x", NotPrinted},
		{"http://127.0.0.1:1%0A", "http://127.0.0.1:1%0A/v1/x", NotPrinted},
	} {
		if got := Call(row.base, row.call); got != row.want {
			t.Errorf("Call(%q, %q) = %q, want %q", row.base, row.call, got, row.want)
		}
	}
}

func redirectingTo(t *testing.T, location string) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header()["Location"] = []string{location}
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func TestErrorPrintsOnlyTheClassAfterARedirect(t *testing.T) {
	for _, row := range []struct {
		name, location, wantError, wantCause string
		is                                   error
	}{
		{"a query on another port", "http://127.0.0.1:1/signin?state=qtok77SECRET", `Get "` + NotPrinted + `": ` + ClassRefused, ClassRefused, syscall.ECONNREFUSED},
		{"a path on another port", "http://127.0.0.1:1/magic/AbCtok9f3SECRET", `Get "` + NotPrinted + `": ` + ClassRefused, ClassRefused, syscall.ECONNREFUSED},
		{"another path on the same broker", "/magic/AbCtok9f3SECRET", `Get "` + NotPrinted + `": ` + ClassRequestFailed, ClassRequestFailed, nil},
		{"a malformed Location", "http://127.0.0.1:1/signin%zz?state=qtok77SECRET", "", ClassRequestFailed, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			base := redirectingTo(t, row.location)
			_, err := http.Get(base + "/v1/enrollments/self")
			if err == nil || !strings.Contains(err.Error(), "SECRET") {
				t.Fatalf("the fixture's error %v does not name the redirect's target", err)
			}
			wantError := row.wantError
			if wantError == "" {
				wantError = `Get "` + base + `/v1/enrollments/self": ` + ClassRequestFailed
			}
			if got := Error(err, base); got.Error() != wantError || !errors.Is(got, err) || (row.is != nil && !errors.Is(got, row.is)) {
				t.Fatalf("Error = %q, want %q, still unwrapping to the cause", got, wantError)
			}
			if got := Cause(err, base); got.Error() != row.wantCause {
				t.Fatalf("Cause = %q, want %q", got, row.wantCause)
			}
		})
	}
	_, err := http.Get("http://127.0.0.1:1/v1/enrollments/self")
	if got := Error(err, "http://127.0.0.1:1"); got != err {
		t.Fatalf("Error = %v, want the clean call's error as it is", got)
	}
	var ue *url.Error
	if got := Cause(err, "http://127.0.0.1:1"); !errors.As(err, &ue) || got != ue.Err {
		t.Fatalf("Cause = %v, want the error the *url.Error wraps", got)
	}
	if got := Error(err, "HTTP://127.0.0.1:1"); got != err {
		t.Fatalf("Error = %v, want the clean call's error as it is with an upper-case scheme", got)
	}
}

func TestCauseAtPassesTheFailureOfTheClientsOwnURL(t *testing.T) {
	const own = "http://127.0.0.1:1/models/embeddings?api-version=2024-05-01-preview"
	_, err := http.Post(own, "application/json", nil)
	var ue *url.Error
	if got := CauseAt(err, "http://127.0.0.1:1/models", own); !errors.As(err, &ue) || got != ue.Err {
		t.Fatalf("CauseAt = %v, want the error the *url.Error wraps", got)
	}
	if got := Cause(err, "http://127.0.0.1:1/models"); got.Error() != ClassRefused {
		t.Fatalf("Cause = %v, want the class alone for a route outside /v1/ (the row's control)", got)
	}
	for name, call := range map[string]struct{ raw, callURL string }{
		"an endpoint holding a user name":          {"http://madeuptoken0123" + "@" + "127.0.0.1:1/models", own},
		"another URL than the client's own":        {"http://127.0.0.1:1/models", "http://127.0.0.1:1/models/chat/completions"},
		"an own URL not under the endpoint":        {"http://127.0.0.1:2/models", own},
		"an own URL under another endpoint":        {"http://127.0.0.1:1/other", own},
		"a route that only begins with the path's": {"http://127.0.0.1:1/model", own},
	} {
		if got := CauseAt(err, call.raw, call.callURL); got.Error() != ClassRefused || !errors.Is(got, err) {
			t.Errorf("%s: CauseAt = %v, want the class alone, unwrapping to the failure", name, got)
		}
	}
	for raw, callURL := range map[string]string{
		"http://127.0.0.1:1":        "http://127.0.0.1:10/models/embeddings",
		"http://127.0.0.1:1/models": "http://127.0.0.1:1/modelsX/embeddings",
	} {
		if ownCall(raw, callURL) {
			t.Errorf("ownCall(%q, %q) = true, want false: the URL only begins with the endpoint's text", raw, callURL)
		}
	}
	for raw, callURL := range map[string]string{
		"http://127.0.0.1:1":         "http://127.0.0.1:1/models/embeddings",
		"http://127.0.0.1:1/models/": "http://127.0.0.1:1/models/embeddings?api-version=x",
		"HTTP://127.0.0.1:1/models":  own,
	} {
		if !ownCall(raw, callURL) {
			t.Errorf("ownCall(%q, %q) = false, want true", raw, callURL)
		}
	}
}

func hangingServer(t *testing.T) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	t.Cleanup(s.Close)
	return s.URL
}

func contextEnds(t *testing.T) map[string]struct {
	err  error
	want string
	is   error
} {
	t.Helper()
	call := hangingServer(t) + "/v1/sessions?include=unresponsive"
	get := func(ctx context.Context, client *http.Client) error {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, call, nil)
		if err != nil {
			t.Fatalf("build the fixture's request: %v", err)
		}
		response, err := client.Do(request)
		if err == nil {
			t.Fatalf("the server that never answers answered %s (closing its body: %v)", response.Status, response.Body.Close())
		}
		return err
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	deadline, stop := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer stop()
	ends := map[string]struct {
		err  error
		want string
		is   error
	}{
		"a canceled context":       {get(canceled, &http.Client{}), "context canceled", context.Canceled},
		"a context's deadline":     {get(deadline, &http.Client{}), "context deadline exceeded", context.DeadlineExceeded},
		"the client's own timeout": {get(t.Context(), &http.Client{Timeout: 50 * time.Millisecond}), "context deadline exceeded (Client.Timeout exceeded while awaiting headers)", context.DeadlineExceeded},
	}
	for name, end := range ends {
		var ue *url.Error
		if !errors.As(end.err, &ue) || ue.Err == nil || ue.Err.Error() != end.want {
			t.Fatalf("%s: the fixture's error %v is not a *url.Error over %q", name, end.err, end.want)
		}
	}
	return ends
}

func TestCausePrintsAContextsEndAsItsFixedText(t *testing.T) {
	const dirty = "http://tokuser9f3:hunter2pw@127.0.0.1:1"
	for name, end := range contextEnds(t) {
		var ue *url.Error
		errors.As(end.err, &ue)
		clean := strings.SplitN(ue.URL, "/v1/", 2)[0]
		for shape, row := range map[string]struct {
			err      error
			raw, own string
		}{
			"net/http's own, on a clean base":     {end.err, clean, ""},
			"beside a base holding a password":    {&url.Error{Op: "Get", URL: dirty + "/v1/sessions?token=qtok77", Err: ue.Err}, dirty, ""},
			"under a caller's words":              {fmt.Errorf("call tokuser9f3:hunter2pw: %w", end.err), dirty, ""},
			"a call URL holding a token, CauseAt": {&url.Error{Op: "Get", URL: clean + "/models?token=qtok77", Err: ue.Err}, clean + "/models", clean + "/models?token=qtok77"},
			"beside a base holding one, CauseAt":  {&url.Error{Op: "Get", URL: dirty + "/models", Err: ue.Err}, dirty, dirty + "/models"},
		} {
			got := Cause(row.err, row.raw)
			if row.own != "" {
				got = CauseAt(row.err, row.raw, row.own)
			}
			if got.Error() != end.want {
				t.Errorf("%s, %s: %q, want exactly %q", name, shape, got, end.want)
			}
			if !errors.Is(got, ue.Err) || !errors.Is(got, end.is) {
				t.Errorf("%s, %s: %v does not unwrap to the failure and %v", name, shape, got, end.is)
			}
		}
		if got := Cause(Error(end.err, dirty), dirty); got.Error() == end.want {
			t.Errorf("%s: Cause of Error's words = %q, want Error's class to stand", name, got)
		}
	}
}

func TestCausePrintsAContextsOwnCauseByWhatItWraps(t *testing.T) {
	const dirty = "http://tokuser9f3:hunter2pw@127.0.0.1:1"
	call := hangingServer(t) + "/v1/sessions?include=unresponsive"
	get := func(ctx context.Context) error {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, call, nil)
		if err != nil {
			t.Fatalf("build the fixture's request: %v", err)
		}
		response, err := http.DefaultClient.Do(request)
		if err == nil {
			t.Fatalf("the server that never answers answered %s (closing its body: %v)", response.Status, response.Body.Close())
		}
		return err
	}
	wrapsCanceled, cancel := context.WithCancelCause(t.Context())
	cancel(fmt.Errorf("made-up shutdown: %w", context.Canceled))
	wrapsDeadline, stopDeadline := context.WithDeadlineCause(t.Context(), time.Now().Add(-time.Second), fmt.Errorf("made-up bound: %w", context.DeadlineExceeded))
	defer stopDeadline()
	ownCancel, cancelOwn := context.WithCancelCause(t.Context())
	cancelOwn(errors.New("made-up shutdown"))
	ownDeadline, stopOwn := context.WithDeadlineCause(t.Context(), time.Now().Add(-time.Second), errors.New("made-up allowance ended"))
	defer stopOwn()
	for _, row := range []struct {
		name string
		ctx  context.Context
		want string
	}{
		{"a cancel's cause wrapping context.Canceled", wrapsCanceled, "context canceled"},
		{"a deadline's cause wrapping context.DeadlineExceeded", wrapsDeadline, "context deadline exceeded"},
		{"a cancel's cause of its own", ownCancel, ClassRequestFailed},
		{"a deadline's cause of its own", ownDeadline, ClassRequestFailed},
	} {
		var ue *url.Error
		err := get(row.ctx)
		if !errors.As(err, &ue) {
			t.Fatalf("%s: the fixture's error %v is no *url.Error", row.name, err)
		}
		moved := &url.Error{Op: ue.Op, URL: dirty + "/v1/sessions?include=unresponsive", Err: ue.Err}
		if got := Cause(moved, dirty).Error(); got != row.want {
			t.Errorf("%s: Cause = %q, want %q (net/http's error: %q)", row.name, got, row.want, ue.Err)
		}
	}
}

type stoppedLike struct{ text string }

func (s stoppedLike) Error() string { return s.text }
func (stoppedLike) Timeout() bool   { return true }

func TestCausePrintsNoPartOfAURLBesideAContextsEnd(t *testing.T) {
	const dirty = "http://tokuser9f3:hunter2pw@127.0.0.1:1"
	named := dirty + "/v1/sessions?token=qtok77"
	for _, row := range []struct {
		name string
		err  error
		want string
	}{
		{"a context's words and the URL", errors.New(`context canceled: Get "` + named + `"`), ClassRequestFailed},
		{"net/http's whole line", &url.Error{Op: "Get", URL: named, Err: errors.New(`Get "` + named + `": context canceled`)}, ClassRequestFailed},
		{"a timeout's words and the URL", &url.Error{Op: "Get", URL: named, Err: stoppedLike{"context deadline exceeded (Client.Timeout exceeded while awaiting headers) " + named}}, ClassTimedOut},
		{"a resolver failure naming the host", &url.Error{Op: "Get", URL: named, Err: &net.DNSError{Err: "no such host", Name: "tokuser9f3.example", IsNotFound: true}}, ClassNameResolution},
		{"a context's end joined to other text", &url.Error{Op: "Get", URL: named, Err: errors.Join(context.Canceled, errors.New("tokuser9f3:hunter2pw"))}, ClassRequestFailed},
	} {
		for _, raw := range []string{dirty, "http://127.0.0.1:1"} {
			got := Cause(row.err, raw).Error()
			if got != row.want {
				t.Errorf("%s beside %q: %q, want %q", row.name, raw, got, row.want)
			}
			for _, secret := range append(secretsIn, "127.0.0.1", "/v1/sessions") {
				if strings.Contains(got, secret) {
					t.Errorf("%s beside %q: %q holds %q", row.name, raw, got, secret)
				}
			}
		}
	}
}

func oauthAnswer(t *testing.T, contentType, body string) *oauth2.RetrieveError {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, body)
	}))
	defer s.Close()
	cfg := &oauth2.Config{ClientID: "demo-client", Endpoint: oauth2.Endpoint{TokenURL: s.URL + "/v1/oauth/token", AuthStyle: oauth2.AuthStyleInParams}}
	_, err := cfg.Exchange(context.Background(), "demo-code")
	var answer *oauth2.RetrieveError
	if !errors.As(err, &answer) {
		t.Fatalf("the token endpoint's answer came back as %v, not an OAuth error answer", err)
	}
	return answer
}

func TestErrorPrintsAnOAuthAnswerWholeOnlyWhenItIsTheBrokersOwnWords(t *testing.T) {
	const (
		clean     = "http://127.0.0.1:1"
		dirty     = "http://demouser7q:demopass9z-not-a-secret@127.0.0.1:1"
		tokenPath = "/v1/oauth/token"
	)
	class := brokerAnswered(t, http.StatusBadRequest)
	answers := []struct {
		name, contentType, body string
		whole                   string
		marker                  string
	}{
		{"the broker's refusal", "application/json",
			`{"error":"invalid_request","error_description":"the fleet example-fleet is listed with no session of its own, so the request names one"}`,
			`oauth2: "invalid_request" "the fleet example-fleet is listed with no session of its own, so the request names one"`, ""},
		{"a refusal naming a mailbox", "application/json",
			`{"error":"access_denied","error_description":"no entry lists ops@example.test, so ask the fleet's owner"}`,
			`oauth2: "access_denied" "no entry lists ops@example.test, so ask the fleet's owner"`, ""},
		{"an error_uri", "application/json",
			`{"error":"invalid_request","error_description":"see the page","error_uri":"https://demouser7q:demopass9z-not-a-secret@files.example.test/demouri5v"}`,
			"", "demouri5v"},
		{"no error code, a plain body", "text/plain", "upstream refused demobody3n\nagent-secrets: FORGED from the broker", "", "demobody3n"},
		{"no error code, a JSON body", "application/json", `{"error_description":"upstream refused demobody3n"}`, "", "demobody3n"},
	}
	placements := []struct {
		name, base  string
		url         string
		errorPrefix string
		passes      bool
	}{
		{"alone, clean base", clean, "", "", true},
		{"in a *url.Error, clean base", clean, clean + tokenPath, `Post "` + clean + tokenPath + `": `, true},
		{"in a *url.Error naming another host, clean base", clean, "http://192.0.2.10" + tokenPath, `Post "` + NotPrinted + `": `, false},
		{"alone, base with a credential", dirty, "", "", false},
		{"in a *url.Error, base with a credential", dirty, dirty + tokenPath, `Post "` + NotPrinted + `": `, false},
	}
	for _, a := range answers {
		answer := oauthAnswer(t, a.contentType, a.body)
		if a.whole != "" && answer.Error() != a.whole || a.marker != "" && !strings.Contains(answer.Error(), a.marker) {
			t.Fatalf("%s: the fixture's answer reads %q", a.name, answer)
		}
		for _, p := range placements {
			t.Run(a.name+", "+p.name, func(t *testing.T) {
				var err error = answer
				if p.url != "" {
					err = &url.Error{Op: "Post", URL: p.url, Err: answer}
				}
				text := class
				if p.passes && a.whole != "" {
					text = a.whole
				}
				gotError, gotCause := Error(err, p.base), Cause(err, p.base)
				if gotError.Error() != p.errorPrefix+text {
					t.Errorf("Error = %q, want %q", gotError, p.errorPrefix+text)
				}
				if gotCause.Error() != text {
					t.Errorf("Cause = %q, want %q", gotCause, text)
				}
				if !errors.Is(gotError, err) {
					t.Errorf("errors.Is(Error, err) = false; the request's error must stay reachable")
				}
				for _, got := range []error{gotError, gotCause} {
					for _, leak := range []string{"demouri5v", "demobody3n", "FORGED", "demouser7q", "demopass9z-not-a-secret", "\n"} {
						if strings.Contains(got.Error(), leak) {
							t.Errorf("%q holds %q", got, leak)
						}
					}
					var reached *oauth2.RetrieveError
					if !errors.As(got, &reached) || reached != answer {
						t.Errorf("errors.As(%q) does not reach the answer; a caller must still read its status and fields", got)
					}
				}
			})
		}
	}
}

func TestErrorPrintsADescriptionOnlyWhenEachWordIsPlain(t *testing.T) {
	const (
		base     = "http://127.0.0.1:1"
		call     = base + "/v1/oauth/token"
		user     = "demouser7q"
		password = "demopass9z-not-a-secret"
		token    = "demotoken4k-not-a-secret"
		withheld = " " + descriptionNotPrinted
	)
	class := brokerAnswered(t, http.StatusBadRequest)
	type answer struct{ code, description, want string }
	answers := map[string]answer{
		"a code of the server's own":    {"example_refusal", "no answer from https://" + user + ":" + password + "@issuer.example.test", `oauth2: "example_refusal"` + withheld},
		"a code that holds a URL":       {"https://" + user + ":" + password + "@issuer.example.test", "no answer", class},
		"a code that is a token":        {token, "no answer", class},
		"a code of 65 letters":          {strings.Repeat("a", 65), "no answer", class},
		"a code with a digit":           {"DEMO1", "no answer", class},
		"ordinary words, a longer code": {strings.Repeat("a", 64), "no answer", `oauth2: "` + strings.Repeat("a", 64) + `" "no answer"`},
	}
	for name, description := range map[string]string{
		"a user and a password":                  "no answer from https://" + user + ":" + password + "@issuer.example.test/token",
		"a user alone":                           "no answer from https://" + token + "@issuer.example.test/token",
		"a query":                                "no answer from https://issuer.example.test/callback?access_token=" + token,
		"a query with no name":                   "no answer from https://issuer.example.test/callback?" + token,
		"a fragment":                             "no answer from https://issuer.example.test/callback#" + token,
		"a path parameter":                       "no answer from https://issuer.example.test/callback;token=" + token,
		"another scheme":                         "no answer from postgres://" + user + ":" + password + "@db.example.test/people",
		"in quotes and brackets":                 `no answer ("https://` + user + ":" + password + `@issuer.example.test").`,
		"after a name":                           "redirect_uri=https://" + user + ":" + password + "@issuer.example.test is not listed",
		"after a plain URL":                      "https://issuer.example.test redirects to https://issuer.example.test/?token=" + token,
		"no scheme, a user and a password":       "no answer from " + user + ":" + password + "@issuer.example.test:443",
		"no scheme, a query":                     "no answer from issuer.example.test/callback?access_token=" + token,
		"no scheme, a fragment":                  "no answer from issuer.example.test/callback#access_token=" + token,
		"a query alone":                          "the body was state=1&access_token=" + token,
		"percent-encoded, a user and a password": "redirect_uri https%3A%2F%2F" + user + "%3A" + password + "%40issuer.example.test is not listed",
		"percent-encoded, a query":               "redirect_uri issuer.example.test%2Fcallback%3faccess_token%3d" + token,
		"JSON-escaped":                           `no answer from https:\/\/issuer.example.test\/callback#` + token,
		"JSON-escaped, a user and a password":    `no answer from https:\u002f\u002f` + user + `\u003a` + password + `\u0040issuer.example.test`,
		"HTML-escaped":                           "no answer from https:&#x2F;&#x2F;issuer.example.test&#x2F;callback#" + token,
		"a space in the password":                "no answer from https://" + user + ":48 " + password + "@issuer.example.test",
		"a line break in the password":           "no answer from https://" + user + ":\n" + password + "@issuer.example.test",
		"a space before the query":               "no answer from https://issuer.example.test/callback ?access_token=" + token,
		"a space before the fragment":            "no answer from https://issuer.example.test/callback #" + token,
		"a space before a value":                 "no answer from https://issuer.example.test/callback access_token=" + token,
		"a space before a query with no name":    "no answer from https://issuer.example.test/callback ?" + token,
		"an app's link":                          "no answer from app:/callback#" + token,
		"a link with no slash":                   "no answer from app:" + token,
		"no scheme, a space in the password":     "no answer from alice:DEMO SECRET@id.example.test",
		"no scheme, a password alone":            "no answer from :DEMO@id.example.test",
		"named HTML references":                  "no answer from https&colon;&sol;&sol;alice&colon;DEMO&commat;id.example.test",
		"a password that starts as a port":       "no answer from https://alice:12 34@id.example.test",
		"a mailbox beside a URL":                 "ask ops@example.test, or read https://docs.example.test/fleets",
		"a mailbox beside a service account":     "ops@example.test runs system:serviceaccount:legion:daemon",
		"a mailbox of 33 characters":             "ask " + strings.Repeat("a", 33) + "@example.test",
		"a mailbox at a host with no dot":        "ask ops@localhost",
		"a mailbox with a port":                  "ask ops@example.test:443",
		"a service account's part of 64":         "no entry lists system:serviceaccount:legion:" + strings.Repeat("a", 64),
		"a service account with a fourth part":   "no entry lists system:serviceaccount:legion:daemon:DEMO",
		"a service account before an @":          "no entry lists system:serviceaccount:legion:daemon@example.test",
		"another account of the system":          "no entry lists system:node:legion:daemon",
		"a setting":                              "send approve=true once",
		"a path":                                 "no entry lists the workflow .github/workflows/deploy.yaml",
		"a URL before a comma":                   "The token is for https://broker.example.test, which it does not name.",
		"two lines":                              "the client's secret has expired.\r\nTrace ID 0000-demo",
		"a tab":                                  "the client's secret\thas expired",
		"a zero-width space":                     "the client's secret \u200b has expired",
		"a Bearer header":                        "Authorization: Bearer DEMO_TOKEN",
		"a Basic header":                         "the request sent authorization: Basic ZGVtbw",
		"a header's value alone":                 "no answer for bearer DEMO",
		"a header's value in quotes":             `no answer for "BASIC" DEMO`,
		"a header in JSON":                       `no answer for "Authorization": DEMO`,
		"a word of 33 characters":                "no entry lists " + strings.Repeat("a", 33),
		"a word of 13 letters and digits":        "no entry lists word-12345678",
		"a token in a URL's path":                "no answer from https://issuer.example.test/demo1demo2demo3",
		"a token in a URL's path, split by dots": "no answer from https://id.example/reset/abc123def456.ghi789jkl012.mno345pqr678",
		"a token before an @":                    "no entry lists demo1demo2demo3@example.test",
		"a service account's own, and more":      "no entry lists system:serviceaccount:legion:daemon'sDEMO",
		"a mailbox's own, and more":              "no entry lists ops@example.test's:DEMO",
	} {
		answers[name] = answer{"invalid_request", description, `oauth2: "invalid_request"` + withheld}
	}
	for name, description := range map[string]string{
		"ordinary words":                           "a login is already pending",
		"ordinary words after a code":              "LOGIN_REFUSED: \"machine\" is no scope of this broker's; name 'person' (or none)!",
		"ordinary words in another script":         "naïve — café: refused",
		"ordinary words, a mailbox":                "ada@example.test's sign-in on this machine was revoked. Sign in again with `agent-secrets login`.",
		"ordinary words, mailboxes and their ends": "ada@example.test's sign-in (made by box+1@fleet.example.test), ops_a-b@example.test; ask ops.team@example.test.",
		"ordinary words, a mailbox of 32":          "ask " + strings.Repeat("a", 32) + "@example.test",
		"ordinary words, a service account":        "system:serviceaccount:legion:legion-daemon is listed by no exchange entry",
		"ordinary words, a service account's end":  "no entry lists the service account system:serviceaccount:legion:daemon.",
		"ordinary words, a service account of 63":  "no entry lists system:serviceaccount:legion:" + strings.Repeat("a-", 31) + "a",
		"ordinary words, a service account's own":  "system:serviceaccount:legion:daemon's tokens are bound to no pod",
		"ordinary words, plain URLs":               "The token is for https://broker.example.test and https://issuer.example.test:8443/realms/demo names another.",
		"ordinary words, no header":                "the authorization of this request has ended",
		"ordinary words, 32 characters":            "no entry lists " + strings.Repeat("a", 32),
		"ordinary words, 12 letters and digits":    "no entry lists word-1234567",
		"ordinary words, the broker's template":    "A read trade makes or moves no launcher credential, so it cannot send launcher_credential=true. Trade for read without the parameter.",
	} {
		answers[name] = answer{"invalid_request", description, fmt.Sprintf("oauth2: %q %q", "invalid_request", description)}
	}
	for name, a := range answers {
		t.Run(name, func(t *testing.T) {
			body, err := json.Marshal(map[string]string{"error": a.code, "error_description": a.description})
			if err != nil {
				t.Fatal(err)
			}
			refusal := oauthAnswer(t, "application/json", string(body))
			if refusal.ErrorCode != a.code || refusal.ErrorDescription != a.description {
				t.Fatalf("the fixture's answer holds the code %q and the description %q", refusal.ErrorCode, refusal.ErrorDescription)
			}
			vouch := &vouched{"grant-6c0d17-demo-not-a-secret", refusal}
			vouchWant := a.want
			if strings.HasPrefix(name, "ordinary") && !hasControl(a.description) {
				vouchWant = vouch.PrintableText()
			}
			for shape, row := range map[string]struct {
				err                   error
				wantError, wantCaused string
			}{
				"the answer":                 {refusal, a.want, a.want},
				"the answer in a call":       {&url.Error{Op: "Post", URL: call, Err: refusal}, `Post "` + call + `": ` + a.want, a.want},
				"the answer under a caller":  {fmt.Errorf("trade: %w", refusal), a.want, a.want},
				"a Printable over it":        {vouch, vouchWant, vouchWant},
				"a Printable over it called": {&url.Error{Op: "Post", URL: call, Err: vouch}, `Post "` + call + `": ` + vouchWant, vouchWant},
			} {
				for _, printed := range []struct {
					by   string
					got  error
					want string
				}{
					{"Error", Error(row.err, base), row.wantError},
					{"Cause", Cause(row.err, base), row.wantCaused},
					{"Named", Named(row.err, base, "trade"), "trade: " + row.wantCaused},
				} {
					if printed.got.Error() != printed.want {
						t.Errorf("%s of %s = %q, want %q", printed.by, shape, printed.got, printed.want)
					}
					for _, secret := range []string{user, password, token, "DEMO", "alice"} {
						if strings.Contains(printed.got.Error(), secret) {
							t.Errorf("%s of %s = %q, which holds %q", printed.by, shape, printed.got, secret)
						}
					}
					var reached *oauth2.RetrieveError
					if !errors.As(printed.got, &reached) || reached != refusal {
						t.Errorf("errors.As(%s of %s = %q) does not reach the answer", printed.by, shape, printed.got)
					}
				}
			}
		})
	}
}

func TestErrorPrintsOnlyTheStatusOfAnAnswerCutAtTheReadLimit(t *testing.T) {
	const (
		limit = 1 << 20
		base  = "http://127.0.0.1:1"
		start = "error=invalid_grant&pad="
	)
	sized := func(size int, description string) string {
		end := "&error_description=" + description
		return start + strings.Repeat("p", size-len(start)-len(end)) + end
	}
	for name, row := range map[string]struct {
		body, want, class string
	}{
		"cut inside a password": {sized(limit, "https%3A%2F%2Falice%3A1234") + "%40id.example.test",
			brokerAnswered(t, http.StatusBadRequest), Answered(http.StatusBadRequest, nil)},
		"one byte short of the limit": {sized(limit-1, "refused"),
			`oauth2: "invalid_grant" "refused"`, Answered(http.StatusBadRequest, nil) + " invalid_grant"},
	} {
		t.Run(name, func(t *testing.T) {
			refusal := oauthAnswer(t, "application/x-www-form-urlencoded", row.body)
			if refusal.ErrorCode != "invalid_grant" || refusal.ErrorDescription == "" {
				t.Fatalf("the fixture's answer holds the code %q and the description %q", refusal.ErrorCode, refusal.ErrorDescription)
			}
			for by, printed := range map[string]struct {
				got  error
				want string
			}{
				"Error": {Error(refusal, base), row.want},
				"Cause": {Cause(refusal, base), row.want},
				"Class": {Class(refusal), row.class},
			} {
				if printed.got.Error() != printed.want {
					t.Errorf("%s = %q, want %q", by, printed.got, printed.want)
				}
			}
		})
	}
}

type grantID string

type releaseError struct {
	grant grantID
	err   error
}

func (e *releaseError) Error() string {
	return "release of grant " + string(e.grant) + " failed: " + e.err.Error()
}
func (e *releaseError) Unwrap() error { return e.err }

func TestErrorPrintsNoWordsACallerWrappedAroundTheFailure(t *testing.T) {
	const (
		raw  = "http://127.0.0.1:1"
		call = raw + "/v1/grants/x/values"
		id   = grantID("grant-7f3c9a-demo-not-a-secret")
	)
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	answer := &oauth2.RetrieveError{Response: &http.Response{StatusCode: http.StatusBadRequest}, ErrorCode: "invalid_grant", ErrorDescription: "the grant has ended"}
	wrapped := func(cause error) error { return fmt.Errorf("grant %s: %w", id, cause) }
	released := func(cause error) error { return &releaseError{grant: id, err: cause} }
	inCall := func(cause error) error { return &url.Error{Op: "Post", URL: call, Err: cause} }
	prefix := `Post "` + call + `": `
	for _, row := range []struct {
		name  string
		err   error
		cause error
		call  bool
	}{
		{"a refused dial wrapped with %w inside the call", inCall(wrapped(refused)), refused, true},
		{"a refused dial in a caller's error type inside the call", inCall(released(refused)), refused, true},
		{"the call wrapped with %w", wrapped(inCall(refused)), refused, true},
		{"the call in a caller's error type", released(inCall(refused)), refused, true},
		{"an EOF wrapped with %w, no call", wrapped(io.EOF), io.EOF, false},
		{"a reset in a caller's error type, no call", released(syscall.ECONNRESET), syscall.ECONNRESET, false},
		{"a timeout wrapped with %w inside the call", inCall(wrapped(context.DeadlineExceeded)), context.DeadlineExceeded, true},
		{"the broker's answer wrapped with %w inside the call", inCall(wrapped(answer)), answer, true},
		{"the broker's answer in a caller's error type, no call", released(answer), answer, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if !strings.Contains(row.err.Error(), string(id)) {
				t.Fatalf("the fixture's error %q does not carry the id", row.err)
			}
			gotError, gotCause := Error(row.err, raw), Cause(row.err, raw)
			for what, got := range map[string]error{"Error": gotError, "Cause": gotCause} {
				if strings.Contains(got.Error(), string(id)) {
					t.Errorf("%s = %q, which holds the caller's id %q", what, got, id)
				}
				if !errors.Is(got, row.cause) {
					t.Errorf("errors.Is(%s = %q, the failure) = false; the failure must stay reachable", what, got)
				}
			}
			if !errors.Is(gotError, row.err) {
				t.Errorf("errors.Is(Error = %q, the caller's error) = false; Error must unwrap to what it was given", gotError)
			}
			wantError := row.cause.Error()
			if row.call {
				wantError = prefix + wantError
			}
			if gotError.Error() != wantError {
				t.Errorf("Error = %q, want %q", gotError, wantError)
			}
			if gotCause.Error() != row.cause.Error() {
				t.Errorf("Cause = %q, want %q", gotCause, row.cause.Error())
			}
		})
	}
}

type vouched struct {
	grant grantID
	err   error
}

func (v *vouched) Error() string { return "grant " + string(v.grant) + ": " + v.PrintableText() }
func (v *vouched) PrintableText() string {
	var re *oauth2.RetrieveError
	if errors.As(v.err, &re) && re.ErrorDescription != "the grant has ended" {
		return "the stand-in broker refused the grant: " + re.ErrorDescription
	}
	return "the stand-in broker refused the grant"
}
func (v *vouched) Unwrap() error { return v.err }

func TestErrorPrintsAPrintablesTextOnlyDirectlyOverATrustedAnswer(t *testing.T) {
	const (
		raw      = "http://127.0.0.1:1"
		call     = raw + "/v1/oauth/token"
		id       = grantID("grant-2b8e41-demo-not-a-secret")
		text     = "the stand-in broker refused the grant"
		withheld = `oauth2: "invalid_grant" ` + descriptionNotPrinted
	)
	status := &http.Response{StatusCode: http.StatusBadRequest}
	trusted := &oauth2.RetrieveError{Response: status, ErrorCode: "invalid_grant", ErrorDescription: "the grant has ended"}
	forging := &oauth2.RetrieveError{Response: status, ErrorCode: "invalid_grant", ErrorDescription: "ended\nagent-secrets: FORGED from the broker"}
	escaping := &oauth2.RetrieveError{Response: status, ErrorCode: "invalid_grant", ErrorDescription: "ended\x1b[2Kagent-secrets: FORGED"}
	withURI := &oauth2.RetrieveError{Response: status, ErrorCode: "invalid_grant", ErrorURI: "https://docs.example.test/grants"}
	inCall := func(cause error) error { return &url.Error{Op: "Post", URL: call, Err: cause} }
	prefix := `Post "` + call + `": `
	for _, row := range []struct {
		name             string
		err              error
		wantError, cause string
	}{
		{"directly over a trusted answer", &vouched{id, trusted}, text, text},
		{"in a call", inCall(&vouched{id, trusted}), prefix + text, text},
		{"under a caller's %w in a call", inCall(fmt.Errorf("grant %s: %w", id, &vouched{id, trusted})), prefix + text, text},
		{"over an answer with an error_uri", &vouched{id, withURI}, brokerAnswered(t, http.StatusBadRequest), brokerAnswered(t, http.StatusBadRequest)},
		{"over a trusted answer under a wrapper of its own", &vouched{id, fmt.Errorf("grant %s: %w", id, trusted)}, trusted.Error(), trusted.Error()},
		{"with a line break from the answer", &vouched{id, forging}, withheld, withheld},
		{"with an escape sequence from the answer, in a call", inCall(&vouched{id, escaping}), prefix + withheld, withheld},
	} {
		t.Run(row.name, func(t *testing.T) {
			gotError, gotCause := Error(row.err, raw), Cause(row.err, raw)
			if gotError.Error() != row.wantError {
				t.Errorf("Error = %q, want %q", gotError, row.wantError)
			}
			if gotCause.Error() != row.cause {
				t.Errorf("Cause = %q, want %q", gotCause, row.cause)
			}
			for _, got := range []error{gotError, gotCause} {
				if strings.Contains(got.Error(), string(id)) {
					t.Errorf("%q holds the caller's id %q", got, id)
				}
				if strings.ContainsAny(got.Error(), "\n\x1b") {
					t.Errorf("%q holds a control character from the answer", got)
				}
				var reached *oauth2.RetrieveError
				if !errors.As(got, &reached) {
					t.Errorf("errors.As(%q) does not reach the answer", got)
				}
			}
		})
	}
}

func TestARedactedErrorRedactedAgainBesideACleanAddressPrintsNoTextTheFirstWithheld(t *testing.T) {
	const (
		dirty  = "http://demouser7q:demopass9z-not-a-secret@127.0.0.1:1"
		clean  = "http://127.0.0.1:1"
		echoed = "demopass9z-not-a-secret"
	)
	answer := &oauth2.RetrieveError{Response: &http.Response{StatusCode: http.StatusBadRequest},
		ErrorCode: "invalid_request", ErrorDescription: "echo of " + echoed}
	inCall := &url.Error{Op: "Post", URL: dirty + "/v1/oauth/token", Err: answer}
	firsts := map[string]error{
		"Error of the answer":                Error(answer, dirty),
		"Cause of the answer":                Cause(answer, dirty),
		"Error of the call":                  Error(inCall, dirty),
		"Cause of the call":                  Cause(inCall, dirty),
		"Error of the answer under a caller": fmt.Errorf("step: %w", Error(answer, dirty)),
		"Cause of the call under a caller":   fmt.Errorf("step: %w", Cause(inCall, dirty)),
		"Error of the answer, in a new call": &url.Error{Op: "Post", URL: clean + "/v1/oauth/token", Err: Error(answer, dirty)},
		"Cause of the answer, in a new call": &url.Error{Op: "Post", URL: clean + "/v1/oauth/token", Err: Cause(answer, dirty)},
	}
	for name, first := range firsts {
		t.Run(name, func(t *testing.T) {
			var reached *oauth2.RetrieveError
			if strings.Contains(first.Error(), echoed) || !errors.As(first, &reached) || reached != answer {
				t.Fatalf("the first redaction is %q; want the class, with the answer under it", first)
			}
			for what, got := range map[string]error{"Error": Error(first, clean), "Cause": Cause(first, clean)} {
				if strings.Contains(got.Error(), echoed) {
					t.Errorf("%s beside a clean address = %q, which holds the credential the first redaction withheld", what, got)
				}
				if !strings.HasSuffix(got.Error(), brokerAnswered(t, http.StatusBadRequest)) {
					t.Errorf("%s beside a clean address = %q, want it to end with the answer's class", what, got)
				}
				if !errors.Is(got, first) {
					t.Errorf("errors.Is(%s = %q, the first redaction) = false", what, got)
				}
			}
		})
	}
}

func TestOneLineQuotesOnlyTextWithAControlCharacter(t *testing.T) {
	for _, text := range []string{"", "the grant has ended", "naïve — café: ok", `already "quoted"`} {
		if got := OneLine(text); got != text {
			t.Errorf("OneLine(%q) = %q, want it as it came", text, got)
		}
	}
	for _, text := range []string{"a\nb", "a\r\nb", "a\rb", "a\x1b[2Kb", "a\tb", "a\x00b", "a\x7fb", "a\u0085b", "a\u009bb", "a\xffb"} {
		got := OneLine(text)
		if got != strconv.Quote(text) || hasControl(got) || OneLine(got) != got {
			t.Errorf("OneLine(%q) = %q, want %q, which holds no control character and stays as it is", text, got, strconv.Quote(text))
		}
	}
}
