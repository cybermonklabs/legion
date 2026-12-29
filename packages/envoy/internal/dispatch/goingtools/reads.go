package goingtools

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/toolspec"
)

const (
	Search          = "/api/v2/search-results"
	Issue           = "/api/v2/issues/{key}"
	IssueResolve    = "/api/v1/issues/resolve"
	IssueDocument   = "/api/v1/issues/{key}/artifacts/{slug}"
	ProjectDocument = "/api/v1/projects/{key}/artifacts/{slug}"
	Document        = "/api/v2/artifacts/{id}"
	DocumentVersion = "/api/v2/artifacts/{id}/versions/{number}"
	People          = "/api/v1/people"
)

var readRoutes = map[string][]Route{
	"dispatch_search": {{Method: http.MethodGet, Pattern: Search}},
	"dispatch_read": {
		{Method: http.MethodGet, Pattern: Issue, Path: map[string]string{"key": "issue"}},
		{Method: http.MethodGet, Pattern: IssueResolve},
	},
	"dispatch_doc_read": {
		{Method: http.MethodGet, Pattern: IssueResolve},
		{Method: http.MethodGet, Pattern: IssueDocument, Path: map[string]string{"key": "issue", "slug": "artifact"}},
		{Method: http.MethodGet, Pattern: ProjectDocument, Path: map[string]string{"key": "project", "slug": "artifact"}},
		{Method: http.MethodGet, Pattern: Document, Path: map[string]string{"id": "artifact"}},
		{Method: http.MethodGet, Pattern: DocumentVersion, Path: map[string]string{"id": "artifact", "number": "version"}},
	},
}

// Reads lists the installed read bindings in the generated specification's tool order.
// The people directory supports planning but is not a Dispatch tool.
func Reads() []Tool {
	reads := make([]Tool, 0, len(readRoutes))
	for _, spec := range toolspec.DispatchTools {
		if rows, found := readRoutes[spec.Name]; found {
			reads = append(reads, Tool{Spec: spec, Routes: rows})
		}
	}
	return reads
}
