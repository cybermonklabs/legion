package githubapp

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lonecr"
)

// A view is the text a named caller's diagnostics show for a request's failure (delivery's
// reconciliation: its last_error, its read's cause and its log lines). The error a view shows
// keeps its type, its unwrapping and its own text, so every other reader of the same error, and
// every caller that names no view, reads the failure as the client made it.

// answer is an answer GitHub gave that a view words: a *StatusError, a *RateLimitError, or an
// answer the client noted as a failure.
type answer interface {
	error
	preparedText() string
	answeredStatus() int
}

// PreparedError is err shown with the text of the answer GitHub gave in it, the last part of err's
// text, as ShownBody shows GitHub's text and with each lone carriage return in that shown text,
// one the cut splits from its line feed included, a line feed. It is err itself where err holds
// no answer, the answer's text does not end err's, or the view changes nothing.
func PreparedError(err error) error {
	var answered answer
	if !errors.As(err, &answered) {
		return err
	}
	whole, own, prepared := err.Error(), answered.Error(), answered.preparedText()
	if prepared == own || !strings.HasSuffix(whole, own) {
		return err
	}
	return &shownError{err: err, text: whole[:len(whole)-len(own)] + prepared}
}

// PathFailure is err, a failure of method's request whose path holds a lone carriage return,
// shown as method and lonecr.LoneCRPathWords with only the status GitHub answered or the limit its
// response passed: nothing of the request's URL, of a cause or of GitHub's text, any of which can
// spell the path.
func PathFailure(method string, err error) error {
	text := method + " " + lonecr.LoneCRPathWords
	var large *ResponseTooLargeError
	var answered answer
	switch {
	case errors.As(err, &large):
		text += fmt.Sprintf(": over the %d-byte response limit", large.Limit)
	case errors.As(err, &answered) && answered.answeredStatus() != 0:
		text += ": status " + strconv.Itoa(answered.answeredStatus())
	}
	return &shownError{err: err, text: text}
}

// preparedWithBody is withBody with body shown for a view (PreparedError).
func preparedWithBody[Body string | []byte](head string, body Body) string {
	if len(body) == 0 {
		return head
	}
	return head + ": " + lonecr.LoneCRLineFeeds(ShownBody(body))
}

func (e *StatusError) preparedText() string {
	if e.Status/100 == 2 {
		return e.Error()
	}
	return preparedWithBody("status "+strconv.Itoa(e.Status), e.Body)
}

func (e *StatusError) answeredStatus() int { return e.Status }

func (e *RateLimitError) preparedText() string {
	switch {
	case e.Held:
		return e.Error()
	case e.Status/100 == 2:
		return preparedWithBody(limitAnswered(e.Status, e.Wait), e.wording)
	}
	return preparedWithBody(limitAnswered(e.Status, e.Wait), e.Body)
}

func (e *RateLimitError) answeredStatus() int { return e.Status }

func (f *failedAnswer[Detail]) preparedText() string {
	head := f.method + " " + ShownBody(f.target) + ": "
	if f.limit != nil {
		return head + f.limit.preparedText()
	}
	if f.status/100 == 2 {
		return head + StatusText(f.status, f.detail)
	}
	return head + preparedWithBody("status "+strconv.Itoa(f.status), f.detail)
}

func (f *failedAnswer[Detail]) answeredStatus() int {
	if f.limit != nil {
		return f.limit.Status
	}
	return f.status
}
