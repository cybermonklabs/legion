package text

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	textunicode "golang.org/x/text/encoding/unicode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

// IssueList holds the selectors of a standalone issue query.
type IssueList struct {
	Projects   []string
	Statuses   []string
	Labels     []string
	Priorities []string
}

// ParseIssueList reads a standalone dispatch://issues query. Its selectors are
// unique and sorted by UTF-16 code unit, as in the browser.
func ParseIssueList(source string) (IssueList, bool) {
	query, prefixed := strings.CutPrefix(source, "dispatch://issues?")
	if !prefixed || strings.ContainsRune(query, '#') || strings.ContainsFunc(query, unicode.IsSpace) || hasControl(query) {
		return IssueList{}, false
	}
	decoder := textunicode.UTF8.NewDecoder()
	fields := searchParams(query, func(value string) string {
		decoded, _ := decoder.String(value)
		return decoded
	})
	if len(fields) == 0 {
		return IssueList{}, false
	}
	list := IssueList{Projects: []string{}, Statuses: []string{}, Labels: []string{}, Priorities: []string{}}
	for name, values := range fields {
		for _, value := range values {
			if value == "" || hasControl(value) {
				return IssueList{}, false
			}
			switch {
			case name == "project" && projectKeyPattern.MatchString(value):
				list.Projects = append(list.Projects, value)
			case name == "status" && contracts.IsIssueStatus(value):
				list.Statuses = append(list.Statuses, value)
			case name == "label" && strings.TrimSpace(value) != "":
				list.Labels = append(list.Labels, value)
			case name == "priority" && (value == "none" || len(value) == 2 && value[0] == 'P' && value[1] >= '0' && value[1] <= '3'):
				list.Priorities = append(list.Priorities, value)
			default:
				return IssueList{}, false
			}
		}
	}
	for _, values := range []*[]string{&list.Projects, &list.Statuses, &list.Labels, &list.Priorities} {
		slices.SortFunc(*values, func(a, b string) int { return slices.Compare(utf16.Encode([]rune(a)), utf16.Encode([]rune(b))) })
		*values = slices.Compact(*values)
	}
	return list, true
}

// parseDispatch reads a `dispatch://` reference, without its scheme, by the grammar the dashboard's
// `parseDispatchReference` reads: a slug as written, an `@v` version, an agent's session id as
// written, an item id decoded as `itemSegment` decodes it, a node of a kind addressed by its store
// id alone as parseStoreAddress reads it, a `#b-` block of a document, an ask, a comment or a
// message, or a finding of a lens, as parseBlock reads it, and the three parties, `agent/<session
// id>`, `role/<token>` and `person/<login>`. An issue's key with nothing after it, a trailing
// slash, or a tab of its page by its page's segment or by its reference's (issueTabPages,
// issueTabReferences: `plan`, `conversation`, and `log`, the conversation's older name) is the
// issue. A reference holding a control character names nothing.
func parseDispatch(value string) (Ref, bool) {
	if hasControl(value) {
		return Ref{}, false
	}
	if document, fragment, found := strings.Cut(value, "#"); found {
		return parseBlock(document, fragment)
	}
	key, tail, found := strings.Cut(value, "/")
	if issueKeyPattern.MatchString(key) {
		if !found || tail == "" || issueTabPages[tail] || issueTabReferences[tail] {
			return Ref{Kind: "issue", IssueKey: key, ID: key}, true
		}
		if tail == "spec" {
			return Ref{Kind: "artifact", IssueKey: key, ID: "spec"}, true
		}
		if artifact, ok := strings.CutPrefix(tail, "artifact/"); ok {
			if slug, ok := parseArtifactSlug(artifact); ok {
				return Ref{Kind: "artifact", IssueKey: key, ID: slug}, true
			}
			return Ref{}, false
		}
		kind, segment, _ := strings.Cut(tail, "/")
		if kind == "ask" || kind == "comment" || kind == "message" {
			if id, ok := itemSegment(segment); ok {
				return Ref{Kind: kind, IssueKey: key, ID: id}, true
			}
		}
		return Ref{}, false
	}
	if key == "agent" {
		session, rest, owns := strings.Cut(tail, "/")
		if !IsSessionID(session) {
			return Ref{}, false
		}
		// The session alone is the agent itself; anything under it is what its conversation
		// owns, which is a document and nothing else.
		if !owns {
			return Ref{Kind: "session", ID: session}, true
		}
		return parseAgentArtifact(session, rest)
	}
	if key == "role" {
		if !roleTokenPattern.MatchString(tail) {
			return Ref{}, false
		}
		return Ref{Kind: "role", ID: tail}, true
	}
	if key == "person" {
		if !IsPersonLogin(tail) {
			return Ref{}, false
		}
		return Ref{Kind: "person", ID: tail}, true
	}
	if ref, ok, addressed := parseStoreAddress(key, tail); addressed {
		return ref, ok
	}
	if !IsProjectKey(key) || !found {
		return Ref{}, false
	}
	if id, ok := strings.CutPrefix(tail, "component/"); ok {
		if IsComponentID(id) {
			return Ref{Kind: "component", Project: key, ID: id}, true
		}
		return Ref{}, false
	}
	artifact, ok := strings.CutPrefix(tail, "artifact/")
	if !ok {
		return Ref{}, false
	}
	parts := strings.Split(artifact, "/")
	slug, ok := parseArtifactSlug(parts[0])
	if !ok {
		return Ref{}, false
	}
	switch {
	case len(parts) == 1:
		return Ref{Kind: "artifact", Project: key, ID: slug}, true
	case len(parts) == 3 && (parts[1] == "ask" || parts[1] == "comment"):
		// The document the item is written on is its owner, so the reference carries its slug.
		if id, ok := itemSegment(parts[2]); ok {
			return Ref{Kind: parts[1], Project: key, ID: id, Document: slug}, true
		}
	}
	return Ref{}, false
}

