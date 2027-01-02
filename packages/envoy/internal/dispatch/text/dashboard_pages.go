package text

import (
	_ "embed"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
)

//go:embed dashboard-pages.json
var dashboardPagesFile []byte

type dashboardPagesShape struct {
	Pages []string `json:"pages"`
	Tabs  []struct {
		Page      string `json:"page"`
		Reference string `json:"reference"`
	} `json:"tabs"`
	DocumentSegments []string            `json:"document_segments"`
	DocumentPages    map[string][]string `json:"document_pages"`
}

var dashboardPages = func() dashboardPagesShape {
	var file dashboardPagesShape
	if err := json.Unmarshal(dashboardPagesFile, &file); err != nil {
		panic("text: the dashboard's pages file does not decode: " + err.Error())
	}
	return file
}()

var issueTabPages, issueTabReferences, issueDocumentSegments = func() (map[string]bool, map[string]bool, map[string]bool) {
	pages, references, segments := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, tab := range dashboardPages.Tabs {
		pages[tab.Page], references[tab.Reference] = true, true
	}
	for _, segment := range dashboardPages.DocumentSegments {
		segments[segment] = true
	}
	return pages, references, segments
}()

func IssueTab(segment string, reference bool) (page, ref string, ok bool) {
	for _, tab := range dashboardPages.Tabs {
		if segment == tab.Page || reference && segment == tab.Reference {
			return tab.Page, tab.Reference, true
		}
	}
	return "", "", false
}

// IsIssueDocumentSegment reports whether segment is one of the dashboard's document segments, the
// path segment before a document's slug on an issue's page.
func IsIssueDocumentSegment(segment string) bool { return issueDocumentSegments[segment] }

// PagePatterns are the addresses of the dashboard's pages, with a placeholder for each value that an
// address holds.
func PagePatterns() []string { return slices.Clone(dashboardPages.Pages) }

type DocumentOwner struct {
	IssueKey, Project, Session, Slug, Role string
	Primary                                bool
}

func DocumentPages(owner DocumentOwner) []string {
	kind := ""
	switch {
	case owner.IssueKey != "" && owner.Primary:
		kind = "primary"
	case owner.IssueKey != "" && owner.Role != "" && dashboardPages.DocumentPages[owner.Role] != nil:
		kind = owner.Role
	case owner.IssueKey != "":
		kind = "issue"
	case owner.Session != "":
		kind = "agent"
	case owner.Project != "":
		kind = "project"
	default:
		return nil
	}
	fill := strings.NewReplacer("{key}", owner.IssueKey, "{project}", owner.Project,
		"{session}", url.PathEscape(owner.Session), "{slug}", url.PathEscape(owner.Slug))
	var pages []string
	for _, page := range dashboardPages.DocumentPages[kind] {
		pages = append(pages, fill.Replace(page))
	}
	return pages
}
