// Dispatch-blocks is the skill-scenario rig's one reading of Dispatch's parser: what Dispatch
// answers a read of a document's blocks, a write of a document's text and an edit of a document,
// computed by Dispatch's own functions, for the Dispatch replay stand-in (replay-writes.ts). It
// belongs to no module: dispatch-blocks.ts builds it with `go build -overlay` as a main inside a
// checkout's packages/envoy, the one place Dispatch's internal packages can be imported from, with
// files of its own added to the docs, api and pmdoc packages (dispatch-blocks-docs.go, the form of
// the docs glue whose names the checkout's docs package declares,
// dispatch-blocks-docs-with-renderings.go or dispatch-blocks-docs-without-renderings.go,
// dispatch-blocks-docs-anchor.go, the form of the version-blocks glue the checkout's declaration
// of VersionBlocks chooses, dispatch-blocks-docs-with-version-blocks.go,
// dispatch-blocks-docs-with-stamped-version-blocks.go or
// dispatch-blocks-docs-without-version-blocks.go, the form of the ask-state glue the checkout's
// declarations of setAskServerAttributes, keptAskState and servedAskTree choose,
// dispatch-blocks-docs-with-ask-attributes.go or dispatch-blocks-docs-with-node-asks.go, and the
// declared docs glues listed in CHOSEN_GLUES in dispatch-blocks-glue.ts, including the renderer
// stamp glue whose forms follow docs' rendererVersionOf and RendererVersionFor and pmdoc's
// renderer declarations;
// dispatch-blocks-api.go, the form of the glue that calls writeHandlerError as the checkout
// declares it, dispatch-blocks-api-with-request.go or dispatch-blocks-api-without-request.go, the
// form of the role-name glue the checkout's declaration of fileUnderRoleNameRefusal chooses,
// dispatch-blocks-api-with-role-name.go or dispatch-blocks-api-without-role-name.go, the form of
// the upload-precondition glue its declaration of artifactUploadInput's precondition chooses,
// dispatch-blocks-api-with-upload-precondition.go or
// dispatch-blocks-api-without-upload-precondition.go, the form of the input glue its
// declarations of the write routes' input types choose,
// dispatch-blocks-api-with-input-types.go or dispatch-blocks-api-without-input-types.go, the form
// of the JSON-body glue its declarations of decodeJSONBody and replaceFieldsRefusal choose,
// dispatch-blocks-api-with-json-body.go or dispatch-blocks-api-without-json-body.go, the form of
// the blank-upload glue its declarations of createRoleNameRefusal and
// blankWriteToADocumentThatExists choose, dispatch-blocks-api-with-blank-refusals.go or
// dispatch-blocks-api-without-blank-refusals.go, and the form of the document-text glue its
// declaration of documentTextRefusal chooses, dispatch-blocks-api-with-document-text.go or
// dispatch-blocks-api-without-document-text.go; and the form of the schema glue the checkout's
// pmdoc declaration of Install chooses, dispatch-blocks-pmdoc-with-install.go or
// dispatch-blocks-pmdoc-without-install.go, the form of the block-id glue its declarations of
// Attrs and of Node's ID and SetID choose, dispatch-blocks-pmdoc-with-attribute-map.go or
// dispatch-blocks-pmdoc-with-attribute-struct.go, through which every read and write of a node's
// block id here goes, and the form of the fork-copy glue its declaration of UpdateHolding
// chooses, dispatch-blocks-pmdoc-with-update-holding.go or
// dispatch-blocks-pmdoc-without-update-holding.go, through which the anchor copies a held tree
// into its fork), which reach the steps those packages keep unexported.
// One program serves each checkout's version of those packages: the replay of a case builds it at
// the commit production Dispatch served at the case's time, the commit the case's block schema is
// staged from, else at the case's commit.
//
// Each command but `schema` and `built` reads one JSON object on stdin and prints one on stdout.
// Every such request names `schema`, the block schema the case's bundle holds (the answer of GET
// /api/v1/schema/blocks), which is installed first (pmdoc.SkillScenariosInstall, the schema glue's
// form: pmdoc.Install, or nothing at a commit that installs no schema and reads by the one its
// build embeds), and a request that names none is refused: dispatch-blocks.ts sends it on every
// call (DispatchParser), so no call runs under the schema the build embeds for want of one. A
// document the stand-in holds is `{markdown, ids, asks}`: its stored text, its block ids in
// document order (heldTree), and the ask entries its last text answer carried for the next write
// (textAnswer): every captured ask entry, by its block id, whether or not the text still holds its
// block.
// A command answers `{text}`, the document it leaves (heldText): its markdown, its ids, its
// blocks, each block as GET /api/v1/artifacts/{id}/blocks lists it before it writes onto it what
// the document's rows say of it (docs.SkillScenariosBlocks), at any depth, with its markdown and,
// for a table, the blocks it holds, the renderer stamp a version storing that text takes
// (rendererVersion), and the block pointers pmdoc.CheckBlockPointers checks
// (pointersOf); or `{refusal}`, the status and the body Dispatch's route answers
// (api.SkillScenariosRefusal).
//
//	blocks   {schema, markdown, ids, listed, asks}: the blocks of markdown, a stored text, read as
//	         Dispatch reads a stored version (pmdoc.ParseRendering), each block named by ids where
//	         given, else by the block of listed that stands where it stands, a table's rows and
//	         cells by that block's rows (nameAs), else by its typed block's id, else by a new id;
//	         then asks restored by the checkout's docs glue
//	seed     {schema, markdown}: a new document's text, a filing's spec or an upload naming a new
//	         document, as Dispatch seeds it (docs.SkillScenariosSeed)
//	replace  {schema, document, markdown}: an upload over the held document
//	         (SkillScenariosReplace), or, with no document, over one whose text the stand-in does
//	         not hold, which the most permissive replacement answers (docs.SkillScenariosReplacement)
//	body     {route, body}: the read of body by route, a write route the stand-in answers that
//	         takes a JSON body, named by its method and pattern, into its own input type with its
//	         own reader (SkillScenariosReadBody): `{}`, or `{refusal}`, each with `untyped: true`
//	         where the input glue's form read it into a map of its members, at a commit that
//	         names no input type of route
//	upload   {contentType, bodyBytes, query}: POST /api/v1/issues/{key}/artifacts' read of an
//	         upload before it stores it (api.SkillScenariosReadUpload): `{upload}`, the fields its
//	         reader leaves, what artifactKind stores them as and the route's refusal of their text
//	         after it, or `{refusal}`, each with `multipart: true` where the multipart reader read
//	         it; bytes are base64
//	ops      {body}: POST /api/v1/artifacts/{id}/edits' read of its body, which comes before its
//	         read of the document (SkillScenariosEditInput): `{ops}`, the name of each operation, in
//	         order, or `{refusal}`, each with `untyped: true` as `body` gives it
//	edit     {schema, document, body, tokens}: POST /api/v1/artifacts/{id}/edits with body over
//	         the held document, its precondition checked against tokens, the stand-in's own tokens
//	         of the document and of each block, which also answers `applied`, `changed`,
//	         `unchanged` and, where the checkout's route answers them, `written` and
//	         `unguarded_blocks` (docs.SkillScenariosWritten, SkillScenariosUnguardedBlocks), as
//	         the route does (SkillScenariosEditInput, SkillScenariosEdit)
//	anchor   {schema, document, quote, occurrence, id, actor}: a comment's quote marked on a fork
//	         of the held tree, as MarkQuote does (docs.SkillScenariosAnchor): {quote, block_id},
//	         the covered text and the containing block's id, or null across top-level blocks
//	position {schema, document, anchor}: the position GET /api/v1/comments/{id} gives anchor's
//	         block in the held document, its anchored document's live text, by that read's own
//	         step (api.SkillScenariosAnchorPosition, anchorBlock): `{position}`, with
//	         `anchor_block` or `anchor_block_error` as anchorBlock answers them, or neither
//	round-trip {schema, route, body}: one of Dispatch's two round trips, POST
//	         /api/v1/markdown/round-trip or POST /api/v1/markdown/file-round-trip as route, given
//	         body, answered by the route's own handler (api.SkillScenariosRoundTrip): `{response}`,
//	         the status, the headers and the body it answers, a refusal of the text among them
//	version-blocks {schema, markdown, rendererVersion}: GET /api/v1/artifacts/{id}/versions/{number}?blocks=true
//	         of a version that stores markdown, stamped rendererVersion or unstamped where null,
//	         read through docs.SkillScenariosVersionBlocks: `{version}`, the rendering and its
//	         renderer stamp and typed blocks, `[]` where it holds none; `{refusal}`; or `{}`
//	         where the checkout's route reads no `blocks` parameter
//	event-query {schema, query}: GET /api/v1/issues/{key}/events' read of query, its raw query
//	         (api.SkillScenariosEventQuery): `{}`, or `{refusal}`
//	ask-state {schema, query}: GET /api/v1/issues/{key}/asks' read of the state it lists by from
//	         query, its raw query (api.SkillScenariosAskState): `{state}`, or `{refusal}`
//	kind-mismatch {schema, name, artifact, kind}: the upload's artifactKindMismatch refusal
//	file-precondition {schema}: uploadArtifactFor's ErrInvalidPrecondition of an upload stored as
//	         a file or image that names a precondition, answered through writeHandlerError
//	create-role-name {schema, name, slug, role}: the upload's createRoleNameRefusal, of a create
//	         with no content under name whose minted slug is the slug of the issue's role document
//	         (api.SkillScenariosCreateRoleName, the blank-upload glue's form): `{refusal}`, or `{}`
//	         where it refuses nothing, as at a checkout that declares no such refusal
//	blank-write {schema, name, artifact}: the upload's blankWriteToADocumentThatExists, of a write
//	         with no content under name, which names artifact (api.SkillScenariosBlankWrite, the
//	         blank-upload glue's form): `{refusal}`, or `{}` where it refuses nothing
//	document-role {schema, issue, kind, slug}: the role a document of kind at slug on issue takes
//	         (api.SkillScenariosDocumentRole, documentRole): `{role}`, or `{}` where it takes none
//	role-name {schema, issue, kind, name, found, minted}: the upload's refusal of a file or an
//	         image (kind) under name on issue where the slug it lands on is a role document's,
//	         found the artifact the name or the slug finds, or null, and minted the slug a new
//	         artifact takes (api.SkillScenariosRoleNameRefusal, the role-name glue's form):
//	         `{refusal}`, or `{}` where it refuses nothing, as at a checkout that declares no
//	         fileUnderRoleNameRefusal
//	check-rule {schema}: whether the checkout's writes hold a check block's own attributes to a
//	         rule (docs.SkillScenariosCheckBlockRule, the layout glue's form): `{checkRule: true}`
//	         where it declares refuseCICheckBlocks, else `{}`
//	schema   prints the block schema the build embeds, as GET /api/v1/schema/blocks answers it
//	         (pmdoc.SchemaJSON)
//	built    prints {commit, glue, docsGlue, declares}: the served commit, the glue forms and
//	         the api and model declarations of that checkout (stamped by dispatch-blocks.ts)
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

