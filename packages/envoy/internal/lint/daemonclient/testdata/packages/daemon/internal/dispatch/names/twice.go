package names

import (
	"context"
	g "net/http"
	h "net/http"
)

func Twice(ctx context.Context, client *h.Client) error {
	request, err := g.NewRequestWithContext(ctx, h.MethodPost, "/api/v1/tokens", nil)
	if err != nil {
		return err
	}
	_, err = client.Do(request)
	return err
}
