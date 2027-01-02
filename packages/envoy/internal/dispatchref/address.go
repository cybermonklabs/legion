package dispatchref

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ParseAddress reads value, a `dispatch://` reference less its scheme, by the grammar the
// dashboard's `parseDispatchReference` reads. An issue's key alone, with a trailing slash, or with
// a tab of its page by its page's segment or by its reference's (`plan`, `conversation`, and
// `log`, the conversation's older name) is the issue, and `KEY/spec` its primary document. A
// document is `KEY/artifact/<slug>`, `PROJECT/artifact/<slug>` or
// `agent/<session id>/artifact/<slug>`, its slug as written (IsArtifactSlug) with an optional
// `@v<N>` (IsVersion), and the session id as written (IsSessionID). An ask, a comment or a message
// is `KEY/<kind>/<id>`, and an ask or a comment of a project's document
// `PROJECT/artifact/<slug>/<kind>/<id>`, its id decoded as JavaScript's decodeURIComponent
// decodes one. A component is `PROJECT/component/<id>`, a node the store keys by its own id alone
// `<kind>/<uuid>` (IsStoreUUID) or `lens_kind/<slug>`, and the three parties are
// `agent/<session id>`, `role/<token>` and `person/<login>`. A `#b-<block id>` fragment names a
// block of a document of an issue or a project, optionally pinned to version N of that document
// by `@v<N>` after it, a part of an ask or a block of a comment, optionally pinned to revision N,
// or a block of a message or a finding of a lens (`lens/<uuid>`), which records no revision and
// takes no pin. The block id is read with any valid percent-encoding (EncodeBlockID writes one),
// so `%40` is an `@` in the id and a raw `@` is only ever the pin. A versioned document, a
// document of an agent's conversation, an id that is empty or does not decode, and any other
// fragment name no block, and a reference holding a control character names nothing.
//
// version is the document version the reference pins, its digits as written, or empty; only a
// document (Kind "artifact") has one. A block's pin is ref.Pin.
func ParseAddress(value string) (ref Ref, version string, ok bool) {
	if hasControl(value) {
		return Ref{}, "", false
	}
	if document, fragment, found := strings.Cut(value, "#"); found {
		ref, ok := parseBlock(document, fragment)
		return ref, "", ok
	}
	key, tail, found := strings.Cut(value, "/")
	if issueKeyPattern.MatchString(key) {
		if !found || tail == "" || issueTabPages[tail] || issueTabReferences[tail] {
			return Ref{Kind: "issue", IssueKey: key, ID: key}, "", true
		}
		if tail == "spec" {
			return Ref{Kind: "artifact", IssueKey: key, ID: "spec"}, "", true
		}
		if artifact, ok := strings.CutPrefix(tail, "artifact/"); ok {
			if slug, version, ok := parseArtifactSlug(artifact); ok {
				return Ref{Kind: "artifact", IssueKey: key, ID: slug}, version, true
			}
			return Ref{}, "", false
		}
		kind, segment, _ := strings.Cut(tail, "/")
		if kind == "ask" || kind == "comment" || kind == "message" {
			if id, ok := itemSegment(segment); ok {
				return Ref{Kind: kind, IssueKey: key, ID: id}, "", true
			}
		}
		return Ref{}, "", false
	}
	if key == "agent" {
		session, rest, owns := strings.Cut(tail, "/")
		if !IsSessionID(session) {
			return Ref{}, "", false
		}
		if !owns {
			return Ref{Kind: "session", ID: session}, "", true
		}
		return parseAgentArtifact(session, rest)
	}
	if key == "role" {
		if !roleTokenPattern.MatchString(tail) {
			return Ref{}, "", false
		}
		return Ref{Kind: "role", ID: tail}, "", true
	}
	if key == "person" {
		if !IsPersonLogin(tail) {
			return Ref{}, "", false
		}
		return Ref{Kind: "person", ID: tail}, "", true
	}
	if ref, ok, addressed := parseStoreAddress(key, tail); addressed {
		return ref, "", ok
	}
	if !IsProjectKey(key) || !found {
		return Ref{}, "", false
	}
	if id, ok := strings.CutPrefix(tail, "component/"); ok {
		if IsComponentID(id) {
			return Ref{Kind: "component", Project: key, ID: id}, "", true
		}
		return Ref{}, "", false
	}
	artifact, ok := strings.CutPrefix(tail, "artifact/")
	if !ok {
		return Ref{}, "", false
	}
	parts := strings.Split(artifact, "/")
	slug, version, ok := parseArtifactSlug(parts[0])
	if !ok {
		return Ref{}, "", false
	}
	switch {
	case len(parts) == 1:
		return Ref{Kind: "artifact", Project: key, ID: slug}, version, true
	case len(parts) == 3 && (parts[1] == "ask" || parts[1] == "comment"):
		if id, ok := itemSegment(parts[2]); ok {
			return Ref{Kind: parts[1], Project: key, ID: id, Document: slug}, "", true
		}
	}
	return Ref{}, "", false
}

