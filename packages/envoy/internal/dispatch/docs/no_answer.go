package docs

import (
	"errors"
	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
)

// NoAnswer is err, which a read or a write of the document artifactID met, as the service answers it.
// Where the code that reads and writes Markdown gave no answer, that is ErrServiceUnavailable, and one
// line of the log says so without the text. Any other error it gives back as it is.
func NoAnswer(artifactID string, err error) error {
	if !errors.Is(err, doctext.ErrNoAnswer) || errors.Is(err, ErrServiceUnavailable) {
		return err
	}
	class := "none"
	switch {
	case errors.Is(err, doctext.ErrLimit):
		class = "limit"
	case errors.Is(err, doctext.ErrUnavailable):
		class = "unavailable"
	}
	slog.Warn("dispatch: a document's Markdown got no answer", "artifact", artifactID, "class", class)
	return fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
}
