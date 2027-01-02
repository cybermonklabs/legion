package text

import (
	"net/url"
	"strconv"
	"strings"
)

// parseServer reads a dashboard URL of one of origins, against that origin with its own base path,
// as the dashboard's `referenceRouteFromHref` reads it: the key and the path's item id as written,
// the query as `searchParams` reads it, a version a positive decimal, and a `#b-` fragment on a
// document page as documentPage reads it and on an issue ask's, comment's or message's page as
// pageBlock reads it. A URL holding a control character, or of no origin's scheme and host
// (Origins.base), names nothing; net/url refuses only the ASCII control characters.
func parseServer(raw string, origins Origins) (Ref, bool) {
	if len(origins.urls) == 0 || hasControl(raw) {
		return Ref{}, false
	}
	value, err := url.Parse(raw)
	if err != nil {
		return Ref{}, false
	}
	base := origins.base(value)
	if base == nil {
		return Ref{}, false
	}
	basePath := strings.TrimSuffix(base.EscapedPath(), "/")
	path := value.EscapedPath()
	if basePath != "" {
		if !strings.HasPrefix(path, basePath+"/") {
			return Ref{}, false
		}
		path = strings.TrimPrefix(path, basePath)
	}
	return parsePage(path, value)
}

// ParsePagePath reads a root-relative dashboard link by the same grammar as a full URL.
func ParsePagePath(href string) (Ref, bool) {
	if !strings.HasPrefix(href, "/") || strings.HasPrefix(href, "//") || hasControl(href) {
		return Ref{}, false
	}
	page, err := url.Parse(href)
	if err != nil {
		return Ref{}, false
	}
	return parsePage(page.EscapedPath(), page)
}

func parsePage(path string, value *url.URL) (Ref, bool) {
	query := searchParams(value.RawQuery)
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(parts) >= 2 && parts[0] == "issues" {
		key := parts[1]
		if !issueKeyPattern.MatchString(key) {
			return Ref{}, false
		}
		switch {
		case len(parts) == 2 || (len(parts) == 3 && issueTabPages[parts[2]]):
			return Ref{Kind: "issue", IssueKey: key, ID: key}, true
		// A document page of the issue, which `dispatch search` links to with the item in its query
		// for an anchored comment or ask.
		case len(parts) == 3 && parts[2] == "spec":
			return documentPage(Ref{Kind: "artifact", IssueKey: key, ID: "spec"}, query, "v", value)
		// A document of the issue by slug, under each segment the dashboard reads, `artifacts` and
		// the singular `artifact` it opens as the same page, which the dashboard's pages file names
		// (issueDocumentSegments).
		case len(parts) == 4 && issueDocumentSegments[parts[2]]:
			slug, err := url.PathUnescape(parts[3])
			if err != nil || !artifactSlugPattern.MatchString(slug) {
				return Ref{}, false
			}
			if version := query.Get("v"); version != "" && !versionPattern.MatchString(version) {
				return Ref{}, false
			}
			return documentPage(Ref{Kind: "artifact", IssueKey: key, ID: slug}, query, "v", value)
		case len(parts) == 4 && (parts[2] == "asks" || parts[2] == "comments" || parts[2] == "messages"):
			if id, ok := itemSegment(parts[3]); ok {
				return pageBlock(Ref{Kind: strings.TrimSuffix(parts[2], "s"), IssueKey: key, ID: id}, value), true
			}
		}
		return Ref{}, false
	}
	if len(parts) == 4 && parts[0] == "agents" && parts[2] == "artifacts" {
		return agentArtifactPage(parts[1], parts[3], query)
	}
	if len(parts) != 4 || parts[0] != "projects" || parts[2] != "documents" ||
		!IsProjectKey(parts[1]) {
		return Ref{}, false
	}
	slug, err := url.PathUnescape(parts[3])
	if err != nil || !artifactSlugPattern.MatchString(slug) {
		return Ref{}, false
	}
	if version := query.Get("version"); version != "" && !versionPattern.MatchString(version) {
		return Ref{}, false
	}
	return documentPage(Ref{Kind: "artifact", Project: parts[1], ID: slug}, query, "version", value)
}

