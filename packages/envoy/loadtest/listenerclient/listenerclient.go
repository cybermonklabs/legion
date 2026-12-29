package listenerclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

type Client struct {
	URL   string
	Token string
	HTTP  *http.Client
}

type Refusal struct {
	URL    string
	Status int
	Body   []byte
}

func (r *Refusal) Error() string {
	return fmt.Sprintf("%s: %d %s", r.URL, r.Status, truncate(r.Body))
}

func (c *Client) Subscribe(ctx context.Context, registration listenerwire.SubscribeRequest) (*listenerwire.SubscribeResponse, error) {
	body, err := c.post(ctx, "/v1/interests/subscribe", registration)
	if err != nil {
		return nil, err
	}
	var answer listenerwire.SubscribeResponse
	if json.Unmarshal(body, &answer) != nil {
		return nil, nil
	}
	return &answer, nil
}

func (c *Client) Publish(ctx context.Context, message listenerwire.PublishRequest) error {
	_, err := c.post(ctx, "/v1/messages/publish", message)
	return err
}

func (c *Client) Unsubscribe(ctx context.Context, release listenerwire.UnsubscribeRequest) ([]string, error) {
	body, err := c.post(ctx, "/v1/interests/unsubscribe", release)
	if err != nil {
		return nil, err
	}
	var answer listenerwire.UnsubscribeResponse
	if json.Unmarshal(body, &answer) != nil {
		return nil, fmt.Errorf("unreadable answer: %s", truncate(body))
	}
	return answer.Removed, nil
}

const SessionsRoute = "/v1/sessions"

func (c *Client) EndSession(ctx context.Context, id string) error {
	path := c.URL + SessionsRoute + "/" + url.PathEscape(id)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, path, nil)
	if err != nil {
		return err
	}
	c.authorize(req)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return &Refusal{URL: path, Status: resp.StatusCode, Body: body}
	}
	return nil
}

func (c *Client) Sessions(ctx context.Context) (int, []byte, error) {
	response, err := c.get(ctx, SessionsRoute)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	return response.StatusCode, body, err
}

func (c *Client) SessionList(ctx context.Context) ([]listenerwire.SessionInfo, error) {
	var rows []listenerwire.SessionInfo
	if err := c.readList(ctx, SessionsRoute+"?include=unresponsive", &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

func (c *Client) InterestList(ctx context.Context) ([]listenerwire.InterestRow, error) {
	var rows []listenerwire.InterestRow
	if err := c.readList(ctx, "/v1/interests/", &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

func (c *Client) readList(ctx context.Context, path string, rows any) error {
	const bound = 16 << 20
	response, err := c.get(ctx, path)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: HTTP %d", path, response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, bound))
	if err != nil {
		return fmt.Errorf("read GET %s response: %w", path, err)
	}
	if len(body) == bound {
		return fmt.Errorf("GET %s response reached the 16 MiB limit", path)
	}
	if !bytes.HasPrefix(bytes.TrimSpace(body), []byte("[")) {
		return fmt.Errorf("decode GET %s response: expected a JSON array", path)
	}
	if err := json.Unmarshal(body, rows); err != nil {
		return fmt.Errorf("decode GET %s response: %w", path, err)
	}
	return nil
}

func (c *Client) get(ctx context.Context, path string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL+path, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	c.authorize(request)
	return c.HTTP.Do(request)
}

func (c *Client) post(ctx context.Context, path string, body any) ([]byte, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL+path, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	c.authorize(request)
	response, err := c.HTTP.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	answer, _ := io.ReadAll(response.Body)
	if response.StatusCode/100 != 2 {
		return answer, &Refusal{URL: c.URL + path, Status: response.StatusCode, Body: answer}
	}
	return answer, nil
}

func (c *Client) authorize(request *http.Request) {
	if c.Token != "" {
		request.Header.Set("Authorization", "Bearer "+c.Token)
	}
}

func truncate(b []byte) string {
	if len(b) > 300 {
		return string(b[:300]) + "…"
	}
	return string(b)
}
