package githubapp

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// ReadOnceWithin is ReadWithin that follows no redirect: a redirect comes back as GitHub sent
// it, its status and its Location header, for a caller that judges where it leads before it reads
// there.
func (c *Client) ReadOnceWithin(ctx context.Context, token, path string, limit int64) ([]byte, int, http.Header, error) {
	if c == nil {
		return nil, 0, nil, ErrNoAppKey
	}
	call, err := c.newRESTRequest(ctx, http.MethodGet, c.base+path, token, restOptions{
		scope: c.TokenScope(token), limit: limit, raw: true, oneTrip: true,
	}, nil)
	if err != nil {
		return nil, 0, nil, err
	}
	defer call.close()
	response, err := c.http.Transport.RoundTrip(call.request)
	var data []byte
	if response != nil {
		defer func() { _ = response.Body.Close() }()
		if call.answer == nil {
			data, err = io.ReadAll(response.Body)
		}
	}
	return call.result(response, data, err)
}

// APIPath is the path and query under the client's API base that location names, resolved
// against the address of the API path from; false where location leaves the API's origin or its
// base path.
func (c *Client) APIPath(from, location string) (string, bool) {
	if c == nil {
		return "", false
	}
	start, err := url.Parse(c.base + from)
	if err != nil {
		return "", false
	}
	named, err := url.Parse(location)
	if err != nil {
		return "", false
	}
	target := start.ResolveReference(named)
	if !c.isAPIOrigin(target) || target.User != nil {
		return "", false
	}
	base := strings.TrimSuffix(c.apiOrigin.EscapedPath(), "/")
	path := target.EscapedPath()
	if !strings.HasPrefix(path, base+"/") {
		return "", false
	}
	path = strings.TrimPrefix(path, base)
	if target.RawQuery != "" {
		path += "?" + target.RawQuery
	}
	return path, true
}
