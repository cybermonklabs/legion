package api

import (
	"net/http"
	"strings"
	"testing"
)

func zzHolds(pattern, part string) bool { return strings.Contains(pattern+"/", part+"/") }

func zzOldDocumentPathOf(route apiRoute) projectPath {
	switch {
	case route.IDs != nil && route.IDs.Kind == "artifact", zzHolds(route.Pattern, "/artifacts/{id}"):
		return projectPathArtifact
	case zzHolds(route.Pattern, "/issues/{key}/artifacts"):
		return projectPathIssue
	case zzHolds(route.Pattern, "/projects/{key}/artifacts"):
		return projectPathProject
	case zzHolds(route.Pattern, "/marks/{kind}/{id}"):
		return ProjectPathMarkedDocument
	}
	return projectPathNone
}

func zzOldMissing(route apiRoute, of projectPath) string {
	name := route.Method + " " + route.Pattern
	switch {
	case of == projectPathArtifact, of == ProjectPathMarkedDocument:
		return "id"
	case name == "POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert":
		return "premortem"
	case strings.Contains(route.Pattern, "{slug}"):
		if of == projectPathIssue {
			return "slug-issue"
		}
		return "slug-project"
	case name == "GET /api/v1/issues/{key}/artifacts":
		return "empty"
	case of == projectPathIssue:
		return "issue"
	}
	return "project"
}

func zzNewMissing(route apiRoute) string {
	switch {
	case route.DocumentPath == DocumentByID, route.DocumentPath == DocumentRoom, route.DocumentPath == DocumentMark:
		return "id"
	case route.DocumentPath == DocumentOfIssueNotHeld:
		return "premortem"
	case route.DocumentPath == DocumentOfIssueBySlug:
		return "slug-issue"
	case route.DocumentPath == DocumentOfProjectBySlug:
		return "slug-project"
	case route.DocumentPath == DocumentsOfIssueListed:
		return "empty"
	case route.DocumentPath == DocumentsOfIssue:
		return "issue"
	}
	return "project"
}

func zzOldDocumentOwnerOf(pattern string) documentOwnerKind {
	switch {
	case addresses(pattern, "/api/v1/issues/{key}/artifacts/{slug}"):
		return DocumentOwnerIssue
	case addresses(pattern, "/api/v1/projects/{key}/artifacts/{slug}"):
		return DocumentOwnerProject
	}
	return DocumentOwnerNone
}

func zzOldHooks(version apiVersion) map[string]bool {
	served := map[string]bool{}
	for _, route := range (&server{}).routes() {
		served[route.Method+" "+route.Pattern] = true
	}
	hooks := map[string]bool{}
	for _, route := range openAPIRoutes(version) {
		if name := route.Method + " " + route.Pattern; !served[name] {
			hooks[name] = true
		}
	}
	return hooks
}

func TestZZDeclaredFactsMatchThePatterns(t *testing.T) {
	documents, hooks, decls := 0, 0, 0
	for _, s := range []*server{{}, {deps: Deps{TestHooksEnabled: true}}} {
		for _, route := range s.routes() {
			name := route.Method + " " + route.Pattern
			if old, now := zzOldDocumentPathOf(route), documentPathOf(route); old != now {
				t.Errorf("%s: document path by pattern %d, declared %d", name, old, now)
			} else if old != projectPathNone {
				documents++
				oldByID := old == ProjectPathMarkedDocument || old == projectPathArtifact && route.IDs != nil && route.IDs.Kind == "artifact"
				if oldByID != readsDocumentByID(route) {
					t.Errorf("%s: read by id by pattern %v, declared %v", name, oldByID, readsDocumentByID(route))
				}
				if o, n := zzOldMissing(route, old), zzNewMissing(route); o != n {
					t.Errorf("%s: missing answer by pattern %s, declared %s", name, o, n)
				}
			}
			oldRecipients := route.Method != http.MethodGet && !route.storesNothing && !strings.Contains(route.Pattern, "/_test")
			if oldRecipients != reportsWriteRecipients(route) {
				t.Errorf("%s: recipients by pattern %v, declared %v", name, oldRecipients, reportsWriteRecipients(route))
			}
		}
	}
	for _, version := range []apiVersion{apiV1, apiV2} {
		old := zzOldHooks(version)
		for _, route := range openAPIRoutes(version) {
			name := route.Method + " " + route.Pattern
			if old[name] != route.TestHook {
				t.Errorf("%s: hook by table difference %v, declared %v", name, old[name], route.TestHook)
			}
			if route.TestHook {
				hooks++
			}
		}
	}
	for _, d := range packageRegistries().declarations() {
		decls++
		name := d.Method + " " + d.Pattern
		if old := projectPathOf(d.Pattern); old != d.ProjectOf || old != d.policy().ProjectOf {
			t.Errorf("%s: project path by pattern %d, declared %d", name, old, d.ProjectOf)
		}
		if old := zzOldDocumentOwnerOf(d.Pattern); old != d.DocumentOwner || old != d.policy().DocumentOwner {
			t.Errorf("%s: document owner by pattern %d, declared %d", name, old, d.DocumentOwner)
		}
		old := ""
		if strings.Contains(d.Pattern, "{session_id}") {
			old = "session_id"
		}
		if old != d.SessionPath || old != d.policy().SessionPath {
			t.Errorf("%s: session path by pattern %q, declared %q", name, old, d.SessionPath)
		}
		route := v1Route(&server{}, d)
		if route.ProjectOf != d.ProjectOf || route.DocumentOwner != d.DocumentOwner || route.SessionPath != d.SessionPath || route.DocumentPath != d.DocumentPath {
			t.Errorf("%s: v1Route does not copy the declared path facts", name)
		}
	}
	t.Logf("compared %d document routes, %d hook mounts, %d declarations", documents, hooks, decls)
}
