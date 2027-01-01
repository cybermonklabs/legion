// Package schemapage holds what a page of this build presents when it opens a document socket,
// for the dialers of Dispatch's tests and load drivers in more than one package. It is apart from
// docstest because the load drivers are commands, and docstest imports testing.
package schemapage

import (
	"strconv"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

// Query is the query a page of this build presents on its document socket: schema_version, the
// schema version this build reads (pmdoc.SchemaVersion), and schema_creatable, the highest since
// among the elements it creates as pmdoc.SchemaCreatable counts it. The editor's transport sends
// both (packages/proof-editor/src/transport.ts). A dialer that sends schema_version alone presents a
// page from before the manifest, which a process of this build admits read-only (docs'
// schemaPage). The page's token is the version alone.
func Query() string {
	return QueryCreating(pmdoc.SchemaCreatable())
}

// QueryTyping is Query from a page that only types text into a document. It creates nothing past the
// first schema version, so a process of an earlier build admits it writable, and so does one of
// this build beside a live process of an earlier one. A load driver presents it, because it
// measures the build that it is pointed at, which can be older than its own.
func QueryTyping() string {
	return QueryCreating(1)
}

// QueryCreating is Query from a page that creates no element past creatable. A process admits a
// page writable only where every live process reads what the page creates (docs' schemaFleet), so
// a test's page beside a live process of an earlier build presents what that build reads.
func QueryCreating(creatable int) string {
	return "schema_version=" + strconv.Itoa(pmdoc.SchemaVersion()) + "&schema_creatable=" + strconv.Itoa(creatable)
}
