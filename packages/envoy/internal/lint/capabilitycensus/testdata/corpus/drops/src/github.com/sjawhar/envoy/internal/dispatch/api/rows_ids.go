package api

import (
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The error flows that a plant of the real tree took, each by its id, and the error-flow forms the
// signature rows do not show.

// corpus: drops/ow07-channel-roundtrip
func settleThroughChannel(text string) (int, error) {
	count, err := parseCount(text)
	if err != nil {
		carried := make(chan error, 1)
		carried <- err
		return 0, <-carried
	}
	return count, nil
}

// searchPage is one page of a search's hits.
type searchPage struct{ hits []string }

// corpus: drops/nc21-tuple-result
func scanPage(text string) (searchPage, error) {
	if len(text) > 1<<20 {
		return searchPage{}, errorf(apicode.RequestTooLarge, "the page is past its bound")
	}
	return searchPage{hits: []string{text}}, nil
}

// corpus: drops/func-param-callback
func settleThroughCallback(text string, done func(error)) int {
	count, err := parseCount(text)
	if err != nil {
		done(err)
	}
	return count
}

// corpus: drops/admitted-log-then-drop-beneath
func settleLoggedBeneath(text string) int {
	count, err := parseCount(text)
	logDropped(err)
	return count
}

// logDropped logs an error the stop above it drops, and hands nothing on.
func logDropped(err error) {
	if err != nil {
		slog.Warn("count the blocks", "error", err)
	}
}
