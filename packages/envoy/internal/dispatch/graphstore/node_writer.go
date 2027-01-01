package graphstore

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

// SameWriter reports whether writer is the writer that wrote written, the rule SameWriterSQL states
// in SQL: the one person and the one session or token their credential acted through, as a node's
// own writer is told apart from everyone else when it may delete or restore what it wrote, or the
// one person with nothing acting for them on either side. A session, a token or a run that acts
// for a person is not that person. A node removed by its writer is withdrawn; removed by anyone
// else, a person at the browser removing what an agent wrote with that person's token included, it
// is rejected.
func SameWriter(written, writer model.Actor) bool {
	return sameWriter(written, writer)
}