// parseAgentArtifact reads what an agent's session owns, `artifact/<slug>` with an optional
// `@v` version, the one thing an agent's conversation owns. The session is its caller's, which
// read it out of the reference and held it to IsSessionID.
func parseAgentArtifact(session, rest string) (Ref, bool) {
	artifact, ok := strings.CutPrefix(rest, "artifact/")
	if !ok {
		return Ref{}, false
	}
	slug, ok := parseArtifactSlug(artifact)
	if !ok {
		return Ref{}, false
	}
	return Ref{Kind: "artifact", Session: session, ID: slug}, true
}

// parseStoreAddress reads a reference to a node of a kind addressed by its store id alone
// (uuidAddressedKinds, lensKindAddressed): key is the kind and tail what follows its `/`, which
// is the whole id, a uuid as the store writes it or a lens kind's slug. addressed is false where
// key is no such kind, and the caller reads the reference by the rest of the grammar.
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

// parseArtifactSlug reads a slug as a reference writes it, whole, with an optional `@v` version.
func parseArtifactSlug(value string) (string, bool) {
	slug, version, versioned := strings.Cut(value, "@")
	if versioned {
		number, ok := strings.CutPrefix(version, "v")
		if !ok || !versionPattern.MatchString(number) {
			return "", false
		}
	}
	if !artifactSlugPattern.MatchString(slug) {
		return "", false
	}
	return slug, true
}

// DocumentReferenceVersion reads a version pin from an artifact reference, not
// an API request. Callers first use ParseRef to resolve the referenced artifact.
// A link with no pin returns zero; a supplied pin must be a positive integer.
func DocumentReferenceVersion(ref string) (int, bool) {
	parsed, err := url.Parse(ref)
	if err != nil {
		return 0, false
	}
	query := parsed.Query()
	version := query.Get("version")
	if version == "" {
		version = query.Get("v")
	}
	if version == "" && parsed.Scheme == "dispatch" {
		if _, suffix, found := strings.Cut(parsed.Path, "@v"); found {
			version = suffix
		}
	}
	if version == "" {
		return 0, true
	}
	number, err := strconv.Atoi(version)
	return number, err == nil && number > 0
}

