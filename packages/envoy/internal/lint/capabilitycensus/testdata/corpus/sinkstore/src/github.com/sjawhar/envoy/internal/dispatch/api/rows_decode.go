package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

// errUploadTooLarge is the mapped sentinel of a body past its bound: writeHandlerError answers
// it 413.
var errUploadTooLarge = errors.New("the body is past its bound")

// boundedBody reads a request body and answers errUploadTooLarge past its bound.
type boundedBody struct {
	body io.Reader
	left int
}

func (b *boundedBody) Read(p []byte) (int, error) {
	if b.left <= 0 {
		return 0, errUploadTooLarge
	}
	if len(p) > b.left {
		p = p[:b.left]
	}
	n, err := b.body.Read(p)
	b.left -= n
	return n, err
}

// A JSON decode over the bounded body, whose error can be errUploadTooLarge, handed to the writer
// with no stop.
// corpus: sink/decode-over-bounded-body
func (s *server) handleDecode(w http.ResponseWriter, r *http.Request) {
	var value map[string]any
	if err := json.NewDecoder(&boundedBody{body: r.Body, left: 1 << 20}).Decode(&value); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeDecode(input string) (*ruleAtCall, error) { return nil, nil }
