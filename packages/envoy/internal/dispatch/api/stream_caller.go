package api

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/draftstream"
)

func (s *server) whileCallerStands(r *http.Request, read draftstream.Source) draftstream.Source {
	return func(ctx context.Context) (json.RawMessage, bool, error) {
		draft, done, err := read(ctx)
		if err == nil {
			err = s.callerStillResolves(r)
		}
		return draft, done, err
	}
}
