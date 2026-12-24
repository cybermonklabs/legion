package text

import (
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode"
	"unicode/utf8"
)

const referenceEnd = `\t\n\f\r \p{Z}<>"'` + "`" + `\[\]|`

var referencePattern = regexp.MustCompile(`(?:dispatch://|https?://(?:\[[0-9A-Fa-f:.]+\])?)[^` + referenceEnd + `]+`)

func ReferenceSpans(body string) [][]int { return referencePattern.FindAllStringIndex(body, -1) }

const IssueNumberShape = `[1-9][0-9]*`

const IssueKeyShape = `[A-Z][A-Z0-9]{1,9}-` + IssueNumberShape

var issueKeyPattern = regexp.MustCompile(`^` + IssueKeyShape + `$`)

func IsIssueKey(key string) bool { return issueKeyPattern.MatchString(key) }

var projectKeyPattern = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}$`)
var artifactSlugPattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

var versionPattern = regexp.MustCompile(`^[1-9][0-9]*$`)

var uuidAddressedKinds = []string{"interaction", "lens", "risk", "constraint", "result"}

const lensKindAddressed = "lens_kind"

var storeUUIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

const ComponentIDPattern = `^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`

var componentIDPattern = regexp.MustCompile(ComponentIDPattern)

var roleTokenPattern = regexp.MustCompile(`^[a-z0-9-]+$`)

var personLoginPattern = regexp.MustCompile(`^[a-z0-9._%+'-]+@[a-z0-9-]+(\.[a-z0-9-]+)+$`)

func IsPersonLogin(login string) bool { return personLoginPattern.MatchString(login) }

func hasControl(value string) bool {
	return strings.ContainsFunc(value, unicode.IsControl)
}

func IsComponentID(value string) bool {
	return componentIDPattern.MatchString(value)
}

func IsSessionID(value string) bool {
	return value != "" && !strings.ContainsFunc(value, func(r rune) bool {
		return strings.ContainsRune(`/?#<>"'`+"`"+`[]|`, r) || r == '\ufeff' ||
			unicode.IsSpace(r) || unicode.Is(unicode.Z, r) || unicode.IsControl(r)
	})
}

type Ref struct {
	Kind     string
	Item     string
	IssueKey string
	Project  string
	Session  string
	ID       string
	Document string
	Block    string
	Pin      int
}

// Located is a parsed reference, the byte offset of its first character in the body it
// was extracted from, whether that body writes it in a code context, and whether it writes it as
// an address.
type Located struct {
	Ref
	Offset int
	// InCode says the reference sits in a code context - a fenced code block, an indented code
	// block or a code span, the three codeRanges reads - where it names nobody: a party
	// reference there is delivered to no one and joins no party set (api.commentPartiesOf), and
	// a reference the text writes bare there is held by no index, since the text shows the key
	// rather than writing the reference (Address, Indexed, which every indexer reads its scan
	// through).
	InCode bool
	// Address distinguishes an explicit address from a bare key or short block ID.
	Address bool
	// PersonMention marks a person's picker link outside code and inline image alt text.
	// ExtractAtWithReferenceImages also excludes links drawn inside reference images.
	PersonMention bool
}

func Extract(body string, origins Origins) []Ref {
	return Refs(ExtractAt(body, origins))
}

func Refs(located []Located) []Ref {
	refs := make([]Ref, len(located))
	for index, item := range located {
		refs[index] = item.Ref
	}
	return refs
}

// Indexed is the references of located an index holds: every one but a reference a code context
// holds that the text writes bare (Located.InCode and not Located.Address), in the order and
// with the offsets the scan gave them. A bare key or a `#id` in a code span, a fenced block or
// an indented block is shown rather than written, so it makes no edge, no backlink and no block
// mention; an address written there is a reference as one written in prose is, since an address
// names its target wherever it stands. Server indexers read their scans through
// refs.Reader.Mentions. The seed scans addresses only, all of which this rule keeps.
// What still reads the whole scan is delivery, which tells a party in code from one in prose by
// the fact itself (api.commentPartiesOf), and the readers of a text that index nothing:
// Extract, ExtractAt and mentions.Mentions answer every reference,
// marked.
//
// It answers located itself where the body writes none it drops, which is the common text, so no
// write copies a scan it keeps whole.
func Indexed(located []Located) []Located {
	kept := 0
	for _, mention := range located {
		if mention.indexed() {
			kept++
		}
	}
	if kept == len(located) {
		return located
	}
	indexed := make([]Located, 0, kept)
	for _, mention := range located {
		if mention.indexed() {
			indexed = append(indexed, mention)
		}
	}
	return indexed
}

// indexed reports whether an index holds the reference: every one the text writes outside code,
// and inside code the ones it writes as an address (Indexed).
func (l Located) indexed() bool {
	return !l.InCode || l.Address
}

func ExtractAt(body string, origins Origins) []Located {
	return extractAt(body, origins, true)
}

func ExtractAtWithReferenceImages(body string, origins Origins, drawnImages func(string) map[int]struct{}) []Located {
	located, _ := extractSpans(body, origins, referencePattern.FindAllStringIndex(body, -1), true, drawnImages)
	return located
}

func ParseRef(value string, origins Origins) (Ref, bool) {
	located := extractAt(value, origins, false)
	if len(located) != 1 || located[0].Offset != 0 || located[0].Kind == "url" {
		return Ref{}, false
	}
	return located[0].Ref, true
}

func extractAt(body string, origins Origins, bounded bool) []Located {
	located, _ := ExtractSpans(body, origins, referencePattern.FindAllStringIndex(body, -1), bounded)
	return located
}

// ExtractSpans is extractAt over spans, body's reference spans (referencePattern) already found,
// so a reader that walks the gaps between them as well - mentions.Mentions, reading what a text writes
// bare - scans body for them once. It reads body's code contexts once here too (codeRanges),
// marking each reference that sits in one, and hands them back for that same reader to mark what
// it finds in the gaps: no consumer reads them a second time. Every reference it builds is one
// the text writes as an address (Located.Address), a span of referencePattern being a
// `dispatch://` address or a URL, which is what keeps an address written in code a reference
// (Indexed).
func ExtractSpans(body string, origins Origins, spans [][]int, bounded bool) ([]Located, []CodeRange) {
	return extractSpans(body, origins, spans, bounded, nil)
}

func extractSpans(body string, origins Origins, spans [][]int, bounded bool, drawnImages func(string) map[int]struct{}) ([]Located, []CodeRange) {
	refs := []Located{}
	firstPicker := -1
	var pickerOnly []int
	for _, span := range spans {
		raw := SpanReference(body, span[0], span[1])
		if raw == "" {
			continue
		}
		start, end := span[0], span[1]
		ref, ok := LocateSpan(raw, origins, bounded)
		if !ok {
			raw = personPickerApostropheAddress(body, start, end)
			if raw == "" {
				continue
			}
			ref, ok = LocateSpan(raw, origins, bounded)
			if !ok {
				continue
			}
			pickerOnly = append(pickerOnly, len(refs))
		}
		if firstPicker < 0 && ref.Kind == "person" && hasPersonPickerTail(body, start, raw) {
			firstPicker = len(refs)
		}
		refs = append(refs, Located{Ref: ref, Offset: start, Address: true})
	}
	var code []CodeRange
	if firstPicker < 0 {
		code = codeRanges(body)
	} else {
		next, tailStart, tailEnd := firstPicker, 0, 0
		var firstPending [1]int
		pending := firstPending[:0]
		var referenceImages []pickerReferenceImage
		code = CodeRangesBesideLinks(body, func(opener, closer, end int) int {
			if opener >= tailStart && opener < tailEnd || closer+1 >= end {
				return closer + 1
			}
			if body[closer+1] != '(' {
				if drawnImages != nil && body[closer+1] == '[' && len(pending) > 0 &&
					refs[pending[len(pending)-1]].Offset > opener && personPickerImage(body, opener) {
					referenceImages = append(referenceImages, pickerReferenceImage{opener: opener - 1, closer: closer})
				}
				return closer + 1
			}
			start := closer + 2
			for next < len(refs) && refs[next].Offset < start {
				next++
			}
			if next < len(refs) && refs[next].Offset == start && refs[next].Kind == "person" {
				ref := &refs[next]
				stop := start + len("dispatch://person/") + len(ref.ID)
				if stop < end && body[stop] == ')' && personPickerWords(body, opener, closer) &&
					!personPickerImage(body, opener) {
					ref.PersonMention = true
					pending = append(pending, next)
					tailStart, tailEnd = closer+1, stop+1
					return closer + 1
				}
			}
			if stop := enclosingLinkTail(body[:end], start); stop != 0 {
				tailStart, tailEnd = closer+1, stop
				if personPickerImage(body, opener) {
					for len(pending) > 0 && refs[pending[len(pending)-1]].Offset > opener {
						refs[pending[len(pending)-1]].PersonMention = false
						pending = pending[:len(pending)-1]
					}
				}
			}
			return closer + 1
		})
		if len(referenceImages) > 0 && strings.Contains(body, "]:") {
			suppressReferenceImageMentions(refs, referenceImages, drawnImages(body))
		}
	}
	for i := range refs {
		ref := &refs[i]
		ref.InCode = InCode(code, ref.Offset)
		ref.PersonMention = ref.PersonMention && !ref.InCode
	}
	if len(pickerOnly) != 0 {
		kept := refs[:0]
		for i, ref := range refs {
			if len(pickerOnly) != 0 && i == pickerOnly[0] {
				pickerOnly = pickerOnly[1:]
				if !ref.PersonMention {
					continue
				}
			}
			kept = append(kept, ref)
		}
		refs = kept
	}
	return refs, code
}

func hasPersonPickerTail(body string, start int, raw string) bool {
	stop := start + len(raw)
	return start >= 2 && body[start-2:start] == "](" && stop < len(body) && body[stop] == ')'
}

func personPickerApostropheAddress(body string, start, end int) string {
	if end == len(body) || body[end] != '\'' || start < 2 || body[start-2:start] != "](" ||
		!strings.HasPrefix(body[start:end], "dispatch://person/") {
		return ""
	}
	width := strings.IndexAny(body[end:], "():/ \t\r\n\\<>{}[]\"")
	if width < 0 || body[end+width] != ')' {
		return ""
	}
	return body[start : end+width]
}

func personPickerWords(body string, opener, closer int) bool {
	if opener+1 == closer || body[opener+1] != '@' {
		return false
	}
	for at := opener + 2; at < closer; at++ {
		switch body[at] {
		case '[', ']', '*', '_', '`', '~', '<', '&', '\r', '\n':
			return false
		case '\\':
			at++
			if at == closer || !pickerPunctuation(body[at]) {
				return false
			}
		}
	}
	return true
}

func personPickerImage(body string, opener int) bool {
	if opener == 0 || body[opener-1] != '!' {
		return false
	}
	at := opener - 1
	for at > 0 && body[at-1] == '\\' {
		at--
	}
	return (opener-1-at)%2 == 0
}

func enclosingLinkTail(body string, start int) int {
	at := pickerLinkSpace(body, start)
	if at < len(body) && body[at] == '<' {
		at = pickerDelimitedEnd(body, at+1, '>', '<')
		if at == 0 {
			return 0
		}
	} else {
		depth := 0
		for ; at < len(body); at++ {
			b := body[at]
			if b <= ' ' || b == ')' && depth == 0 {
				break
			}
			if b == '\\' && at+1 < len(body) && pickerPunctuation(body[at+1]) {
				at++
			} else if b == '(' {
				depth++
			} else if b == ')' {
				depth--
			}
		}
		if depth != 0 {
			return 0
		}
	}
	beforeSpace := at
	at = pickerLinkSpace(body, at)
	if at > beforeSpace && at < len(body) {
		switch body[at] {
		case '\'', '"':
			at = pickerDelimitedEnd(body, at+1, body[at], 0)
		case '(':
			at = pickerDelimitedEnd(body, at+1, ')', '(')
		}
		if at == 0 {
			return 0
		}
		at = pickerLinkSpace(body, at)
	}
	if at < len(body) && body[at] == ')' {
		return at + 1
	}
	return 0
}

func pickerLinkSpace(body string, at int) int {
	for at < len(body) && strings.IndexByte(" \t\r\n", body[at]) >= 0 {
		at++
	}
	return at
}

func pickerDelimitedEnd(body string, at int, closing, forbidden byte) int {
	for ; at < len(body); at++ {
		b := body[at]
		switch {
		case b == closing:
			return at + 1
		case b == forbidden || closing == '>' && (b == '\r' || b == '\n'):
			return 0
		case b == '\\' && at+1 < len(body) && pickerPunctuation(body[at+1]):
			at++
		}
	}
	return 0
}

func pickerPunctuation(b byte) bool {
	return '!' <= b && b <= '/' || ':' <= b && b <= '@' || '[' <= b && b <= '`' || '{' <= b && b <= '~'
}

func LocateSpan(raw string, origins Origins, bounded bool) (Ref, bool) {
	if rest, dispatch := strings.CutPrefix(raw, "dispatch://"); dispatch {
		ref, ok := parseDispatch(rest)
		return ref, ok && (!bounded || InBound(ref))
	}
	if ref, ok := parseServer(raw, origins); ok {
		if bounded {
			ref, ok = pageInBound(ref)
		}
		if ok {
			return ref, true
		}
	}
	return Ref{Kind: "url", ID: raw}, true
}

func pageInBound(ref Ref) (Ref, bool) {
	if InBound(ref) {
		return ref, true
	}
	if ref.Kind != "block" {
		return Ref{}, false
	}
	ref.Kind, ref.Block = "artifact", ""
	if ref.Item != "" {
		ref.Kind, ref.Item = ref.Item, ""
	}
	return ref, targetFits(ref)
}

func SpanReference(body string, start, end int) string {
	raw := body[start:end]
	if strings.HasSuffix(body[:start], "](") {
		raw = linkAddress(raw)
	}
	return trimReference(raw)
}

func linkAddress(raw string) string {
	depth := 0
	for at := range len(raw) {
		switch raw[at] {
		case '(':
			depth++
		case ')':
			if depth == 0 {
				return raw[:at]
			}
			depth--
		}
	}
	return raw
}

func trimReference(raw string) string {
	opened, closed := countIn(raw, "("), countIn(raw, ")")
	end, walked := len(raw), 0
walk:
	for ; end > 0; end-- {
		walked++
		switch raw[end-1] {
		case '.', ',', ';', ':', '!', '?', '*', '_', '~':
		case ')':
			if opened >= closed {
				break walk
			}
			closed--
		default:
			break walk
		}
	}
	trimmedBytes.Add(uint64(walked))
	return raw[:end]
}

func countIn(s, substr string) int {
	trimmedBytes.Add(uint64(len(s)))
	return strings.Count(s, substr)
}

var trimmedBytes atomic.Uint64

func trimWork() uint64 { return trimmedBytes.Load() }

func ReferenceAt(body string, offset int) string {
	span := referencePattern.FindStringIndex(body[offset:])
	if span == nil || span[0] != 0 {
		return ""
	}
	return SpanReference(body, offset, offset+span[1])
}

func DispatchSpans(value string) [][2]int {
	if !strings.Contains(value, "dispatch://") {
		return nil
	}
	var spans [][2]int
	for _, span := range referencePattern.FindAllStringIndex(value, -1) {
		if strings.HasPrefix(value[span[0]:span[1]], "dispatch://") {
			spans = append(spans, [2]int{span[0], span[0] + len(SpanReference(value, span[0], span[1]))})
		}
	}
	return spans
}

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
	if !projectKeyPattern.MatchString(key) || !found {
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
		if id, ok := itemSegment(parts[2]); ok {
			return Ref{Kind: parts[1], Project: key, ID: id, Document: slug}, true
		}
	}
	return Ref{}, false
}

