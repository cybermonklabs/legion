package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/routes"
)

const usage = "usage: dispatch-blocks blocks | seed | replace | body | upload | ops | edit | anchor | position | round-trip | version-blocks | event-query | ask-state | kind-mismatch | file-precondition | create-role-name | blank-write | document-role | role-name | check-rule | removal-rule < request.json | schema | built"

var builtFrom string

var fileUnderRoleNameRefusal, roleFileConversion, filePreconditionRefusal, fileVersionTokens, uploadPrecondition, approvalCarriesVersion string

type declarations struct {
	FileUnderRoleNameRefusal bool `json:"fileUnderRoleNameRefusal"`
	RoleFileConversion       bool `json:"roleFileConversion"`
	FilePreconditionRefusal  bool `json:"filePreconditionRefusal"`
	FileVersionTokens        bool `json:"fileVersionTokens"`
	UploadPrecondition       bool `json:"uploadPrecondition"`
	ApprovalCarriesVersion   bool `json:"approvalCarriesVersion"`
}

type request struct {
	Schema      json.RawMessage           `json:"schema"`
	Markdown    string                    `json:"markdown"`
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
	NeedsToken  bool                      `json:"removalNeedsToken"`
}

type document struct {
	Markdown string                   `json:"markdown"`
	IDs      []string                 `json:"ids"`
	Asks     []docs.SkillScenariosAsk `json:"asks"`
}

type listedBlock struct {
	ID    string            `json:"id"`
	Type  string            `json:"type"`
	From  int               `json:"from"`
	To    int               `json:"to"`
	Table *model.BlockTable `json:"table"`
}

type block struct {
	ID          string            `json:"id"`
	Type        string            `json:"type"`
	From        int               `json:"from"`
	To          int               `json:"to"`
	Markdown    string            `json:"markdown"`
	Attributes  any               `json:"attributes,omitempty"`
	Table       *model.BlockTable `json:"table,omitempty"`
	Descendants []string          `json:"descendants,omitempty"`
}

type text struct {
	Markdown string                   `json:"markdown"`
	IDs      []string                 `json:"ids"`
	Blocks   []block                  `json:"blocks"`
	Pointers []pointer                `json:"pointers"`
	Asks     []docs.SkillScenariosAsk `json:"asks,omitempty"`
	TextAsks []docs.SkillScenariosAsk `json:"textAsks,omitempty"`
	Read     *rendering               `json:"read,omitempty"`
}

type rendering struct {
	Markdown string  `json:"markdown"`
	Blocks   []block `json:"blocks"`
}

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

type response struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

type anchorAnswer struct {
	Quote   string  `json:"quote"`
	BlockID *string `json:"block_id"`
}

type versionRead struct {
	Markdown string                `json:"markdown"`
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
	RemovalRule     bool                          `json:"removalRule,omitempty"`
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
		"check-rule": checkRule, "removal-rule": removalRule, "upload": readUpload,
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

func refused(err error) answer {
	status, body := api.SkillScenariosRefusal(err)
	return answer{Refusal: &refusal{Status: status, Body: body}}
}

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

func renderedBlocks(markdown string, listed []model.ArtifactBlock) []block {
	blocks := make([]block, len(listed))
	for index, entry := range listed {
		blocks[index] = block{
			ID: entry.ID, Type: entry.Type, From: entry.From, To: entry.To,
			Markdown: markdown[entry.From:entry.To],
			Table:    entry.Table, Descendants: entry.DescendantIDs,
		}
		if len(entry.Attributes) != 0 {
			blocks[index].Attributes = entry.Attributes
		}
	}
	return blocks
}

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

func versionBlocks(req request) (answer, error) {
	markdown, listed, read, err := docs.SkillScenariosVersionBlocks(req.ID, req.Markdown)
	if err != nil {
		return refused(err), nil
	}
	if !read {
		return answer{}, nil
	}
	if listed == nil {
		listed = []model.ArtifactBlock{}
	}
	return answer{Version: &versionRead{Markdown: markdown, Blocks: listed}}, nil
}

func checkRule(_ request) (answer, error) {
	return answer{CheckRule: docs.SkillScenariosCheckBlockRule}, nil
}

func removalRule(_ request) (answer, error) {
	return answer{RemovalRule: docs.SkillScenariosRemovalRule}, nil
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
	outcome, tree, err := docs.SkillScenariosEdit(live, edits, precondition, req.Tokens, req.NeedsToken)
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
