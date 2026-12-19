package docs

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// marginPath is how a margin write came by the rendering it records: reused from the
// transaction's previous operation, or read and rendered from its fork.
type marginPath string

const (
	reusedRendering marginPath = "reused the rendering its transaction kept"
	readRendering   marginPath = "read and rendered the document"
)

// comparableVersion is result without the clock its row took from the database, and without the
// facts its block index stated: those are addressed by the document's own ref_key and dated its
// own version's time, so two documents never state them alike, and they are no part of what the
// two flows must agree on.
func comparableVersion(result VersionResult) VersionResult {
	result.Version.CreatedAt = time.Time{}
	result.Blocks = graphstore.Uncaused{}
	return result
}