// documentPage reads a document page of an issue or a project: the item its query names, as
// documentItem reads it, else the block of the document its `#b-<block id>` fragment names
// (pageBlock), else the document. A `?comment=` or an `?ask=` names that item whatever the
// fragment: the dashboard writes a document block's fragment beside it, so the fragment there is
// never a block of the item. A version page (`versionParam` set) is the document whatever its
// fragment: a version's stored markdown carries no block ids to land on. ExtractAt holds what this
// names to the bounds in text (pageInBound): a block past them is the document, a document or
// item past them nothing.
func documentPage(document Ref, query url.Values, versionParam string, page *url.URL) (Ref, bool) {
	ref, ok := documentItem(document, query)
	if !ok || ref.Kind != "artifact" || query.Get(versionParam) != "" {
		return ref, ok
	}
	return pageBlock(ref, page), true
}

// pageBlock is what a dashboard page showing ref - a document, or an ask, a comment or a message
// - names: the block its `#b-<block id>` fragment names (blockID; a raw `@` is no pin here, since
// pins are written only as `dispatch://` references), else ref itself.
func pageBlock(ref Ref, page *url.URL) Ref {
	encoded, found := strings.CutPrefix(page.EscapedFragment(), "b-")
	if !found {
		return ref
	}
	id, ok := blockID(encoded)
	if !ok {
		return ref
	}
	if ref.Kind != "artifact" {
		ref.Item = ref.Kind
	}
	ref.Kind, ref.Block = "block", id
	return ref
}

// agentArtifactPage reads the dashboard page of an artifact an agent's conversation owns,
// `/agents/<session id>/artifacts/<slug>[?v=N]`: both segments decoded as the browser encoded
// them, the session id then held to IsSessionID. The conversation owns no comment or ask, so a
// `?comment=` or `?ask=` there, which Dispatch never emits, names nothing.
func agentArtifactPage(sessionSegment, slugSegment string, query url.Values) (Ref, bool) {
	session, err := url.PathUnescape(sessionSegment)
	if err != nil || !IsSessionID(session) {
		return Ref{}, false
	}
	slug, err := url.PathUnescape(slugSegment)
	if err != nil || !artifactSlugPattern.MatchString(slug) {
		return Ref{}, false
	}
	if version := query.Get("v"); version != "" && !versionPattern.MatchString(version) {
		return Ref{}, false
	}
	if query.Has("comment") || query.Has("ask") {
		return Ref{}, false
	}
	return Ref{Kind: "artifact", Session: session, ID: slug}, true
}

// documentItem is the one link rule every Dispatch URL parser applies: `?comment=` or `?ask=` on a
// document path names that item, not the document. A query Dispatch never emits - both parameters
// at once, or an id that is empty, holds a `/` or does not decode (`decodeItemID`) - names nothing
// rather than a guess. The same rule is `itemFromSearch` in `@legion/contracts` for the SPA and the
// agent client, and `testdata/dispatch-href-references.json` is the one table all three are tested
// against.
func documentItem(document Ref, query url.Values) (Ref, bool) {
	hasAsk, hasComment := query.Has("ask"), query.Has("comment")
	if !hasAsk && !hasComment {
		return document, true
	}
	if hasAsk && hasComment {
		return Ref{}, false
	}
	kind := "comment"
	if hasAsk {
		kind = "ask"
	}
	raw := query.Get(kind)
	if raw == "" || strings.Contains(raw, "/") {
		return Ref{}, false
	}
	id, ok := decodeItemID(raw)
	if !ok {
		return Ref{}, false
	}
	// A project document's item is addressed under that document, as its `dispatch://` form
	// writes it; an issue's document's item is addressed under the issue, which names no slug.
	slug := ""
	if document.Project != "" {
		slug = document.ID
	}
	return Ref{Kind: kind, IssueKey: document.IssueKey, Project: document.Project, ID: id, Document: slug}, true
}

func searchParams(rawQuery string) url.Values {
	params := url.Values{}
	for pair := range strings.SplitSeq(rawQuery, "&") {
		if pair != "" {
			name, value, _ := strings.Cut(pair, "=")
			params.Add(formDecode(name), formDecode(value))
		}
	}
	return params
}

func formDecode(value string) string {
	decoded := make([]byte, 0, len(value))
	for index := 0; index < len(value); index++ {
		char := value[index]
		if char == '%' && index+2 < len(value) {
			if escaped, err := strconv.ParseUint(value[index+1:index+3], 16, 8); err == nil {
				decoded = append(decoded, byte(escaped))
				index += 2
				continue
			}
		}
		if char == '+' {
			char = ' '
		}
		decoded = append(decoded, char)
	}
	return strings.ToValidUTF8(string(decoded), "\uFFFD")
}
