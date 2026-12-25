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
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const requestTimeout = 6 * time.Minute

const errorBodyLimit = 2 << 10

var diagnosticQuerySequence atomic.Uint64

// DiagnosticFirstClient lets snapshots reach ClickHouse before store setup returns.
var DiagnosticFirstClient atomic.Pointer[Client]

func diagnosticSQLPreview(statement string) string {
	if len(statement) > 256 {
		statement = statement[:256]
	}
	var preview strings.Builder
	preview.Grow(len(statement))
	quoted, space := false, false
	for i := 0; i < len(statement); i++ {
		char := statement[i]
		if quoted {
			switch char {
			case '\\':
				i++
			case '\'':
				if i+1 < len(statement) && statement[i+1] == '\'' {
					i++
				} else {
					quoted = false
				}
			}
			continue
		}
		if char == '\'' {
			preview.WriteByte('?')
			quoted, space = true, false
		} else if char <= ' ' {
			if !space && preview.Len() != 0 {
				preview.WriteByte(' ')
			}
			space = true
		} else {
			preview.WriteByte(char)
			space = false
		}
	}
	return preview.String()
}

func diagnosticQueryPhase(statement string) string {
	statement = strings.TrimSpace(statement)
	for strings.HasPrefix(statement, "--") {
		_, statement, _ = strings.Cut(statement, "\n")
		statement = strings.TrimSpace(statement)
	}
	switch {
	case strings.HasPrefix(statement, "TRUNCATE "), strings.HasPrefix(statement, "DROP DATABASE "),
		strings.HasPrefix(statement, "DROP USER "), strings.HasPrefix(statement, "DROP ROLE "):
		return "reset/truncate"
	case strings.HasPrefix(statement, "SYSTEM REFRESH "), strings.HasPrefix(statement, "SYSTEM WAIT "):
		return "refresh"
	case strings.HasPrefix(statement, "INSERT "):
		return "feed/refill"
	default:
		return "statement"
	}
}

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
	params := url.Values{"wait_end_of_query": {"1"}, "output_format_json_quote_64bit_integers": {"0"}}
	diagnostic := !strings.HasPrefix(statement, "/* telemetry diagnostics */")
	var queryID, responseQueryID, outcome string
	var started time.Time
	var readElapsed time.Duration
	var status, responseBytes int
	if diagnostic {
		DiagnosticFirstClient.CompareAndSwap(nil, c)
		queryID = fmt.Sprintf("diag-%d-%06d", os.Getpid(), diagnosticQuerySequence.Add(1))
		params.Set("query_id", queryID)
		started = time.Now()
		outcome = "request_error"
		fmt.Fprintf(os.Stderr, "DIAG_QUERY_START id=%s at=%s phase=%s sql=%q\n",
			queryID, started.UTC().Format(time.RFC3339Nano), diagnosticQueryPhase(statement), diagnosticSQLPreview(statement))
		defer func() {
			ended := time.Now()
			fmt.Fprintf(os.Stderr, "DIAG_QUERY_END id=%s response_id=%q at=%s elapsed=%s read_all=%s status=%d bytes=%d outcome=%s\n",
				queryID, responseQueryID, ended.UTC().Format(time.RFC3339Nano), ended.Sub(started), readElapsed, status, responseBytes, outcome)
		}()
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url+"?"+params.Encode(), strings.NewReader(statement))
	if err != nil {
		return "", err
	}
	request.Header.Set("X-ClickHouse-User", c.login.User)
	if c.login.Password != "" {
		request.Header.Set("X-ClickHouse-Key", c.login.Password)
	}
	outcome = "send_error"
	response, err := c.http.Do(request)
	if err != nil {
		return "", fmt.Errorf("send a statement to clickhouse: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	status = response.StatusCode
	responseQueryID = response.Header.Get("X-ClickHouse-Query-Id")
	outcome = "read_error"
	readStarted := time.Now()
	answer, err := io.ReadAll(response.Body)
	readElapsed = time.Since(readStarted)
	responseBytes = len(answer)
	if err != nil {
		return "", fmt.Errorf("read clickhouse's answer: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		outcome = "clickhouse_error"
		code, _ := strconv.Atoi(response.Header.Get("X-ClickHouse-Exception-Code"))
		detail := strings.TrimSpace(string(answer))
		if len(detail) > errorBodyLimit {
			detail = detail[:errorBodyLimit]
		}
		return "", &Error{Status: response.StatusCode, Code: code, Detail: detail}
	}
	outcome = "ok"
	return string(answer), nil
}

func IsCode(err error, code int) bool {
	var refused *Error
	return errors.As(err, &refused) && refused.Code == code
}