const usage = "usage: dispatch-blocks blocks | seed | replace | body | upload | ops | edit | anchor | position | round-trip | version-blocks | event-query | ask-state | kind-mismatch | file-precondition | create-role-name | blank-write | document-role | role-name | check-rule < request.json | schema | built"

// builtFrom is the commit of the checkout the program was built in, which dispatch-blocks.ts
// stamps with -ldflags -X.
var builtFrom string

// What the served api and model packages declare, stamped by dispatch-blocks.ts with -ldflags -X.
var fileUnderRoleNameRefusal, specWriter, roleFileConversion, filePreconditionRefusal, fileVersionTokens, uploadPrecondition, approvalCarriesVersion string

type declarations struct {
	FileUnderRoleNameRefusal bool `json:"fileUnderRoleNameRefusal"`
	SpecWriter               bool `json:"specWriter"`
	RoleFileConversion       bool `json:"roleFileConversion"`
	FilePreconditionRefusal  bool `json:"filePreconditionRefusal"`
	FileVersionTokens        bool `json:"fileVersionTokens"`
	UploadPrecondition       bool `json:"uploadPrecondition"`
	ApprovalCarriesVersion   bool `json:"approvalCarriesVersion"`
}

// request is every command's input; each command reads the members its line in the header names.
type request struct {
	Schema      json.RawMessage           `json:"schema"`
	Markdown    string                    `json:"markdown"`
	Renderer    *int                      `json:"rendererVersion"`
	IDs         []string                  `json:"ids"`
	Listed      []listedBlock             `json:"listed"`
	Asks        []docs.SkillScenariosAsk  `json:"asks"`
	Document    *document                 `json:"document"`
	Body        string                    `json:"body"`
	BodyBytes   []byte                    `json:"bodyBytes"`
	ContentType string                    `json:"contentType"`
	Route       string                    `json:"route"`
	Tokens      docs.SkillScenariosTokens `json:"tokens"`
	Quote       string                    `json:"quote"`
	Occurrence  *int                      `json:"occurrence"`
	ID          string                    `json:"id"`
	Actor       model.Actor               `json:"actor"`
	Anchor      *model.Anchor             `json:"anchor"`
	Name        string                    `json:"name"`
	Kind        string                    `json:"kind"`
	Artifact    model.Artifact            `json:"artifact"`
	Issue       string                    `json:"issue"`
	Found       *model.Artifact           `json:"found"`
	Minted      string                    `json:"minted"`
	Slug        string                    `json:"slug"`
	Role        string                    `json:"role"`
	Query       string                    `json:"query"`
}

