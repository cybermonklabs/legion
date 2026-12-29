package apptest

import (
	"bytes"
	"cmp"
	"context"
	"io"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Call calls op as op.Call does, then holds the same answer to op's strict decode: a member that the
// output type lacks, which op.Call passes over for the sake of a shipped client, is an error here
// that names it.
func Call[I, O any](ctx context.Context, op routing.Operation[I, O], client *http.Client, base string, path []string, query, body any) (routing.Answer[O], error) {
	recorder := &answerRecorder{sender: cmp.Or(client.Transport, http.DefaultTransport)}
	recording := *client
	recording.Transport = recorder
	answer, err := op.Call(ctx, &recording, base, path, query, body)
	if err != nil {
		return answer, err
	}
	_, err = op.Decode(answer.Status, answer.Header, recorder.body.Bytes())
	return answer, err
}

// answerRecorder keeps the body of the last answer that its client read.
type answerRecorder struct {
	sender http.RoundTripper
	body   bytes.Buffer
}

func (recorder *answerRecorder) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := recorder.sender.RoundTrip(request)
	if err != nil {
		return nil, err
	}
	recorder.body.Reset()
	response.Body = struct {
		io.Reader
		io.Closer
	}{io.TeeReader(response.Body, &recorder.body), response.Body}
	return response, nil
}
