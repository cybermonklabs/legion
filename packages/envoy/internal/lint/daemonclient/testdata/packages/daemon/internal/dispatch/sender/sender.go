package sender

import (
	"context"
	"net/http"
)

func Raise(ctx context.Context, client *http.Client, project string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, "/api/v2/projects/"+project+"/legion/fence", nil)
	if err != nil {
		return err
	}
	_, err = client.Do(request)
	return err
}