// document is a document the stand-in holds: its stored text, its block ids in document order,
// and the ask entries it carries (textAnswer), which an upload's parse does not hold in the new
// tree.
type document struct {
	Markdown string                   `json:"markdown"`
	IDs      []string                 `json:"ids"`
	Asks     []docs.SkillScenariosAsk `json:"asks"`
}

// listedBlock is a block of a captured read of a document's blocks, as far as blocks names it: its
// id, its type, its range and, for a table, its rows and cells as that read lists them under it.
type listedBlock struct {
	ID    string            `json:"id"`
	Type  string            `json:"type"`
	From  int               `json:"from"`
	To    int               `json:"to"`
	Table *model.BlockTable `json:"table"`
}

// block is one block of a text: what GET /api/v1/artifacts/{id}/blocks lists of it before it
// writes onto it what the document's rows say of it (its id, its type, its range of the text's
// bytes, a typed block's attributes and a table's rows), the markdown in that range, and the ids
// of the blocks a table holds, whose anchored comments and asks the route counts as the table's.
type block struct {
	ID          string                      `json:"id"`
	Type        string                      `json:"type"`
	From        int                         `json:"from"`
	To          int                         `json:"to"`
	Markdown    string                      `json:"markdown"`
	Attributes  []model.BlockAttributeValue `json:"attributes,omitempty"`
	Table       *model.BlockTable           `json:"table,omitempty"`
	Descendants []string                    `json:"descendants,omitempty"`
}

