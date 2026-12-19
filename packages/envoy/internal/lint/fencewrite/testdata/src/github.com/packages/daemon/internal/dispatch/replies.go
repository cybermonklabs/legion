package dispatch

import (
	"context"
	"net/http"
)

func (c *HTTPClient) Session(ctx context.Context) error {
	local := c
	return local.request(ctx, http.MethodPost, "/api/v1/tokens", nil, nil)
}
