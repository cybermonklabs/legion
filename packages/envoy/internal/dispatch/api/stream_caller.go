package api

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/draftstream"
)

// streamCallerStands is whether an event stream may go on for the caller that opened it. The stream
// asks at each pass, after its read and before it sends, so nothing that a read outlasting the
// credential brought is sent. The answer comes from memory between the reads that sockets' checks
// make too, so a stream asks at its own pace. One that ends sends no end of its run, and the client
// that opens it again is judged as any request is.
func (s *server) streamCallerStands(r *http.Request) error {
	return s.callerStillResolves(withoutResolvedCaller(r))
}

// whileCallerStands is read for the draft stream that r opened: it fails, which ends the stream
// (draftstream.Serve), where the caller no longer stands once read has answered.
func (s *server) whileCallerStands(r *http.Request, read draftstream.Source) draftstream.Source {
	return func(ctx context.Context) (json.RawMessage, bool, error) {
		draft, done, err := read(ctx)
		if err == nil {
			err = s.streamCallerStands(r)
		}
		return draft, done, err
	}
}