// text is a text a command leaves (heldText, textAnswer): Asks are the ask entries the next write
// over it carries, and TextAsks the text route's asks member, where the checkout's route answers
// one. Renderer is the stamp this build gives a version storing the rendered tree's text,
// nil for a build that stamps no versions.
type text struct {
	Markdown string                   `json:"markdown"`
	Renderer *int                     `json:"rendererVersion"`
	IDs      []string                 `json:"ids"`
	Blocks   []block                  `json:"blocks"`
	Pointers []pointer                `json:"pointers"`
	Asks     []docs.SkillScenariosAsk `json:"asks,omitempty"`
	TextAsks []docs.SkillScenariosAsk `json:"textAsks,omitempty"`
	Read     *rendering               `json:"read,omitempty"`
}

// rendering is the text route's rendering where it differs from the stored tree.
type rendering struct {
	Markdown string  `json:"markdown"`
	Blocks   []block `json:"blocks"`
}

// pointer is one block pointer of a text that pmdoc.CheckBlockPointers checks: one
// pmdoc.BlockPointers lists whose attribute names targets. It carries the id and the type of the
// typed block holding it, the attribute, the reference as written, the attribute's targets and
// scope, and the block the reference names: its issue's key or its project's, its document's
// slug ("spec" for an issue's primary document) and the block's id; or, for a block of an ask, a
// comment or a message, that item's kind (item) and id (document).
type pointer struct {
	Block     string   `json:"block"`
	Type      string   `json:"type"`
	Attribute string   `json:"attribute"`
	Ref       string   `json:"ref"`
	Targets   []string `json:"targets"`
	Scope     string   `json:"scope,omitempty"`
	Issue     string   `json:"issue,omitempty"`
	Project   string   `json:"project,omitempty"`
	Item      string   `json:"item,omitempty"`
	Document  string   `json:"document"`
	Target    string   `json:"target"`
}

type refusal struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
}

// response is an HTTP answer as a route's own handler writes it: its status, each header it sets
// with its first value, and its body.
type response struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

type anchorAnswer struct {
	Quote   string  `json:"quote"`
	BlockID *string `json:"block_id"`
}

// versionRead is what GET /api/v1/artifacts/{id}/versions/{number}?blocks=true answers of a
// version beside its row: the rendering of its text, that rendering's renderer stamp, which is
// nil where the build stamps none, and its typed blocks whose ranges index it, [] where none.
type versionRead struct {
	Markdown string                `json:"markdown"`
	Renderer *int                  `json:"rendererVersion"`
	Blocks   []model.ArtifactBlock `json:"blocks"`
}

type answer struct {
	Upload *api.SkillScenariosUpload `json:"upload,omitempty"`
	*anchorAnswer
	Text            *text                         `json:"text,omitempty"`
	Refusal         *refusal                      `json:"refusal,omitempty"`
	Ops             []string                      `json:"ops,omitempty"`
	Applied         *int                          `json:"applied,omitempty"`
	Changed         *bool                         `json:"changed,omitempty"`
	Unchanged       []int                         `json:"unchanged,omitempty"`
	Written         *string                       `json:"written,omitempty"`
	UnguardedBlocks []model.EditBlockPrecondition `json:"unguarded_blocks,omitempty"`
	Response        *response                     `json:"response,omitempty"`
	Position        *model.AnchorPosition         `json:"position,omitempty"`
	Role            *string                       `json:"role,omitempty"`
	State           *string                       `json:"state,omitempty"`
	Version         *versionRead                  `json:"version,omitempty"`
	Untyped         bool                          `json:"untyped,omitempty"`
	Multipart       bool                          `json:"multipart,omitempty"`
	CheckRule       bool                          `json:"checkRule,omitempty"`
}

