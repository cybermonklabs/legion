// Package serverlog holds the handler that Dispatch's server and its subcommands log through.
package serverlog

import (
	"io"
	"log/slog"

	"github.com/sjawhar/envoy/internal/credentialform"
	"github.com/sjawhar/envoy/internal/dispatch/text/logform"
	"github.com/sjawhar/envoy/internal/logging"
)

// NewHandler is the handler of each of Dispatch's loggers but the access line's:
// logging.NewCloudHandler with every text of a line, its message included, in the form of
// logform.Text. Each credential in a text is masked before the text gets that form.
func NewHandler(w io.Writer) slog.Handler {
	return logging.NewCloudHandlerReplacing(w, logform.Options(func(s string) string {
		masked, _ := credentialform.Mask(s)
		return masked
	}).ReplaceAttr)
}
