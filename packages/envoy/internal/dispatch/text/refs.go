package text

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/contracts/keyshape"
)

//carry:part refs_extract.go

var issueKeyPattern = regexp.MustCompile(`^` + keyshape.IssueKeyShape + `$`)
var issueKeyPrefixPattern = regexp.MustCompile(`^` + keyshape.IssueKeyShape)

// IsIssueKey reports whether key is a whole issue key as Dispatch writes one.
func IsIssueKey(key string) bool { return issueKeyPattern.MatchString(key) }

func IssueKeyPrefix(s string) int {
	return len(issueKeyPrefixPattern.FindString(s))
}

var projectKeyPattern = regexp.MustCompile(keyshape.ProjectKeyPattern)

func IsProjectKey(key string) bool { return projectKeyPattern.MatchString(key) }

var artifactSlugPattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// versionPattern is a document version as a reference writes one: a positive decimal, with no sign
// and no leading zero.
var versionPattern = regexp.MustCompile(`^[1-9][0-9]*$`)

// The kinds of node a reference names by the node's own id in the store, with no issue key or
// project in the address (graphstore.KindInteraction and the kinds beside it). An interaction,
// a lens, a risk, a constraint, a requirement or a check of a conversation tree and a recorded
// result are `dispatch://<kind>/<uuid>`, the uuid as the store writes it (storeUUIDPattern). A
// standing node's location is a part_of tuple, so a move changes no address; a requirement's and a
// check's issue is its of_issue tuple; a result's location is recorded in check_results instead. A lens kind is
// `dispatch://lens_kind/<slug>`, its slug as an artifact's is written. A finding of a lens
// is a block of the lens, `dispatch://lens/<uuid>#b-<block id>` (parseBlock). The dashboard's
// twin is storeAddressReference in `web/src/features/refs/store-address.ts`, which
// text-references.ts and the composer read text through.
var uuidAddressedKinds = []string{"interaction", "lens", "risk", "constraint", "requirement", "check", "result"}

const lensKindAddressed = "lens_kind"

// storeUUIDPattern is a uuid as the store writes one, uuid.UUID.String's spelling: lowercase hex
// in five hyphenated groups. No other spelling names a node of those kinds, since the store keys
// each by this one.
var storeUUIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ComponentIDPattern is the component id charset (a lowercase slug), the regexp
// IsComponentID matches; the architecture importer quotes it in its file-name error.
const ComponentIDPattern = `^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`

var componentIDPattern = regexp.MustCompile(ComponentIDPattern)

// roleTokenPattern is a role as a reference names one, `dispatch://role/<token>`: the charset a
// `role:<token>` delivery route is written in (model.ParseRoute).
var roleTokenPattern = regexp.MustCompile(`^[a-z0-9-]+$`)

// personLoginPattern is a person as a reference names one, `dispatch://person/<login>`: their
// email lowercased, the stored form of a login (model.CanonicalLogin) and the form a person's
// owner tag is written in (policy.ValidPersonOwner). A login written any other way - with an
// upper-case letter, or without a domain - is no login Dispatch holds, so it names nobody.
var personLoginPattern = regexp.MustCompile(`^[a-z0-9._%+'-]+@[a-z0-9-]+(\.[a-z0-9-]+)+$`)

// IsPersonLogin reports whether login is a bare canonical Dispatch person login.
func IsPersonLogin(login string) bool { return personLoginPattern.MatchString(login) }

func hasControl(value string) bool {
	return strings.ContainsFunc(value, unicode.IsControl)
}

// IsComponentID reports whether value is a component id: a lowercase slug of
// [a-z0-9] with single-character-bounded hyphens, such as web or dispatch-server.
func IsComponentID(value string) bool {
	return componentIDPattern.MatchString(value)
}

// IsSessionID reports whether value can own an artifact: an Envoy session id as the Agents page
// shows it, which a reference carries as written. It is not empty and holds no `/`, `?` or `#`,
// no whitespace or control character, and none of the characters that end a reference in text
// (referenceEnd), so every owner the API accepts is one a reference can name.
func IsSessionID(value string) bool {
	return value != "" && !strings.ContainsFunc(value, func(r rune) bool {
		return strings.ContainsRune(`/?#<>"'`+"`"+`[]|`, r) || r == '\ufeff' ||
			unicode.IsSpace(r) || unicode.Is(unicode.Z, r) || unicode.IsControl(r)
	})
}

// Ref is a parsed Dispatch target. ID is the issue key for issue references,
// an artifact slug for artifacts, the item identifier for asks and comments, the
// component id for components, the uuid of an interaction, a lens, a risk, a constraint, a
// requirement, a check or a result, the
// slug of a lens kind, and the party's own name - a session id, a role token or a login - for
// the three parties (Kind "session", "role" and "person"), which name a reader rather than a
// record and are the kinds the graph stores nothing for (refs.TargetOf). Project is set instead
// of IssueKey for unlinked project-document references and for components, and Session instead
// of both for an artifact an agent's conversation owns (`agent/<session id>/artifact/<slug>`);
// none of the three is set for the kinds a reference names by their store id alone.
// Document is the slug of the project document an ask or a comment is written on
// (`dispatch://<PROJECT>/artifact/<slug>/ask/<id>`, and the dashboard address of the same item),
// the owner such an item has in place of an issue; it is empty for every other reference,
// an item of an issue's document included, since that item's reference names the issue alone.
// A block (Kind "block") carries the block's id as written in Block, and in Pin the version or
// revision a pinned reference (`@v<N>` after the fragment) names, or 0. A block of a document
// carries its document's fields; a block of an ask, a comment or a message, or a finding of a
// lens, carries the item's kind in Item and the item's fields, its id in ID.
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