func main() {
	args := os.Args[1:]
	if len(args) == 1 && args[0] == "built" {
		if builtFrom == "" {
			fmt.Fprintln(os.Stderr, "dispatch-blocks built: the program was built with no commit")
			os.Exit(1)
		}
		if err := json.NewEncoder(os.Stdout).Encode(struct {
			Commit   string       `json:"commit"`
			Glue     string       `json:"glue"`
			DocsGlue string       `json:"docsGlue"`
			Declares declarations `json:"declares"`
		}{
			Commit: builtFrom, Glue: api.SkillScenariosGlue, DocsGlue: docs.SkillScenariosDocsGlue,
			Declares: declarations{
				FileUnderRoleNameRefusal: fileUnderRoleNameRefusal == "true",
				SpecWriter:               specWriter == "true",
				RoleFileConversion:       roleFileConversion == "true",
				FilePreconditionRefusal:  filePreconditionRefusal == "true",
				FileVersionTokens:        fileVersionTokens == "true",
				UploadPrecondition:       uploadPrecondition == "true",
				ApprovalCarriesVersion:   approvalCarriesVersion == "true",
			},
		}); err != nil {
			fmt.Fprintf(os.Stderr, "dispatch-blocks built: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(args) == 1 && args[0] == "schema" {
		os.Stdout.Write(pmdoc.SchemaJSON())
		return
	}
	commands := map[string]func(request) (answer, error){
		"blocks": blocks, "seed": seed, "replace": replace, "body": readBody, "ops": ops, "edit": edit,
		"anchor": anchor, "position": position, "round-trip": roundTrip,
		"version-blocks": versionBlocks, "event-query": eventQuery, "ask-state": askState,
		"kind-mismatch": kindMismatch, "create-role-name": createRoleName, "blank-write": blankWrite,
		"document-role": documentRole, "role-name": roleName, "file-precondition": filePrecondition,
		"check-rule": checkRule, "upload": readUpload,
	}
	command, known := commands[firstOf(args)]
	if len(args) != 1 || !known {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	out, err := run(command)
	if err != nil {
		fmt.Fprintf(os.Stderr, "dispatch-blocks %s: %v\n", args[0], err)
		os.Exit(1)
	}
	os.Stdout.Write(append(out, '\n'))
}

func firstOf(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

func run(command func(request) (answer, error)) ([]byte, error) {
	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		return nil, err
	}
	var req request
	if err := json.Unmarshal(input, &req); err != nil {
		return nil, fmt.Errorf("read the request: %w", err)
	}
	if len(req.Schema) == 0 {
		return nil, errors.New("the request names no block schema, the case's, which every call installs")
	}
	var schema pmdoc.BlockSchema
	if err := json.Unmarshal(req.Schema, &schema); err != nil {
		return nil, fmt.Errorf("read the case's block schema: %w", err)
	}
	if err := pmdoc.SkillScenariosInstall(schema); err != nil {
		return nil, fmt.Errorf("install the case's block schema: %w", err)
	}
	result, err := command(req)
	if err != nil {
		return nil, err
	}
	return json.Marshal(result)
}

// refused is Dispatch's answer of err, the refusal of a write or of a read of a text.
func refused(err error) answer {
	status, body := api.SkillScenariosRefusal(err)
	return answer{Refusal: &refusal{Status: status, Body: body}}
}

// blockNodes is each node of tree that carries a block id, in document order: every block, at
// any depth, which a parse stamps (pmdoc.EnsureBlockIDs).
func blockNodes(tree *pmdoc.Node) []*pmdoc.Node {
	var nodes []*pmdoc.Node
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if pmdoc.SkillScenariosBlockID(node) != "" && node.Type != "doc" {
			nodes = append(nodes, node)
		}
		return true
	})
	return nodes
}

// heldText is the text tree leaves: its rendering, the markdown Dispatch stores, its block ids in
// document order, its blocks as GET /api/v1/artifacts/{id}/blocks lists them, placed in that
// rendering, before it writes onto each what the document's rows say of it
// (docs.SkillScenariosBlocks), its block pointers (pointersOf), and the text route's rendering
// where it differs from that one, with its blocks placed in it (Read,
// docs.SkillScenariosServedBlocks), and the stamp a version storing that text takes.
func heldText(tree *pmdoc.Node) (*text, error) {
	markdown, listed, err := docs.SkillScenariosBlocks(tree)
	if err != nil {
		return nil, fmt.Errorf("render the document: %w", err)
	}
	nodes := blockNodes(tree)
	ids := make([]string, len(nodes))
	for index, node := range nodes {
		ids[index] = pmdoc.SkillScenariosBlockID(node)
	}
	held := &text{
		Markdown: markdown, IDs: ids, Blocks: renderedBlocks(markdown, listed), Pointers: pointersOf(tree),
		Renderer: docs.SkillScenariosRendererVersion(tree),
	}
	served, blocks, changed, err := docs.SkillScenariosServedBlocks(tree)
	if err != nil {
		return nil, fmt.Errorf("render the served text: %w", err)
	}
	if changed {
		held.Read = &rendering{Markdown: served, Blocks: renderedBlocks(served, blocks)}
	}
	return held, nil
}

// renderedBlocks adds each block's markdown to Dispatch's listing of one rendering.
func renderedBlocks(markdown string, listed []model.ArtifactBlock) []block {
	blocks := make([]block, len(listed))
	for index, entry := range listed {
		blocks[index] = block{
			ID: entry.ID, Type: entry.Type, From: entry.From, To: entry.To,
			Markdown: markdown[entry.From:entry.To], Attributes: entry.Attributes,
			Table: entry.Table, Descendants: entry.DescendantIDs,
		}
	}
	return blocks
}

// pointersOf is each block pointer of tree that pmdoc.CheckBlockPointers checks, in document
// order: each pmdoc.BlockPointers lists whose attribute names targets.
func pointersOf(tree *pmdoc.Node) []pointer {
	pointers := []pointer{}
	for _, held := range pmdoc.BlockPointers(tree) {
		if len(held.Targets) == 0 {
			continue
		}
		pointers = append(pointers, pointer{
			Block: held.Block, Type: held.BlockType, Attribute: held.Attribute, Ref: held.Ref,
			Targets: held.Targets, Scope: string(held.Scope),
			Issue: held.Target.IssueKey, Project: held.Target.Project, Item: held.Target.Item,
			Document: held.Target.ID, Target: held.Target.Block,
		})
	}
	return pointers
}

// heldTree is the tree of held, a document the stand-in holds: its stored text read as Dispatch
// reads a stored version, each block given the id held names for it. Its text is a rendering this
// program made, which reads back as the tree it was rendered from (pmdoc.ParseWritten refuses a
// write whose rendering reads back otherwise), so the two hold as many blocks.
func heldTree(held document) (*pmdoc.Node, error) {
	tree, err := pmdoc.ParseRendering(held.Markdown)
	if err != nil {
		return nil, fmt.Errorf("read the held document: %w", err)
	}
	nodes := blockNodes(tree)
	if len(nodes) != len(held.IDs) {
		return nil, fmt.Errorf("the held document reads as %d blocks, and names %d ids", len(nodes), len(held.IDs))
	}
	for index, node := range nodes {
		pmdoc.SkillScenariosSetBlockID(node, held.IDs[index])
	}
	return tree, nil
}

func blocks(req request) (answer, error) {
	if req.IDs != nil {
		tree, err := heldTree(document{Markdown: req.Markdown, IDs: req.IDs})
		if err != nil {
			return answer{}, err
		}
		return textAnswer(tree, req.Asks)
	}
	tree, err := pmdoc.ParseRendering(req.Markdown)
	if err != nil {
		return refused(err), nil
	}
	if len(req.Listed) > 0 {
		if err := nameListed(tree, req.Listed); err != nil {
			return refused(err), nil
		}
	}
	return textAnswer(tree, req.Asks)
}

// nameListed uses document order for a complete listing with the same type at every position:
// server attributes can change rendered byte ranges without changing that correspondence.
// A partial or structurally different listing names only exact type-and-range matches.
// Each block it matches is named as its listed block (nameAs).
func nameListed(tree *pmdoc.Node, listed []listedBlock) error {
	_, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		return err
	}
	byID := map[string]*pmdoc.Node{}
	for _, node := range blockNodes(tree) {
		byID[pmdoc.SkillScenariosBlockID(node)] = node
	}
	complete := len(listed) == len(offsets)
	if complete {
		for index, offset := range offsets {
			if listed[index].Type != offset.Type {
				complete = false
				break
			}
		}
	}
	if complete {
		for index, offset := range offsets {
			nameAs(byID[offset.ID], listed[index])
		}
		return nil
	}
	type place struct {
		kind     string
		from, to int
	}
	named := map[place]listedBlock{}
	for _, entry := range listed {
		named[place{entry.Type, entry.From, entry.To}] = entry
	}
	for _, offset := range offsets {
		if entry, ok := named[place{offset.Type, offset.From, offset.To}]; ok {
			nameAs(byID[offset.ID], entry)
		}
	}
	return nil
}