func parseAgentArtifact(session, rest string) (Ref, string, bool) {
	artifact, ok := strings.CutPrefix(rest, "artifact/")
	if !ok {
		return Ref{}, "", false
	}
	slug, version, ok := parseArtifactSlug(artifact)
	if !ok {
		return Ref{}, "", false
	}
	return Ref{Kind: "artifact", Session: session, ID: slug}, version, true
}

func parseStoreAddress(key, tail string) (ref Ref, ok, addressed bool) {
	switch {
	case slices.Contains(uuidAddressedKinds, key):
		ok = storeUUIDPattern.MatchString(tail)
	case key == lensKindAddressed:
		ok = artifactSlugPattern.MatchString(tail)
	default:
		return Ref{}, false, false
	}
	if !ok {
		return Ref{}, false, true
	}
	return Ref{Kind: key, ID: tail}, true, true
}

func parseArtifactSlug(value string) (slug, version string, ok bool) {
	slug, pin, versioned := strings.Cut(value, "@")
	if versioned {
		number, ok := strings.CutPrefix(pin, "v")
		if !ok || !versionPattern.MatchString(number) {
			return "", "", false
		}
		version = number
	}
	if !artifactSlugPattern.MatchString(slug) {
		return "", "", false
	}
	return slug, version, true
}

// EncodeBlockID writes a block id as a reference's `#b-` fragment carries it: every UTF-8 byte
// percent-encoded in upper-case hex except ASCII letters, digits and `-`, so no character a
// reference ends at or the grammar trims, and no `@` a pin could be read from, is written bare.
// Its twin is encodeBlockId in @legion/contracts; both are tested against
// `internal/dispatch/text/testdata/dispatch-block-id-encodings.json`.
func EncodeBlockID(id string) string {
	const digits = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(id))
	for i := range len(id) {
		c := id[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(digits[c>>4])
		b.WriteByte(digits[c&15])
	}
	return b.String()
}

// FormatBlockRef writes a block of a document as every writer writes one:
// `dispatch://<ISSUE>/spec` for a block of an issue's primary document,
// `dispatch://<ISSUE or PROJECT>/artifact/<slug>` for any other document of an issue or a project
// (a project's document whose slug is spec included), then `#b-` and the id as EncodeBlockID
// writes it, then `@v<Pin>` when the reference is pinned. It is false for a reference that is not
// to a block, for a block of a comment or a message (Item set), and for a block of an agent
// conversation's document, which no block reference names. Its twin is formatBlockReference in
// @legion/contracts.
func FormatBlockRef(ref Ref) (string, bool) {
	if ref.Kind != "block" || ref.Item != "" || ref.Session != "" || ref.ID == "" || (ref.IssueKey == "") == (ref.Project == "") {
		return "", false
	}
	var document string
	switch {
	case ref.IssueKey != "" && ref.ID == "spec":
		document = ref.IssueKey + "/spec"
	case ref.IssueKey != "":
		document = ref.IssueKey + "/artifact/" + ref.ID
	default:
		document = ref.Project + "/artifact/" + ref.ID
	}
	written := "dispatch://" + document + "#b-" + EncodeBlockID(ref.Block)
	if ref.Pin > 0 {
		written += "@v" + strconv.Itoa(ref.Pin)
	}
	return written, true
}

func parseBlock(document, fragment string) (Ref, bool) {
	encoded, ok := strings.CutPrefix(fragment, "b-")
	if !ok || strings.Contains(document, "@") {
		return Ref{}, false
	}
	pin := 0
	if unpinned, version, pinned := strings.Cut(encoded, "@"); pinned {
		number, ok := strings.CutPrefix(version, "v")
		if !ok || !versionPattern.MatchString(number) {
			return Ref{}, false
		}
		parsed, err := strconv.Atoi(number)
		if err != nil {
			return Ref{}, false
		}
		encoded, pin = unpinned, parsed
	}
	id, ok := blockID(encoded)
	if !ok {
		return Ref{}, false
	}
	ref, _, ok := ParseAddress(document)
	switch {
	case !ok:
		return Ref{}, false
	case ref.Kind == "artifact" && ref.Session == "":
	case ref.Kind == "ask", ref.Kind == "comment", ref.Kind == "message" && pin == 0, ref.Kind == "lens" && pin == 0:
		ref.Item = ref.Kind
	default:
		return Ref{}, false
	}
	ref.Kind, ref.Block, ref.Pin = "block", id, pin
	return ref, true
}

func blockID(encoded string) (string, bool) {
	if encoded == "" || strings.Contains(encoded, "@") {
		return "", false
	}
	id, ok := decodeItemID(encoded)
	return id, ok && id != ""
}

func itemSegment(raw string) (string, bool) {
	if raw == "" || strings.ContainsFunc(raw, func(r rune) bool {
		return r == '/' || r == '?' || r == '#' || r == '\ufeff' || unicode.Is(unicode.Z, r)
	}) {
		return "", false
	}
	return decodeItemID(raw)
}

func decodeItemID(value string) (string, bool) {
	decoded, err := url.PathUnescape(value)
	return decoded, err == nil && utf8.ValidString(decoded) && !hasControl(decoded)
}
