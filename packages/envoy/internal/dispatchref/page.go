package dispatchref

import (
	"net/url"
	"strconv"
	"strings"
)

// ParsePage reads raw, a dashboard URL of one of origins, against that origin with its own base
// path, as the dashboard's `referenceRouteFromHref` reads it: the key and the path's item id as
// written, the query as `searchParams` reads it, and a `#b-` fragment as a block. An issue's page
// and each of its tabs (`/issues/<KEY>/<tab>`) is the issue. An issue's document is its spec page
// (`/issues/<KEY>/spec`) or its page by slug under each segment the dashboard opens one under
// (`artifacts`, and the singular `artifact`), with the version in `?v=`; a project's document is
// `/projects/<PROJECT>/documents/<slug>`, with the version in `?version=`; and an agent's is
// `/agents/<session id>/artifacts/<slug>`, with the version in `?v=`, both segments decoded as the
// browser encoded them. An ask's, a comment's or a message's page of an issue is
// `/issues/<KEY>/<asks, comments or messages>/<id>`.
//
// A `?comment=` or an `?ask=` on a document's page names that item, whatever the fragment: the
// dashboard writes a document block's fragment beside it. A query Dispatch never emits - both
// parameters at once, or an id that is empty, holds a `/` or does not decode - names nothing
// rather than a guess; `itemFromSearch` in @legion/contracts is the same rule for the web page
// and the agent client, and `dispatch-href-references.json` is the table all three are tested
// against. Else a `#b-<block id>` fragment on a document's page, or on an ask's, a comment's or a
// message's page, names that block, with no pin; a version page is the document whatever its
// fragment, since a version's stored markdown carries no block ids to land on. A URL holding a
// control character, or of no origin's scheme and host (Origins), names nothing.
//
// version is the version query of a document's page, as the query holds it, or empty; only a
// document (Kind "artifact") has one. The pages of a document by slug hold it to IsVersion, and
// the spec page reads any.
func ParsePage(raw string, origins Origins) (ref Ref, version string, ok bool) {
	if len(origins.urls) == 0 || hasControl(raw) {
		return Ref{}, "", false
	}
	value, err := url.Parse(raw)
	if err != nil {
		return Ref{}, "", false
	}
	base := origins.base(value)
	if base == nil {
		return Ref{}, "", false
	}
	basePath := strings.TrimSuffix(base.EscapedPath(), "/")
	path := value.EscapedPath()
	if basePath != "" {
		if !strings.HasPrefix(path, basePath+"/") {
			return Ref{}, "", false
		}
		path = strings.TrimPrefix(path, basePath)
	}
	query := searchParams(value.RawQuery)
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(parts) >= 2 && parts[0] == "issues" {
		key := parts[1]
		if !issueKeyPattern.MatchString(key) {
			return Ref{}, "", false
		}
		switch {
		case len(parts) == 2 || (len(parts) == 3 && issueTabPages[parts[2]]):
			return Ref{Kind: "issue", IssueKey: key, ID: key}, "", true
		case len(parts) == 3 && parts[2] == "spec":
			return documentPage(Ref{Kind: "artifact", IssueKey: key, ID: "spec"}, query, "v", value)
		case len(parts) == 4 && issueDocumentSegments[parts[2]]:
			slug, err := url.PathUnescape(parts[3])
			if err != nil || !artifactSlugPattern.MatchString(slug) {
				return Ref{}, "", false
			}
			if version := query.Get("v"); version != "" && !versionPattern.MatchString(version) {
				return Ref{}, "", false
			}
			return documentPage(Ref{Kind: "artifact", IssueKey: key, ID: slug}, query, "v", value)
		case len(parts) == 4 && (parts[2] == "asks" || parts[2] == "comments" || parts[2] == "messages"):
			if id, ok := itemSegment(parts[3]); ok {
				return pageBlock(Ref{Kind: strings.TrimSuffix(parts[2], "s"), IssueKey: key, ID: id}, value), "", true
			}
		}
		return Ref{}, "", false
	}
	if len(parts) == 4 && parts[0] == "agents" && parts[2] == "artifacts" {
		return agentArtifactPage(parts[1], parts[3], query)
	}
	if len(parts) != 4 || parts[0] != "projects" || parts[2] != "documents" ||
		!IsProjectKey(parts[1]) {
		return Ref{}, "", false
	}
	slug, err := url.PathUnescape(parts[3])
	if err != nil || !artifactSlugPattern.MatchString(slug) {
		return Ref{}, "", false
	}
	if version := query.Get("version"); version != "" && !versionPattern.MatchString(version) {
		return Ref{}, "", false
	}
	return documentPage(Ref{Kind: "artifact", Project: parts[1], ID: slug}, query, "version", value)
}

func documentPage(document Ref, query url.Values, versionParam string, page *url.URL) (Ref, string, bool) {
	ref, ok := documentItem(document, query)
	if !ok || ref.Kind != "artifact" {
		return ref, "", ok
	}
	if version := query.Get(versionParam); version != "" {
		return ref, version, true
	}
	return pageBlock(ref, page), "", true
}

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

func agentArtifactPage(sessionSegment, slugSegment string, query url.Values) (Ref, string, bool) {
	session, err := url.PathUnescape(sessionSegment)
	if err != nil || !IsSessionID(session) {
		return Ref{}, "", false
	}
	slug, err := url.PathUnescape(slugSegment)
	if err != nil || !artifactSlugPattern.MatchString(slug) {
		return Ref{}, "", false
	}
	version := query.Get("v")
	if version != "" && !versionPattern.MatchString(version) {
		return Ref{}, "", false
	}
	if query.Has("comment") || query.Has("ask") {
		return Ref{}, "", false
	}
	return Ref{Kind: "artifact", Session: session, ID: slug}, version, true
}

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