// nameAs gives node the id entry lists it by, and a table the id entry's rows give each of its
// rows and cells, where those rows agree with it (rowsAgree). Dispatch's blocks read lists a
// table's rows and cells under the table and as no blocks of their own (pmdoc.TableRows, which
// docs.documentBlocks puts on the table), so they are named here and not by the listing's order.
// The paragraph a cell holds is named in no read of the blocks, and keeps the id the parse gave it.
func nameAs(node *pmdoc.Node, entry listedBlock) {
	if entry.ID != "" {
		pmdoc.SkillScenariosSetBlockID(node, entry.ID)
	}
	if entry.Table == nil || node.Type != "table" || !rowsAgree(node, entry.Table.Rows) {
		return
	}
	for index, row := range entry.Table.Rows {
		held := node.Children[index]
		if row.ID != "" {
			pmdoc.SkillScenariosSetBlockID(held, row.ID)
		}
		for column, cell := range row.Cells {
			if cell.ID != "" {
				pmdoc.SkillScenariosSetBlockID(held.Children[column], cell.ID)
			}
		}
	}
}

// rowsAgree reports whether rows, a captured table's, list every row of table at its index among
// the table's children, each with as many cells as the row holds, each at its own row and column,
// as pmdoc.TableRows places them.
func rowsAgree(table *pmdoc.Node, rows []model.BlockTableRow) bool {
	if len(rows) != len(table.Children) {
		return false
	}
	for index, row := range rows {
		if row.Index != index || len(row.Cells) != len(table.Children[index].Children) {
			return false
		}
		for column, cell := range row.Cells {
			if cell.Row != index || cell.Column != column {
				return false
			}
		}
	}
	return true
}

