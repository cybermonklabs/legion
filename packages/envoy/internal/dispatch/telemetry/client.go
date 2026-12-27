package telemetry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
)

const requestTimeout = 6 * time.Minute

const errorBodyLimit = 2 << 10

type Login struct {
	User     string
	Password string
}

type Client struct {
	url   string
	login Login
	http  *http.Client
}

func NewClient(base string, login Login) *Client {
	return &Client{url: strings.TrimRight(base, "/") + "/", login: login, http: &http.Client{Timeout: requestTimeout}}
}

func NewClientAt(base string, login Login, address string) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	transport.DialContext = func(ctx context.Context, network, hostPort string) (net.Conn, error) {
		_, port, err := net.SplitHostPort(hostPort)
		if err != nil {
			return nil, err
		}
		return dialer.DialContext(ctx, network, net.JoinHostPort(address, port))
	}
	return &Client{url: strings.TrimRight(base, "/") + "/", login: login, http: &http.Client{Timeout: requestTimeout, Transport: transport}}
}

type Error struct {
	Status int
	Code   int
	Detail string
}

func (e *Error) Error() string {
	return fmt.Sprintf("clickhouse answered %d (exception %d): %s", e.Status, e.Code, e.Detail)
}

func (c *Client) Exec(ctx context.Context, statement string) error {
	_, err := c.Query(ctx, statement)
	return err
}

func (c *Client) Query(ctx context.Context, statement string) (string, error) {
	defer ScratchPhase(scratchText(statement))()
	params := url.Values{"wait_end_of_query": {"1"}, "output_format_json_quote_64bit_integers": {"0"}}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url+"?"+params.Encode(), strings.NewReader(statement))
	if err != nil {
		return "", err
	}
	request.Header.Set("X-ClickHouse-User", c.login.User)
	if c.login.Password != "" {
		request.Header.Set("X-ClickHouse-Key", c.login.Password)
	}
	response, err := c.http.Do(request)
	if err != nil {
		return "", fmt.Errorf("send a statement to clickhouse: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return "", fmt.Errorf("read clickhouse's answer: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		code, _ := strconv.Atoi(response.Header.Get("X-ClickHouse-Exception-Code"))
		detail := strings.TrimSpace(string(answer))
		if len(detail) > errorBodyLimit {
			detail = detail[:errorBodyLimit]
		}
		return "", &Error{Status: response.StatusCode, Code: code, Detail: detail}
	}
	return string(answer), nil
}

// ScratchPhase prints how long the work between its call and its answer's call took, with the lines that asked for it.
func ScratchPhase(name string) func() {
	if os.Getenv("TEST_TMPDIR") == "" {
		return func() {}
	}
	began, caller := clock.Real().Now(), scratchCaller()
	return func() {
		_, _ = fmt.Fprintf(os.Stderr, "TIMING %s %d ms [%s] %s\n", began.UTC().Format("15:04:05.000"), clock.Real().Now().Sub(began).Milliseconds(), caller, name)
	}
}

func scratchText(statement string) string {
	text := strings.Join(strings.Fields(statement), " ")
	if strings.HasPrefix(text, "CREATE USER") {
		return "CREATE USER"
	}
	return text[:min(len(text), 150)]
}

func scratchCaller() string {
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])
	var lines []string
	for {
		frame, more := frames.Next()
		if strings.Contains(frame.File, "dispatch/telemetry/") && path.Base(frame.File) != "client.go" && len(lines) < 5 {
			lines = append(lines, path.Base(frame.File)+":"+strconv.Itoa(frame.Line))
		}
		if !more {
			return strings.Join(lines, " < ")
		}
	}
}

func IsCode(err error, code int) bool {
	var refused *Error
	return errors.As(err, &refused) && refused.Code == code
}
