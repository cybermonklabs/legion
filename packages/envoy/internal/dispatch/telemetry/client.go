package telemetry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// requestTimeout bounds one statement. A migration's DDL on a Replicated database waits for every
// replica to apply it, at most distributed_ddl_task_timeout (180 s by default) before ClickHouse
// answers, so a statement still unanswered past twice that is one to a server that stopped
// answering.
const requestTimeout = 6 * time.Minute

// errorBodyLimit is how much of a refused statement's answer an error carries: ClickHouse's
// exception text, which names the statement's fault in its first line, and no more than a log line
// can hold.
const errorBodyLimit = 2 << 10

// Login is a ClickHouse user and its password.
type Login struct {
	User     string
	Password string
}

// Client sends statements to ClickHouse's HTTP interface, one statement a request, as one login.
// It adds no driver: the interface takes a statement as the request body and answers its result,
// or a non-200 status with the exception's code in X-ClickHouse-Exception-Code.
type Client struct {
	url   string
	login Login
	http  *http.Client
}

// NewClient is a client of the server at base, an http(s) URL of its HTTP interface, as login.
func NewClient(base string, login Login) *Client {
	return &Client{url: strings.TrimRight(base, "/") + "/", login: login, http: &http.Client{Timeout: requestTimeout}}
}

// NewClientAt is NewClient whose every request goes to address, one IP address of base's host,
// rather than to whichever address a lookup of the host answers, so that every statement reaches
// the same server of a name that resolves to several. It dials no proxy, and TLS still checks
// base's host name.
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

// Error is a statement ClickHouse refused: the HTTP status, the exception code (0 where the answer
// names none) and the start of the answer.
type Error struct {
	Status int
	Code   int
	Detail string
}

func (e *Error) Error() string {
	return fmt.Sprintf("clickhouse answered %d (exception %d): %s", e.Status, e.Code, e.Detail)
}

// Exec runs statement and discards its answer.
func (c *Client) Exec(ctx context.Context, statement string) error {
	_, err := c.Query(ctx, statement)
	return err
}

// Query runs statement and answers its whole result. wait_end_of_query makes ClickHouse hold the
// answer until the statement ends, so a statement that fails part way answers a non-200 status
// rather than a 200 whose body ends in the exception.
func (c *Client) Query(ctx context.Context, statement string) (string, error) {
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

// IsCode reports whether err is a statement ClickHouse refused with exception code.
func IsCode(err error, code int) bool {
	var refused *Error
	return errors.As(err, &refused) && refused.Code == code
}