// textAnswer is the text tree leaves (heldText), with asks, the ask entries the document it was
// read or written from carries, restored onto their blocks first (docs.SkillScenariosCapturedAsks).
// Its Asks, the entries the next write carries, are asks, every one, by its block id, whether or
// not tree still holds its block: Dispatch keeps the row of an answered or resolved ask whose block
// a write removes, and undoes the retraction of an open one when its block comes back
// (docs/ask_blocks.go reconcileAskBlocks, restoreRetractedAsk), so a block a later write brings
// back under the same id reads the state it had. Where the checkout's text route answers an asks
// member (docs.SkillScenariosSeparateAsks), TextAsks is that member: one entry per ask block of
// tree, at any depth, in document order, as Dispatch's textAsks answers it, the entry asks holds
// for the block where it holds one, else the block's id alone, as Dispatch answers a block no ask
// indexes. The stand-in opens no ask for an ask block a write adds, so it holds no state of one.
func textAnswer(tree *pmdoc.Node, asks []docs.SkillScenariosAsk) (answer, error) {
	if len(asks) > 0 {
		if err := docs.SkillScenariosCapturedAsks(tree, asks); err != nil {
			return answer{}, err
		}
	}
	held, err := heldText(tree)
	if err != nil {
		return answer{}, err
	}
	held.Asks = asks
	if !docs.SkillScenariosSeparateAsks {
		return answer{Text: held}, nil
	}
	byID := make(map[string]docs.SkillScenariosAsk, len(asks))
	for _, ask := range asks {
		byID[ask.BlockID] = ask
	}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type != "ask" {
			return true
		}
		id := pmdoc.SkillScenariosBlockID(node)
		entry, ok := byID[id]
		if !ok {
			entry = docs.SkillScenariosAsk{BlockID: id}
		}
		held.TextAsks = append(held.TextAsks, entry)
		return true
	})
	return answer{Text: held}, nil
}

func seed(req request) (answer, error) {
	canonical, err := docs.SkillScenariosSeed(req.Markdown)
	if err != nil {
		return refused(err), nil
	}
	return storedText(canonical)
}

// storedText is the text Dispatch stores as canonical, read back as a stored version, its untyped
// blocks given new ids as a new document's are.
func storedText(canonical string) (answer, error) {
	tree, err := pmdoc.ParseRendering(canonical)
	if err != nil {
		return answer{}, fmt.Errorf("read back the stored text: %w", err)
	}
	return textAnswer(tree, nil)
}

func replace(req request) (answer, error) {
	if req.Document == nil {
		canonical, err := docs.SkillScenariosReplacement(req.Markdown)
		if err != nil {
			return refused(err), nil
		}
		return storedText(canonical)
	}
	live, err := heldTree(*req.Document)
	if err != nil {
		return answer{}, err
	}
	tree, _, err := docs.SkillScenariosReplace(live, req.Markdown)
	if err != nil {
		return refused(err), nil
	}
	return textAnswer(tree, req.Document.Asks)
}

func kindMismatch(req request) (answer, error) {
	return refused(api.SkillScenariosKindMismatch(req.Name, req.Artifact, req.Kind)), nil
}

func filePrecondition(_ request) (answer, error) {
	return refused(&docs.ErrInvalidPrecondition{
		Reason: "only a document has a version token; this upload is stored as a file",
	}), nil
}

func createRoleName(req request) (answer, error) {
	if err := api.SkillScenariosCreateRoleName(req.Name, req.Slug, req.Role); err != nil {
		return refused(err), nil
	}
	return answer{}, nil
}

func blankWrite(req request) (answer, error) {
	if err := api.SkillScenariosBlankWrite(req.Name, req.Artifact); err != nil {
		return refused(err), nil
	}
	return answer{}, nil
}

func documentRole(req request) (answer, error) {
	return answer{Role: api.SkillScenariosDocumentRole(req.Issue, req.Kind, req.Slug)}, nil
}

func roleName(req request) (answer, error) {
	if err := api.SkillScenariosRoleNameRefusal(req.Issue, req.Kind, req.Name, req.Found, req.Minted); err != nil {
		return refused(err), nil
	}
	return answer{}, nil
}