func (r Ref) IsParty() bool {
	return r.Kind == "session" || r.Kind == "role" || r.Kind == "person"
}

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

const MaxBlockIDBytes = 256

const MaxTargetBytes = 2048

func TargetID(ref Ref) string {
	switch ref.Kind {
	case "artifact":
		if ref.Session != "" {
			return "agent/" + ref.Session + "/" + ref.ID
		}
		key := ref.IssueKey
		if key == "" {
			key = ref.Project
		}
		return key + "/" + ref.ID
	case "component":
		return ref.Project + "/" + ref.ID
	case "block":
		if ref.Item != "" {
			return ref.Item + "/" + ref.ID + "#" + ref.Block
		}
		document := ref
		document.Kind, document.Block, document.Pin = "artifact", "", 0
		return TargetID(document) + "#" + ref.Block
	}
	return ref.ID
}

func targetFits(ref Ref) bool {
	return len(TargetID(ref)) <= MaxTargetBytes
}

func InBound(ref Ref) bool {
	return len(ref.Block) <= MaxBlockIDBytes && targetFits(ref)
}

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
		case len(parts) == 3 && parts[2] == "spec":
			return documentPage(Ref{Kind: "artifact", IssueKey: key, ID: "spec"}, query, "v", value)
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
		!projectKeyPattern.MatchString(parts[1]) {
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

func documentPage(document Ref, query url.Values, versionParam string, page *url.URL) (Ref, bool) {
	ref, ok := documentItem(document, query)
	if !ok || ref.Kind != "artifact" || query.Get(versionParam) != "" {
		return ref, ok
	}
	return pageBlock(ref, page), true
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
