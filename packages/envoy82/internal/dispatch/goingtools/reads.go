package goingtools

import "net/http"

const (
	Search           = "/api/v2/search-results"
	Issue            = "/api/v2/issues/{key}"
	Issues           = "/api/v2/issues"
	IssueDocuments   = "/api/v2/issues/{key}/artifacts"
	ProjectDocuments = "/api/v2/projects/{key}/artifacts"
	Document         = "/api/v2/artifacts/{id}"
	DocumentVersion  = "/api/v2/artifacts/{id}/versions/{number}"
	People           = "/api/v2/users"
)

var readRoutes = map[string][]Route{
	"dispatch_search": {{Method: http.MethodGet, Pattern: Search}},
	"dispatch_read": {
		{Method: http.MethodGet, Pattern: Issue, Path: map[string]string{"key": "issue"}},
		{Method: http.MethodGet, Pattern: Issues},
	},
	"dispatch_doc_read": {
		{Method: http.MethodGet, Pattern: Issues},
		{Method: http.MethodGet, Pattern: IssueDocuments, Path: map[string]string{"key": "issue"}},
		{Method: http.MethodGet, Pattern: ProjectDocuments, Path: map[string]string{"key": "project"}},
		{Method: http.MethodGet, Pattern: Document, Path: map[string]string{"id": "artifact"}},
		{Method: http.MethodGet, Pattern: DocumentVersion, Path: map[string]string{"id": "artifact", "number": "version"}},
	},
}
