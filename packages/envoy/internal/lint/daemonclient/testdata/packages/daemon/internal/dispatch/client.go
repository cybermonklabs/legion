// Package dispatch stands in for the Legion daemon's Dispatch client, which daemonclient.Read parses
// and nothing builds.
package dispatch

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

type HTTPClient struct{}

func (c *HTTPClient) request(ctx context.Context, method, path string, body, into any) error {
	return c.requestKeyed(ctx, method, path, "", body, into)
}

func (c *HTTPClient) requestKeyed(ctx context.Context, method, path, key string, body, into any) error {
	return nil
}

func (c *HTTPClient) Comment(ctx context.Context, key string) error {
	return c.request(ctx, http.MethodPost, "/api/v1/comments", nil, nil)
}

func (c *HTTPClient) Comments(ctx context.Context) error {
	return c.request(ctx, http.MethodGet, "/api/v1/comments", nil, nil)
}

func (c *HTTPClient) Raise(ctx context.Context, project string) error {
	return c.requestKeyed(ctx, http.MethodPut, "/api/v2/projects/"+url.PathEscape(project)+"/legion/fence", "raise", nil, nil)
}

func (c *HTTPClient) Token(ctx context.Context) error {
	path := "/api/v1/tokens"
	return c.request(ctx, http.MethodPost, path, nil, nil)
}

func (c *HTTPClient) requestThrough(ctx context.Context, client *http.Client, method, path, key string, body, into any) error {
	return nil
}

func (c *HTTPClient) callThrough(ctx context.Context, client *http.Client, method, path, key string, body any, decoded bool) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, method, path, nil)
	if err != nil {
		return nil, err
	}
	_, err = client.Do(request)
	return nil, err
}

func (c *HTTPClient) RaiseThroughAClient(ctx context.Context, client *http.Client, project string) error {
	return c.requestThrough(ctx, client, http.MethodPut, "/api/v2/projects/"+url.PathEscape(project)+"/legion/fence", "raise", nil, nil)
}

func (c *HTTPClient) TokenThroughAClient(ctx context.Context, client *http.Client) error {
	_, err := c.callThrough(ctx, client, http.MethodPost, "/api/v1/tokens", "", nil, false)
	return err
}

func (c *HTTPClient) CommentsThroughAClient(ctx context.Context, client *http.Client) error {
	return c.requestThrough(ctx, client, http.MethodGet, "/api/v1/comments", "", nil, nil)
}

func (c *HTTPClient) call(ctx context.Context, method, path string, body any) ([]byte, error) {
	return c.callKeyed(ctx, method, path, "", body, false)
}

func (c *HTTPClient) callKeyed(ctx context.Context, method, path, key string, body any, decoded bool) ([]byte, error) {
	return nil, nil
}

func (c *HTTPClient) RaiseByCall(ctx context.Context, project string) error {
	_, err := c.call(ctx, http.MethodPut, "/api/v2/projects/"+url.PathEscape(project)+"/legion/fence", nil)
	return err
}

func (c *HTTPClient) TokenByCallKeyed(ctx context.Context) error {
	_, err := c.callKeyed(ctx, http.MethodPost, "/api/v1/tokens", "token", nil, false)
	return err
}

func (c *HTTPClient) RaiseByFormat(ctx context.Context, project string) error {
	path := fmt.Sprintf("/api/v2/projects/%s/legion/fence", url.PathEscape(project))
	return c.request(ctx, http.MethodPut, path, nil, nil)
}

func (c *HTTPClient) TokenByAnIndexedVerb(ctx context.Context, name string) error {
	return c.request(ctx, http.MethodPost, fmt.Sprintf("/api/v1/tokens?for=%s&copy=%[1]s", name), nil, nil)
}
