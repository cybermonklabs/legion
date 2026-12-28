package listenerclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/listenerwire"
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
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, fmt.Errorf("unreadable subscription answer: %w", err)
	}
	return &answer, nil
}

func (c *Client) Publish(ctx context.Context, message listenerwire.PublishRequest) error {
	_, err := c.post(ctx, "/v1/messages/publish", message)
	return err
}

func (c *Client) Send(ctx context.Context, message listenerwire.SendRequest) error {
	_, err := c.post(ctx, "/v1/messages/send", message)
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

func (c *Client) SetRole(ctx context.Context, sessionID, role, clientInstanceID string) error {
	_, err := c.post(ctx, "/v1/roles/set", listenerwire.RoleSetRequest{SessionID: sessionID, Role: role, ClientInstanceID: clientInstanceID})
	return err
}

const SessionsRoute = "/v1/sessions"

func (c *Client) DeleteSession(ctx context.Context, sessionID, clientInstanceID string) (*listenerwire.DeleteSessionResponse, error) {
	path := SessionsRoute + "/" + url.PathEscape(sessionID) + "?" + url.Values{"client_instance_id": {clientInstanceID}}.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.URL+path, nil)
	if err != nil {
		return nil, err
	}
	body, err := c.do(request, path)
	if err != nil {
		return nil, err
	}
	var answer listenerwire.DeleteSessionResponse
	if json.Unmarshal(body, &answer) != nil {
		return nil, nil
	}
	return &answer, nil
}

func (c *Client) Sessions(ctx context.Context) (int, []byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL+SessionsRoute, nil)
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Accept", "application/json")
	c.authorize(request)
	response, err := c.HTTP.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	return response.StatusCode, body, err
}

func (c *Client) Metrics(ctx context.Context) ([]byte, error) {
	const path = "/metrics"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL+path, nil)
	if err != nil {
		return nil, err
	}
	c.authorize(request)
	response, err := c.HTTP.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, fmt.Errorf("%s: reading the %d answer: %w", c.URL+path, response.StatusCode, err)
	}
	if response.StatusCode/100 != 2 {
		return body, &Refusal{URL: c.URL + path, Status: response.StatusCode, Body: body}
	}
	return body, nil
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
	return c.do(request, path)
}

func (c *Client) do(request *http.Request, path string) ([]byte, error) {
	c.authorize(request)
	response, err := c.HTTP.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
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