func roundTrip(req request) (answer, error) {
	status, headers, body, err := api.SkillScenariosRoundTrip(req.Route, []byte(req.Body))
	if err != nil {
		return answer{}, err
	}
	if status == 0 {
		_, pattern, _ := strings.Cut(req.Route, " ")
		status, headers, body = routes.SkillScenariosUnmatched(pattern)
	}
	named := make(map[string]string, len(headers))
	for name := range headers {
		named[name] = headers.Get(name)
	}
	return answer{Response: &response{Status: status, Headers: named, Body: string(body)}}, nil
}

// versionBlocks is the version route's answer of ?blocks=true for a version that stores
// req.Markdown stamped req.Renderer, through the version-blocks glue's form: the rendering,
// its stamp and typed blocks, [] where none, as the route answers them; VersionBlocks' refusal,
// which the route writes through writeHandlerError; or nothing where the route reads no blocks.
func versionBlocks(req request) (answer, error) {
	markdown, listed, renderer, read, err := docs.SkillScenariosVersionBlocks(req.Markdown, req.Renderer)
	if err != nil {
		return refused(err), nil
	}
	if !read {
		return answer{}, nil
	}
	if listed == nil {
		listed = []model.ArtifactBlock{}
	}
	return answer{Version: &versionRead{Markdown: markdown, Blocks: listed, Renderer: renderer}}, nil
}

func checkRule(_ request) (answer, error) {
	return answer{CheckRule: docs.SkillScenariosCheckBlockRule}, nil
}

func eventQuery(req request) (answer, error) {
	if err := api.SkillScenariosEventQuery(req.Query); err != nil {
		return refused(err), nil
	}
	return answer{}, nil
}

func askState(req request) (answer, error) {
	state, err := api.SkillScenariosAskState(req.Query)
	if err != nil {
		return refused(err), nil
	}
	return answer{State: &state}, nil
}

func readBody(req request) (answer, error) {
	status, body, untyped, err := api.SkillScenariosReadBody(req.Route, []byte(req.Body))
	if err != nil {
		return answer{}, err
	}
	read := answer{Untyped: untyped}
	if status != 0 {
		read.Refusal = &refusal{Status: status, Body: body}
	}
	return read, nil
}

func readUpload(req request) (answer, error) {
	upload, multipart, status, body := api.SkillScenariosReadUpload(req.ContentType, req.BodyBytes, req.Query)
	read := answer{Upload: upload, Multipart: multipart}
	if status != 0 {
		read.Refusal = &refusal{Status: status, Body: body}
	}
	return read, nil
}

func ops(req request) (answer, error) {
	edits, _, untyped, err := api.SkillScenariosEditInput([]byte(req.Body))
	if err != nil {
		read := refused(err)
		read.Untyped = untyped
		return read, nil
	}
	names := make([]string, len(edits))
	for index, op := range edits {
		names[index] = op.Op
	}
	return answer{Ops: names, Untyped: untyped}, nil
}

func edit(req request) (answer, error) {
	if req.Document == nil {
		return answer{}, errors.New("an edit names the document it edits")
	}
	live, err := heldTree(*req.Document)
	if err != nil {
		return answer{}, err
	}
	edits, precondition, _, err := api.SkillScenariosEditInput([]byte(req.Body))
	if err != nil {
		return refused(err), nil
	}
	outcome, tree, err := docs.SkillScenariosEdit(live, edits, precondition, req.Tokens)
	if err != nil {
		return refused(err), nil
	}
	result, err := textAnswer(tree, req.Document.Asks)
	if err != nil {
		return answer{}, err
	}
	result.Applied, result.Changed, result.Unchanged = &outcome.Applied, &outcome.Changed, outcome.Unchanged
	if written, answered := docs.SkillScenariosWritten(outcome); answered {
		result.Written = &written
	}
	result.UnguardedBlocks = docs.SkillScenariosUnguardedBlocks(outcome)
	return result, nil
}

func anchor(req request) (answer, error) {
	if req.Document == nil {
		return answer{}, errors.New("an anchor names the document it marks")
	}
	live, err := heldTree(*req.Document)
	if err != nil {
		return answer{}, err
	}
	anchored, err := docs.SkillScenariosAnchor(live, docs.MarkSpec{
		Kind: docs.MarkComment, ID: req.ID, By: req.Actor,
	}, req.Quote, req.Occurrence)
	if err != nil {
		return refused(err), nil
	}
	var blockID *string
	if anchored.BlockID != "" {
		blockID = &anchored.BlockID
	}
	return answer{anchorAnswer: &anchorAnswer{Quote: anchored.Quote, BlockID: blockID}}, nil
}

func position(req request) (answer, error) {
	if req.Document == nil {
		return answer{}, errors.New("a position names the document its anchor is in")
	}
	live, err := heldTree(*req.Document)
	if err != nil {
		return answer{}, err
	}
	place, err := api.SkillScenariosAnchorPosition(live, req.Anchor)
	if err != nil {
		return answer{}, err
	}
	return answer{Position: &place}, nil
}
