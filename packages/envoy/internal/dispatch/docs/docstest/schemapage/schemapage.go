// Package schemapage holds what a page of this build presents when it opens a document socket,
// for the dialers of Dispatch's tests and load drivers in more than one package. It is apart from
// docstest because docstest imports no pmdoc: pmdoc's own tests import docstest, and Go refuses
// that import cycle in a test.
package schemapage

import (
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Query is the query a page of this build presents on its document socket: schema_version, the
// schema version this build reads, and schema_creatable, the highest since among the elements it
// creates (pmdoc.SchemaVersion, pmdoc.SchemaCreatable), as the dashboard's page sends them
// (packages/dispatch/web/src/features/doc/connection.ts). A dialer that sends schema_version
// alone presents a page from before the manifest, which a process of this build admits read-only
// (docs' schemaPage). The page's token is the version alone.
func Query() string {
	return "schema_version=" + strconv.Itoa(pmdoc.SchemaVersion()) + "&schema_creatable=" + strconv.Itoa(pmdoc.SchemaCreatable())
}
