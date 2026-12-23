package dispatch

import (
	"context"
	"net/http"
)

func (c *HTTPClient) raiseInATest(ctx context.Context) error {
	return c.request(ctx, http.MethodPut, "/api/v2/projects/P/legion/fence", nil, nil)
}
