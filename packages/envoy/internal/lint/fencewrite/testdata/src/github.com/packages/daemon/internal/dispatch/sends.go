package dispatch

import (
	"context"
	"net/http"
	"strings"
)

type retry struct {
	client *http.Client
}

func (r *retry) call(ctx context.Context, method, path string) error {
	request, err := http.NewRequestWithContext(ctx, method, path, nil)
	if err != nil {
		return err
	}
	_, err = r.client.Do(request)
	return err
}

func (c *HTTPClient) TokenThroughAValue(ctx context.Context) error {
	send := c.requestKeyed
	return send(ctx, http.MethodPost, "/api/v1/tokens", "token", nil, nil)
}

func (c *HTTPClient) post(ctx context.Context, client *http.Client, path string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, path, nil)
	if err != nil {
		return err
	}
	_, err = client.Do(request)
	return err
}

func (c *HTTPClient) TokenThroughItsOwnSend(ctx context.Context, client *http.Client) error {
	return c.post(ctx, client, "/api/v1/tokens")
}

func (c *HTTPClient) TokenByPost(ctx context.Context, client *http.Client) error {
	_, err := client.Post("/api/v1/tokens", "application/json", strings.NewReader("{}"))
	return err
}

type bearer struct {
	base http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	return b.base.RoundTrip(r.Clone(r.Context()))
}

type poster struct {
	base http.RoundTripper
}

func (p poster) RoundTrip(r *http.Request) (*http.Response, error) {
	return p.base.RoundTrip(&http.Request{Method: http.MethodPost, URL: r.URL, Header: r.Header})
}

func (c *HTTPClient) TokenThroughAStoredPost(client *http.Client) error {
	post := client.Post
	_, err := post("/api/v1/tokens", "application/json", strings.NewReader("{}"))
	return err
}

func TokenThroughAStoredFunction() error {
	post := http.Post
	_, err := post("/api/v1/tokens", "application/json", strings.NewReader("{}"))
	return err
}