//carry:part refs_extract.go

// ParseRef reads value, the one reference a request names - an API route's `?to=` or `?from=`, or
// a block-links document - by the grammar ExtractAt reads text by, without the bounds: they decide
// only which references text indexes, so a node whatever the length of its name, and a block
// whatever the length of its id, is read by its own reference (a block no index keys is simply
// no node). value names a reference when it starts with one and holds no other, as ExtractAt would
// find it in text; an external URL or a dashboard URL that names no page is none. It answers a
// Ref and never the code fact: a request parameter is no markdown, and the one reference it
// names starts at its first byte, which every code context would have taken for a fence, an
// indent or a backtick.
func ParseRef(value string, origins Origins) (Ref, bool) {
	located := extractAt(value, origins, false)
	if len(located) != 1 || located[0].Offset != 0 || located[0].Kind == "url" {
		return Ref{}, false
	}
	return located[0].Ref, true
}

//carry:part refs_extract.go

//carry:part refs_address.go

// IsParty reports whether the reference names a party rather than a record: an agent's session,
// a role or a person, the three kinds parseDispatch reads out of `agent/<session id>`,
// `role/<token>` and `person/<login>`. A party is a reader, so the graph keys no node for one
// (refs.TargetOf) and a comment's delivering parties are read out of these alone
// (api.commentPartiesOf). Its twin on the web is isPartyRoute in `party-references.ts`.
func (r Ref) IsParty() bool {
	return r.Kind == "session" || r.Kind == "role" || r.Kind == "person"
}

//carry:part refs_address.go

// MaxBlockIDBytes bounds a block id, decoded, in UTF-8 bytes. The reference graph keys a block by
// it in B-tree keys - document_blocks', document_block_texts' and block_refs' primary keys, and a
// reference's refs.to_id - and a Postgres B-tree key holds at most 2704 bytes, so an unbounded id
// fails every write that indexes it. (A block's node id `<ref_key>#<block id>` holds the
// document's unbounded ref_key too, so it is hash indexed, never a B-tree key.) Text citing a
// longer id cites nothing (InBound), and the index makes no node of a block carrying one
// (refs.PlanBlocks). It decides only which blocks the graph keys: a block whose id is longer is
// written, stored, read and rendered as any other, and a request naming it (ParseRef) finds no
// node. Its twin is MAX_BLOCK_ID_BYTES in @legion/contracts.
const MaxBlockIDBytes = 256

// MaxTargetBytes bounds a reference's target id in text, in bytes: TargetID, which refs.to_id and
// block_refs.to_id store in B-tree keys (refs_pkey, refs_to, block_refs_pkey, block_refs_to_source)
// of at most 2704 bytes. The grammar bounds no part of that id but a project key, and text no part
// but a block id (MaxBlockIDBytes), so text citing a target whose id is past this cites nothing
// (InBound): ExtractAt finds no reference there, and a live document page whose fragment names a
// block past it names the document. The bound decides only what text indexes: data stored under
// a longer name - a document whose ref_key is longer - is read and written all the same, and a
// request naming it reads it (ParseRef). At the bound the widest of those keys, block_refs_pkey
// with a citing block id of MaxBlockIDBytes, is about 2360 bytes, block_refs_to_source with the
// citing document's uuid as text about 2130, and refs_pkey with a uuid source and a `component`
// target about 2120. Its twin is MAX_REFERENCE_TARGET_BYTES in @legion/contracts.
const MaxTargetBytes = 2048

// TargetID is the durable id the reference graph stores an edge to ref under, refs.to_id and
// block_refs.to_id: an issue's key; a document's ref_key, `<issue key or project>/<slug>` (`spec`
// for an issue's spec) or `agent/<session id>/<slug>`; a document block's `<document's
// ref_key>#<block id>`; an ask's, a comment's or a message's block's `<item kind>/<item id>#<block
// id>` (`comment/<uuid>#b2`, a lowercase kind no issue key, project or `agent/` can be), and a
// finding's `lens/<uuid>#<block id>` the same way; a component's `<project>/<id>` node address;
// an ask's, a comment's or a message's id; and the uuid of an interaction, a lens, a risk, a
// constraint, a requirement, a check or a result and the slug of a lens kind, each the id the
// store keys that node by. A document's
// version and a block's pin are not part of it: a pinned and an unpinned reference to one block
// are one target. A party's id is its own name, and the graph stores no edge under it
// (refs.TargetOf): it is read only to hold a party reference to the same bound as any other
// (targetFits).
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

// InBound reports whether ref fits the bounds the index keys: its block id at most
// MaxBlockIDBytes and its whole target id at most MaxTargetBytes. Text that cites a reference
// past them cites nothing.
func InBound(ref Ref) bool {
	return len(ref.Block) <= MaxBlockIDBytes && targetFits(ref)
}

//carry:part refs_address.go

//carry:part refs_page.go
