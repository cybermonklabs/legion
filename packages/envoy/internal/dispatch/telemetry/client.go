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

// NewClient answers a client of the ClickHouse at base. It opens a new connection for each statement,
// because ClickHouse can stop reading a connection at rest without the client seeing it close.
func NewClient(base string, login Login) *Client {
	return newClient(base, login, newTransport())
}

func NewClientAt(base string, login Login, address string) *Client {
	transport := newTransport()
	transport.Proxy = nil
	dial := transport.DialContext
	transport.DialContext = func(ctx context.Context, network, hostPort string) (net.Conn, error) {
		_, port, err := net.SplitHostPort(hostPort)
		if err != nil {
			return nil, err
		}
		return dial(ctx, network, net.JoinHostPort(address, port))
	}
	return newClient(base, login, transport)
}

func newTransport() *http.Transport {
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	return &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         dialer.DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		DisableKeepAlives:   true,
	}
}

func newClient(base string, login Login, transport *http.Transport) *Client {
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
	return c.send(ctx, statement, nil)
}

// QueryWith runs statement, whose every value is a ClickHouse placeholder ({name:Type}), with the
// value of each placeholder sent as the HTTP query parameter param_<name>, in the text form of the
// placeholder's type: no value enters the statement's text.
func (c *Client) QueryWith(ctx context.Context, statement string, params map[string]string) (string, error) {
	return c.send(ctx, statement, params)
}

func (c *Client) send(ctx context.Context, statement string, values map[string]string) (string, error) {
	body, err := c.queryBody(ctx, statement, values)
	if err != nil {
		return "", err
	}
	defer func() { _ = body.Close() }()
	answer, err := io.ReadAll(body)
	if err != nil {
		return "", fmt.Errorf("read clickhouse's answer: %w", err)
	}
	return string(answer), nil
}

// queryBody returns the successful response body. The caller closes it.
func (c *Client) queryBody(ctx context.Context, statement string, values map[string]string) (io.ReadCloser, error) {
	params := url.Values{"wait_end_of_query": {"1"}, "output_format_json_quote_64bit_integers": {"0"}}
	for name, value := range values {
		params.Set("param_"+name, value)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url+"?"+params.Encode(), strings.NewReader(statement))
	if err != nil {
		return nil, err
	}
	request.Header.Set("X-ClickHouse-User", c.login.User)
	if c.login.Password != "" {
		request.Header.Set("X-ClickHouse-Key", c.login.Password)
	}
	response, err := c.http.Do(request)
	if err != nil {
		return nil, fmt.Errorf("send a statement to clickhouse: %w", err)
	}
	if response.StatusCode == http.StatusOK {
		return response.Body, nil
	}
	defer func() { _ = response.Body.Close() }()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, fmt.Errorf("read clickhouse's answer: %w", err)
	}
	code, _ := strconv.Atoi(response.Header.Get("X-ClickHouse-Exception-Code"))
	detail := strings.TrimSpace(string(answer))
	if len(detail) > errorBodyLimit {
		detail = detail[:errorBodyLimit]
	}
	return nil, &Error{Status: response.StatusCode, Code: code, Detail: detail}
}

func IsCode(err error, code int) bool {
	var refused *Error
	return errors.As(err, &refused) && refused.Code == code
}