// EncodeBlockID writes a block id as a reference's `#b-` fragment carries it: every UTF-8 byte
// percent-encoded in upper-case hex except ASCII letters, digits and `-`, so no character a
// reference ends at or the grammar trims, and no `@` a pin could be read from, is written bare.
// Its twin is encodeBlockId in @legion/contracts; both are tested against
// `testdata/dispatch-block-id-encodings.json`.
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

// CanonicalBlockRef reads value as one block of a document written exactly as FormatBlockRef
// writes it - the one way a typed block's `block[]` attribute holds a pointer: value is the one
// reference text would cite there (ExtractAt with no origins, so a dashboard URL is never one),
// it starts at value's first byte, it is a block, and FormatBlockRef writes it back as value. That
// last check refuses what the reader alone accepts: lower-case or needless percent-encoding, an
// issue's primary document spelled `artifact/spec`, anything trailing the reference, and a block
// of a comment or a message.
func CanonicalBlockRef(value string) (Ref, bool) {
	located := ExtractAt(value, Origins{})
	if len(located) != 1 || located[0].Offset != 0 || located[0].Kind != "block" {
		return Ref{}, false
	}
	if written, ok := FormatBlockRef(located[0].Ref); !ok || written != value {
		return Ref{}, false
	}
	return located[0].Ref, true
}

// parseBlock reads `<document or item reference>#b-<block id>[@v<N>]`: a block of an issue's
// spec, an issue's document or a project's document, optionally pinned to version N of that
// document, or a part of an ask (`KEY/ask/<id>`, or a project document's
// `PROJECT/artifact/<slug>/ask/<id>`), optionally pinned to revision N of the ask's parts, or a
// block of a comment (`KEY/comment/<id>`, or a project document's
// `PROJECT/artifact/<slug>/comment/<id>`), optionally pinned to revision N of that comment, or of
// an issue's message (`KEY/message/<id>`), or a finding of a lens (`lens/<uuid>`). A message
// records no revisions and a lens records no revision of its findings, so a pinned block of either
// is no reference. The id is read with any valid percent-encoding (EncodeBlockID writes one), so
// `%40` is an `@` in the id and a raw `@` is only ever the pin. Any other fragment, a raw `@` that
// does not start a well-formed pin, a versioned document, an agent conversation's document, or an
// id that is empty or does not decode names nothing. (Extract holds the block's id to
// MaxBlockIDBytes and its whole target id to MaxTargetBytes in text, InBound.) A document version
// shows only as an `@` in the document part: no key or slug holds one.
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
	id, ok := DecodeBlockID(encoded)
	if !ok {
		return Ref{}, false
	}
	ref, ok := parseDispatch(document)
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

// DecodeBlockID reads a block id as a reference's `#b-` fragment carries it, with no pin.
func DecodeBlockID(encoded string) (string, bool) {
	if encoded == "" || strings.Contains(encoded, "@") {
		return "", false
	}
	id, ok := decodeItemID(encoded)
	return id, ok && id != ""
}

// itemSegment is an item id as a reference writes it, decoded, as the dashboard reads one: written
// without a `/`, `?`, `#` or whitespace (JavaScript's `\s`, which adds U+FEFF to the Unicode space
// separators; its ASCII whitespace is control characters, which no reference holds), then decoded
// by `decodeItemID`.
func itemSegment(raw string) (string, bool) {
	if raw == "" || strings.ContainsFunc(raw, func(r rune) bool {
		return r == '/' || r == '?' || r == '#' || r == '\ufeff' || unicode.Is(unicode.Z, r)
	}) {
		return "", false
	}
	return decodeItemID(raw)
}

// decodeItemID decodes an item id as JavaScript's decodeURIComponent does, refusing a `%` that two
// hex digits do not follow and escapes that do not decode to UTF-8, and refuses an id that decodes
// to a control character, as a reference written with one is refused: no item has such an id, and
// the index binds ids as `text[]`, where Postgres refuses a NUL and fails the write holding it.
func decodeItemID(value string) (string, bool) {
	decoded, err := url.PathUnescape(value)
	return decoded, err == nil && utf8.ValidString(decoded) && !hasControl(decoded)
}
