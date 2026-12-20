package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// versionTreeNode is a node of a version's markdown_tree, read with encoding/json as any client
// reads it: its type, the attributes the server wrote and its children. Nothing here calls pmdoc
// to read a tree, so every test of this file states what a reader of the route is handed and
// compiles against a build that stamps no id at all.
type versionTreeNode struct {
	Type    string            `json:"type"`
	Attrs   map[string]any    `json:"attrs"`
	Content []versionTreeNode `json:"content"`
}

// versionTreeAnswer is a document version as a reader that sent Dispatch-Trees: 1 is handed it.
type versionTreeAnswer struct {
	Markdown string           `json:"markdown"`
	Number   int              `json:"number"`
	Tree     *versionTreeNode `json:"markdown_tree"`
}

// inlineVersionNodeType reports whether a node of a display tree is one of the inline types,
// which carry no block id: the list pmdoc's isInlineNodeType holds, written out here so that a
// build with no stamp reads the same blocks as a build with one.
func inlineVersionNodeType(nodeType string) bool {
	switch nodeType {
	case "text", "hardbreak", "image", "html", "footnote_reference":
		return true
	default:
		return false
	}
}

// versionBlock is one block node of a version's tree: where it stands, what it is and the id the
// answer gives it.
type versionBlock struct {
	path    string
	node    string
	id      string
	written bool
}

// versionBlocksOf is every block node of tree in document order - every node but the document
// itself and the inline types - each with its path from the root (the indexes of the children
// walked to reach it, joined by dots), its type and its block id, which is "" where the answer
// gives it none.
func versionBlocksOf(tree *versionTreeNode) []versionBlock {
	var blocks []versionBlock
	var walk func(node *versionTreeNode, path string, root bool)
	walk = func(node *versionTreeNode, path string, root bool) {
		if !root && !inlineVersionNodeType(node.Type) {
			id, written := node.Attrs["blockId"].(string)
			blocks = append(blocks, versionBlock{path: path, node: node.Type, id: id, written: written})
		}
		for index := range node.Content {
			child := node.Content[index]
			step := strconv.Itoa(index)
			if path != "" {
				step = path + "." + step
			}
			walk(&child, step, false)
		}
	}
	walk(tree, "", true)
	return blocks
}

// blockIDsByPath is the id of each block of tree by its path (versionBlocksOf), so two readings
// of one version compare block for block wherever each block stands.
func blockIDsByPath(tree *versionTreeNode) map[string]string {
	ids := make(map[string]string)
	for _, block := range versionBlocksOf(tree) {
		ids[block.path] = block.id
	}
	return ids
}

// readVersionTree reads target with Dispatch-Trees: 1 and answers the version it carries, failing
// t unless the route answers 200 with a body a reader can decode.
func readVersionTree(t *testing.T, handler http.Handler, target string) versionTreeAnswer {
	t.Helper()
	return decodeBody[versionTreeAnswer](t, treesRequest(t, handler, target, true))
}

// requireStableVersionIDs fails t unless every block of the version at target holds an id no
// other block of it holds, and answers those ids by path. what names the read in the failure.
func requireStableVersionIDs(t *testing.T, handler http.Handler, what, target string) map[string]string {
	t.Helper()
	answer := readVersionTree(t, handler, target)
	if answer.Tree == nil {
		t.Fatalf("%s (%s) carries no markdown_tree for %q", what, target, answer.Markdown)
	}
	blocks := versionBlocksOf(answer.Tree)
	if len(blocks) == 0 {
		t.Fatalf("%s (%s) carries a tree with no block: %q", what, target, answer.Markdown)
	}
	held := make(map[string]string, len(blocks))
	for _, block := range blocks {
		if block.id == "" {
			t.Errorf("%s (%s): the %s at %s holds no block id", what, target, block.node, block.path)
			continue
		}
		if at, repeated := held[block.id]; repeated {
			t.Errorf("%s (%s): the %s at %s holds the id %q, which the block at %s holds too",
				what, target, block.node, block.path, block.id, at)
			continue
		}
		held[block.id] = block.path
	}
	return blockIDsByPath(answer.Tree)
}

// requireSameIDs fails t unless two readings of one version give every block of it the same id.
func requireSameIDs(t *testing.T, what string, first, second map[string]string) {
	t.Helper()
	if len(first) != len(second) {
		t.Fatalf("%s: the two readings hold %d and %d blocks", what, len(first), len(second))
	}
	for path, id := range first {
		if again := second[path]; again != id {
			t.Errorf("%s: the block at %s is %q in the first reading and %q in the second", what, path, id, again)
		}
	}
}

// versionRoutePatterns is every GET route of the table whose pattern ends in /versions/{number},
// each as "<method> <pattern>" with the version prefix it is served under.
func versionRoutePatterns() []string {
	var patterns []string
	for _, declaration := range routeRegistry {
		if declaration.Method == http.MethodGet && strings.HasSuffix(declaration.Pattern, "/versions/{number}") {
			patterns = append(patterns, declaration.Method+" "+declaration.Pattern)
		}
	}
	for _, row := range (&server{}).routeRows() {
		if row.Method != http.MethodGet || !strings.HasSuffix(row.Pattern, "/versions/{number}") {
			continue
		}
		if row.Versions != onlyV2 {
			patterns = append(patterns, row.Method+" /api/v1"+row.Pattern)
		}
		patterns = append(patterns, row.Method+" /api/v2"+row.Pattern)
	}
	slices.Sort(patterns)
	return patterns
}

// Every route that answers a numbered version gives each block of the tree it carries an id, and
// the same id at every read of that version: the route table is walked first, so a version route
// added later is covered or fails here. The ids come from the artifact and the block's own
// content, so one read builds the tree and every later read of the same version - on another
// route, with blocks=true, or after the process cached it - answers the ids the first read gave.
// Two versions give a block of the same content and the same rank the same id, which a block that
// moved and a block left when its twin was deleted keep. A typed block inside a container takes an
// id of its own beside the container's, and a change inside it gives new ids to it, its changed
// child and the container alone; a block's content leaves out every id under it, so the container
// takes its earlier id back where a later version writes its earlier text under a typed block of
// another id. The route of an agent's conversation holds files and images alone, so it is held to
// the file version it serves today.
func TestEveryVersionRouteCarriesAStableIDOnEveryBlock(t *testing.T) {
	// Not parallel: it counts pmdoc.DisplayTreeBuilds, the whole process's count of display trees
	// built, across its reads, and a parallel test's read moves that count too.
	wantRoutes := []string{
		"GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}",
		"GET /api/v1/artifacts/{id}/versions/{number}",
		"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}",
		"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}",
		"GET /api/v2/artifacts/{id}/versions/{number}",
	}
	served := versionRoutePatterns()
	for _, pattern := range served {
		if !slices.Contains(wantRoutes, pattern) {
			t.Fatalf("%s answers a numbered version and no reading below covers it; cover it here or say why it carries no tree", pattern)
		}
	}
	for _, pattern := range wantRoutes {
		if !slices.Contains(served, pattern) {
			t.Fatalf("the route table no longer serves %s; the table serves %v", pattern, served)
		}
	}

	handler, _, _ := newTestServer(t, testServerOptions{files: filestest.NewMemory()})
	issue := createArtifactIssue(t, handler)
	// Version 2 deletes the first of the two equal paragraphs, so the one left takes the rank, and
	// the id, of the first; version 3 moves the beta paragraph above it, which keeps its own.
	const head = "# Release\n\n"
	const kept = ":::callout{#note kind=\"note\" title=\"\"}\nKeep this.\n:::\n"
	artifactID := uploadVersionsTo(t, handler, issue.Key, "plan.md",
		head+"Alpha.\n\nAlpha.\n\nBeta.\n\n"+kept,
		head+"Alpha.\n\nBeta.\n\n"+kept,
		head+"Beta.\n\nAlpha.\n\n"+kept)
	byID := func(number int) string {
		return "/api/v1/artifacts/" + artifactID + "/versions/" + strconv.Itoa(number)
	}

	// The first read of each version is cold: nothing stores a version's tree before a read asks
	// for it, so each costs one reading of the markdown and every later read of it costs none.
	first := make([]map[string]string, 3)
	for number := 1; number <= 3; number++ {
		builds := pmdoc.DisplayTreeBuilds()
		first[number-1] = requireStableVersionIDs(t, handler, fmt.Sprintf("version %d", number), byID(number))
		if built := pmdoc.DisplayTreeBuilds() - builds; built != 1 {
			t.Errorf("the first read of version %d made %d display trees, want 1", number, built)
		}
	}
	for number := 1; number <= 3; number++ {
		builds := pmdoc.DisplayTreeBuilds()
		for what, target := range map[string]string{
			"the issue route": "/api/v1/issues/" + issue.Key + "/artifacts/plan-md/versions/" + strconv.Itoa(number),
			"the v2 route":    "/api/v2/artifacts/" + artifactID + "/versions/" + strconv.Itoa(number),
			"the by-id route": byID(number),
		} {
			again := requireStableVersionIDs(t, handler, fmt.Sprintf("version %d on %s", number, what), target)
			requireSameIDs(t, fmt.Sprintf("version %d read again on %s", number, what), first[number-1], again)
		}
		if built := pmdoc.DisplayTreeBuilds() - builds; built != 0 {
			t.Errorf("reading version %d again on three routes made %d display trees, want none", number, built)
		}
	}

	// A written {#k} is k, and a block of the same content and rank keeps its id from version to
	// version: the heading, the callout the version names, the paragraph left when its twin was
	// deleted, and the paragraph that moved.
	// Version 1 holds the two equal paragraphs, so its callout stands one place later.
	for number, at := range map[int]string{1: "4", 2: "3", 3: "3"} {
		if ids := first[number-1]; ids[at] != "note" {
			t.Errorf("version %d names its callout %q, want the id its markdown writes, note", number, ids[at])
		}
	}
	if first[0]["0"] != first[1]["0"] || first[1]["0"] != first[2]["0"] {
		t.Errorf("the heading is %q, %q and %q in the three versions, want one id", first[0]["0"], first[1]["0"], first[2]["0"])
	}
	if first[0]["1"] != first[1]["1"] {
		t.Errorf("the paragraph left when the first of two equal paragraphs was deleted is %q in version 2, want version 1's first %q", first[1]["1"], first[0]["1"])
	}
	if first[1]["2"] != first[2]["1"] {
		t.Errorf("the paragraph that moved is %q in version 2 and %q in version 3, want one id", first[1]["2"], first[2]["1"])
	}

	// The ids are the same with and without blocks=true, on both spellings of that parameter.
	for number := 1; number <= 3; number++ {
		for what, target := range map[string]string{
			"blocks=true":    byID(number) + "?blocks=true",
			"include=blocks": "/api/v2/artifacts/" + artifactID + "/versions/" + strconv.Itoa(number) + "?include=blocks",
		} {
			withBlocks := requireStableVersionIDs(t, handler, fmt.Sprintf("version %d with %s", number, what), target)
			requireSameIDs(t, fmt.Sprintf("version %d with %s", number, what), first[number-1], withBlocks)
		}
	}

	// A check inside a blockquote whose markdown names no id: each upload that changes the check
	// mints it a fresh id, so version 3, which writes version 1's text again, holds a third.
	const quoted = "# Checks\n\nBefore.\n\n> Context.\n>\n> :::check{surface=\"api\" run=\"go test ./x\"}\n" +
		"> First line.\n>\n> %s\n> :::\n\nAfter.\n"
	checksID := uploadVersionsTo(t, handler, issue.Key, "checks.md",
		fmt.Sprintf(quoted, "Second line."), fmt.Sprintf(quoted, "Second line, changed."), fmt.Sprintf(quoted, "Second line."))
	const container, typed, changedChild = "2", "2.1", "2.1.1"
	nested := make([]map[string]string, 3)
	for number := 1; number <= 3; number++ {
		target := "/api/v1/artifacts/" + checksID + "/versions/" + strconv.Itoa(number)
		nested[number-1] = requireStableVersionIDs(t, handler, fmt.Sprintf("checks.md version %d", number), target)
		shape := make(map[string]string)
		for _, block := range versionBlocksOf(readVersionTree(t, handler, target).Tree) {
			shape[block.path] = block.node
		}
		if shape[container] != "blockquote" || shape[typed] != "check" || shape[changedChild] != "paragraph" {
			t.Fatalf("checks.md version %d holds %v, want a check inside the blockquote at %s", number, shape, container)
		}
	}
	for _, pair := range [][2]int{{1, 2}, {2, 3}} {
		before, after := nested[pair[0]-1], nested[pair[1]-1]
		if len(before) != len(after) {
			t.Fatalf("checks.md versions %d and %d hold %d and %d blocks", pair[0], pair[1], len(before), len(after))
		}
		for path, id := range before {
			switch {
			case path == container || path == typed || path == changedChild:
				if after[path] == id {
					t.Errorf("the block at %s keeps %q from checks.md version %d to %d, though the change inside the check changed it", path, id, pair[0], pair[1])
				}
			case after[path] != id:
				t.Errorf("the block at %s is %q in checks.md version %d and %q in version %d, want one id: only the check, its changed child and its blockquote changed",
					path, id, pair[0], after[path], pair[1])
			}
		}
	}
	if nested[2][typed] == nested[0][typed] {
		t.Fatalf("the check of checks.md version 3 holds version 1's id %q, want the fresh id its upload minted it", nested[0][typed])
	}
	for path, id := range nested[0] {
		if path != typed && nested[2][path] != id {
			t.Errorf("the block at %s of checks.md version 3, which writes version 1's text again, is %q, want version 1's %q", path, nested[2][path], id)
		}
	}

	// A project's document answers on the project route, and its first read is cold in the same
	// way: the ids are the artifact's and the block's, not the route's.
	const project = "/api/v1/projects/TEST"
	for _, text := range []string{"# Notes\n\nOne.\n", "# Notes\n\nTwo.\n", "# Notes\n\nThree.\n"} {
		uploadDocument(t, handler, project, "notes.md", text)
	}
	builds := pmdoc.DisplayTreeBuilds()
	owned := requireStableVersionIDs(t, handler, "the project document's version 2", project+"/artifacts/notes-md/versions/2")
	if built := pmdoc.DisplayTreeBuilds() - builds; built != 1 {
		t.Errorf("the first read of the project document's version 2 made %d display trees, want 1", built)
	}
	builds = pmdoc.DisplayTreeBuilds()
	requireSameIDs(t, "the project document's version 2 read again", owned,
		requireStableVersionIDs(t, handler, "the project document's version 2 again", project+"/artifacts/notes-md/versions/2"))
	if built := pmdoc.DisplayTreeBuilds() - builds; built != 0 {
		t.Errorf("reading the project document's version 2 again made %d display trees, want none", built)
	}

	// An agent's conversation holds files and images alone, so its version route answers the
	// file's bytes and no tree at all.
	const agentVersionSession = "01a1058e-f14f-7684-87eb-3dc885955561"
	image := pngBytes("version block ids")
	if upload := multipartRequest(t, handler, "/api/v1/agents/"+agentVersionSession+"/artifacts",
		map[string]string{"name": "shot.png"}, "shot.png", "image/png", image, "alice"); upload.Code != http.StatusCreated {
		t.Fatalf("upload the conversation's picture: status=%d body=%s", upload.Code, upload.Body.String())
	}
	file := treesRequest(t, handler, "/api/v1/agents/"+agentVersionSession+"/artifacts/shot-png/versions/1", true)
	if !bytes.Equal(file.Body.Bytes(), image) || strings.Contains(file.Header().Get("Content-Type"), "application/json") {
		t.Errorf("the conversation's version answers %d bytes of %s, want the picture's own bytes",
			file.Body.Len(), file.Header().Get("Content-Type"))
	}
}

// Two documents of byte-equal text share no derived id: each id is computed from its artifact, so
// a reader cannot take a block of one for a block of the other. The two reads of the first
// document stand on either side of the second's, which serves the same bytes out of the process's
// display cache, so a stamp that wrote into those shared bytes would show here.
func TestTwoDocumentsOfEqualTextShareNoDerivedID(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	text := "# Equal\n\nThe same words.\n\n:::callout{#shared kind=\"note\" title=\"\"}\nIn both.\n:::\n"
	alpha := uploadVersionsTo(t, handler, issue.Key, "alpha.md", text)
	beta := uploadVersionsTo(t, handler, issue.Key, "beta.md", text)

	alphaIDs := requireStableVersionIDs(t, handler, "document A", "/api/v1/artifacts/"+alpha+"/versions/1")
	betaIDs := requireStableVersionIDs(t, handler, "document B", "/api/v1/artifacts/"+beta+"/versions/1")
	alphaAgain := requireStableVersionIDs(t, handler, "document A again", "/api/v1/artifacts/"+alpha+"/versions/1")
	requireSameIDs(t, "document A read twice", alphaIDs, alphaAgain)

	ordinary := func(ids map[string]string) []string {
		var held []string
		for path, id := range ids {
			if path != "2" {
				held = append(held, id)
			}
		}
		slices.Sort(held)
		return held
	}
	alphaOrdinary, betaOrdinary := ordinary(alphaIDs), ordinary(betaIDs)
	if len(alphaOrdinary) == 0 {
		t.Fatalf("document A's version holds no ordinary block: %v", alphaIDs)
	}
	for _, id := range alphaOrdinary {
		if slices.Contains(betaOrdinary, id) {
			t.Errorf("document A and document B, of byte-equal text, both hold the block id %q", id)
		}
	}
	// The typed block's id is the one its markdown writes, which is the same text in both.
	if alphaIDs["2"] != "shared" || betaIDs["2"] != "shared" {
		t.Errorf("the callout is %q in document A and %q in document B, want the written id shared in both", alphaIDs["2"], betaIDs["2"])
	}
}

// A version that writes one id on two blocks - which a document-socket peer can leave, since no
// route's checks hold its update - is served with that id on the first block and a derived id on
// the second, the same at each read: an id unique in its document can stand on one block alone.
func TestAVersionWritingOneIDOnTwoBlocksGivesTheSecondADerivedID(t *testing.T) {
	t.Parallel()
	documentService, handler, _ := browserDocumentService(t)
	issue := createInteractionIssue(t, handler, "RPT", "A repeated block id",
		"Intro.\n\n:::callout{#region kind=\"note\" title=\"\"}\nEast.\n:::\n")
	peer := connectBrowserPeer(t, documentService, issue.PrimaryArtifactID)
	testcleanup.Add(t, peer.close)
	peer.edit(t, func(tree *pmdoc.Node) error {
		second, err := pmdoc.Parse(":::callout{#region kind=\"note\" title=\"\"}\nWest.\n:::\n")
		if err != nil {
			return err
		}
		tree.Children = append(tree.Children, second.Children...)
		return nil
	})
	peer.barrier(t)

	named := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/versions",
		map[string]string{"summary": "The repeat"}, "alice")
	if named.Code != http.StatusCreated {
		t.Fatalf("name the version: status=%d body=%s", named.Code, named.Body.String())
	}
	number := decodeBody[struct {
		Number int `json:"number"`
	}](t, named).Number
	target := "/api/v1/artifacts/" + issue.PrimaryArtifactID + "/versions/" + strconv.Itoa(number)
	download := dispatchRequest(t, handler, http.MethodGet, target+"?download=true", nil, "alice")
	if download.Code != http.StatusOK || strings.Count(download.Body.String(), "#region") != 2 {
		t.Fatalf("the stored version is status=%d %q, want it to write #region twice", download.Code, download.Body.String())
	}

	ids := requireStableVersionIDs(t, handler, "the version holding the repeat", target)
	if ids["1"] != "region" {
		t.Errorf("the first callout is %q, want the id its markdown writes, region", ids["1"])
	}
	if ids["2"] == "" || ids["2"] == "region" {
		t.Errorf("the second callout is %q, want an id of its own", ids["2"])
	}
	requireSameIDs(t, "the version holding the repeat read again", ids,
		requireStableVersionIDs(t, handler, "the version holding the repeat again", target))
	requireSameIDs(t, "the version holding the repeat with blocks=true", ids,
		requireStableVersionIDs(t, handler, "the version holding the repeat with blocks=true", target+"?blocks=true"))
}

// A version holding nothing has no block, so the server sends no tree at all: the empty paragraph
// a reader's editor shows for it is the editor's, not the version's.
func TestAnEmptyVersionAnswersNoTree(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
		map[string]any{"name": "Launch notes"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("make the empty document: status=%d body=%s", created.Code, created.Body.String())
	}
	empty := decodeBody[uploadedArtifact](t, created)
	answer := readVersionTree(t, handler, "/api/v1/artifacts/"+empty.Artifact.ID+"/versions/1")
	if answer.Markdown != "" || answer.Tree != nil {
		t.Errorf("the empty version answers markdown %q and the tree %+v, want no text and no tree", answer.Markdown, answer.Tree)
	}
}

// A tree another build of a rolling deploy stored is served as it stands, with the ids this build
// derives: a stored tree is chosen by its text, its mode and the display version, never by the
// block schema the build that wrote it held, so this read meets a callout carrying an attribute
// its own manifest does not declare. The read is a table hit - it builds nothing - answers 200,
// keeps that attribute and gives every block an id.
func TestAStoredTreeOfAnotherBuildsSchemaReadsWithItsIDs(t *testing.T) {
	// Not parallel: it counts pmdoc.DisplayTreeBuilds, the whole process's count of display trees
	// built, across its read, and a parallel test's read moves that count too.
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{})
	issue := createArtifactIssue(t, handler)
	text := "# Rolled\n\n" + unshownText("Before.") + "\n\n:::callout{#rolled kind=\"note\" title=\"\"}\nFrom another build.\n:::\n"
	artifactID := uploadVersionsTo(t, handler, issue.Key, "rolled.md", text)
	target := "/api/v1/artifacts/" + artifactID + "/versions/1"

	// The stored text as this read will ask for it, which is the version's own markdown.
	stored := decodeBody[versionTreeAnswer](t, treesRequest(t, handler, target, false)).Markdown
	if stored == "" {
		t.Fatalf("the version answers no markdown")
	}
	// DisplayTreeToStore reads the markdown without putting the reading in the process's display
	// cache, so the read under test still has to ask the table for it.
	var tree map[string]any
	if err := json.Unmarshal(pmdoc.DisplayTreeToStore(stored, pmdoc.DisplayVersion), &tree); err != nil {
		t.Fatalf("decode the version's own tree: %v", err)
	}
	content, _ := tree["content"].([]any)
	var callout map[string]any
	for _, child := range content {
		node, _ := child.(map[string]any)
		if nodeType, _ := node["type"].(string); nodeType == "callout" {
			callout = node
		}
	}
	if callout == nil {
		t.Fatalf("the version's tree holds no callout: %v", tree)
	}
	attrs, _ := callout["attrs"].(map[string]any)
	if attrs == nil {
		attrs = map[string]any{}
		callout["attrs"] = attrs
	}
	attrs["tone"] = "from the next build"
	encoded, err := json.Marshal(tree)
	if err != nil {
		t.Fatalf("encode the tree another build stored: %v", err)
	}
	if err := texttrees.For(database).StoreModeTrees(t.Context(), []texttrees.ModeTree{{
		Key: texttrees.Key{Sum: pmdoc.TextSum(stored), Mode: pmdoc.DisplayVersion}, Tree: encoded,
	}}); err != nil {
		t.Fatalf("store the tree another build wrote: %v", err)
	}

	builds := pmdoc.DisplayTreeBuilds()
	answer := readVersionTree(t, handler, target)
	if built := pmdoc.DisplayTreeBuilds() - builds; built != 0 {
		t.Errorf("the read of a stored tree made %d display trees, want none", built)
	}
	if answer.Tree == nil {
		t.Fatalf("the read answers no tree")
	}
	var kept bool
	for _, block := range versionBlocksOf(answer.Tree) {
		if block.id == "" {
			t.Errorf("the %s at %s of the stored tree holds no block id", block.node, block.path)
		}
	}
	for index := range answer.Tree.Content {
		node := answer.Tree.Content[index]
		if node.Type == "callout" && node.Attrs["tone"] == "from the next build" {
			kept = true
		}
	}
	if !kept {
		t.Errorf("the read dropped the attribute the other build wrote: %+v", answer.Tree.Content)
	}
}

// The read of a large past version with its tree: what the stamp costs a reader on a document of
// a real spec's size, in time, in allocations and in the bytes the answer carries. The first read
// of each version fills the process's display cache, so the loop measures the read a reader of a
// busy document makes.
func BenchmarkAPastVersionReadWithTrees(b *testing.B) {
	handler, _, _ := newTestServer(b, testServerOptions{})
	issue := createInteractionIssue(b, handler, "BIG", "A large past version", "A spec.\n")
	for _, size := range []struct {
		name  string
		bytes int
		seed  int64
	}{{name: "150KB", bytes: 150_000, seed: 1}, {name: "400KB", bytes: 400 << 10, seed: 2}} {
		upload := dispatchRequest(b, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
			map[string]any{"name": size.name + ".md", "content": realSizeMarkdown(size.bytes, size.seed)}, "alice")
		if upload.Code != http.StatusCreated {
			b.Fatalf("upload the %s document: status=%d body=%s", size.name, upload.Code, upload.Body.String())
		}
		target := "/api/v1/artifacts/" + decodeBody[uploadedArtifact](b, upload).Artifact.ID + "/versions/1"
		read := func() *httptest.ResponseRecorder {
			request := httptest.NewRequest(http.MethodGet, target, nil)
			request.Header.Set("X-Dispatch-User", "alice")
			request.Header.Set("Dispatch-Trees", "1")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			return response
		}
		if warm := read(); warm.Code != http.StatusOK {
			b.Fatalf("read the %s version: status=%d body=%s", size.name, warm.Code, warm.Body.String())
		}
		b.Run(size.name, func(b *testing.B) {
			b.ReportAllocs()
			answered := 0
			for b.Loop() {
				response := read()
				if response.Code != http.StatusOK {
					b.Fatalf("read the %s version: status=%d", size.name, response.Code)
				}
				answered = response.Body.Len()
			}
			b.ReportMetric(float64(answered), "answer_bytes")
		})
	}
}

var realSizeWords = []string{
	"anchor", "quote", "naïve", "café", "𝔸lpha", "😀", "document", "reader", "writes", "comment",
	"between", "blocks", "every", "run", "mark", "server", "browser", "table", "list", "heading",
	"suggestion", "ask", "walk", "position", "text", "fragment", "update", "version", "über",
	"résumé", "the", "of", "a", "and", "keeps", "reads", "once",
}

// realSizeMarkdown is a deterministic markdown document of at least targetBytes bytes shaped like
// a real spec: sections and subsections, paragraphs of sentences carrying inline code, strong,
// emphasis and links, bullet lists with nested items, ordered lists, tables and Go code blocks, in
// words that include accented, astral and emoji characters. It is pmdoc's own generator
// (find_marks_test.go), copied because a _test.go file of that package is not importable.
func realSizeMarkdown(targetBytes int, seed int64) string {
	rng := rand.New(rand.NewPCG(uint64(seed), 0x9e3779b97f4a7c15))
	word := func() string { return realSizeWords[rng.IntN(len(realSizeWords))] }
	words := func(count int) string {
		parts := make([]string, count)
		for index := range parts {
			parts[index] = word()
		}
		return strings.Join(parts, " ")
	}
	link := 0
	sentence := func() string {
		count := 6 + rng.IntN(11)
		parts := make([]string, 0, count)
		for len(parts) < count {
			switch rng.IntN(14) {
			case 0:
				parts = append(parts, "`"+word()+"`")
			case 1:
				parts = append(parts, "**"+words(1+rng.IntN(3))+"**")
			case 2:
				parts = append(parts, "*"+words(1+rng.IntN(2))+"*")
			case 3:
				link++
				parts = append(parts, fmt.Sprintf("[%s](https://example.com/p/%d)", words(1+rng.IntN(3)), link))
			default:
				parts = append(parts, word())
			}
		}
		text := strings.Join(parts, " ")
		// The first rune, not the first byte: a word can open with a multi-byte character.
		first, width := utf8.DecodeRuneInString(text)
		return string(unicode.ToUpper(first)) + text[width:] + "."
	}
	paragraph := func() string {
		sentences := make([]string, 2+rng.IntN(4))
		for index := range sentences {
			sentences[index] = sentence()
		}
		return strings.Join(sentences, " ")
	}
	bulletList := func() string {
		var lines []string
		for range 2 + rng.IntN(4) {
			lines = append(lines, "- "+sentence())
			if rng.IntN(3) == 0 {
				for range 1 + rng.IntN(3) {
					lines = append(lines, "  - "+sentence())
				}
			}
		}
		return strings.Join(lines, "\n")
	}
	orderedList := func() string {
		var lines []string
		for index := range 2 + rng.IntN(4) {
			lines = append(lines, fmt.Sprintf("%d. %s", index+1, sentence()))
			if rng.IntN(4) == 0 {
				lines = append(lines, "   - "+sentence())
			}
		}
		return strings.Join(lines, "\n")
	}
	table := func() string {
		lines := []string{"| Name | Value | Note |", "| --- | --- | --- |"}
		for range 2 + rng.IntN(4) {
			lines = append(lines, fmt.Sprintf("| %s | %d | %s `%s` |", word(), rng.IntN(1000), words(2+rng.IntN(4)), word()))
		}
		return strings.Join(lines, "\n")
	}
	codeBlock := func(section int) string {
		return fmt.Sprintf("```go\nfunc section%d(reader string) string {\n\t// %s\n\treturn reader + %q\n}\n```", section, words(4), words(3))
	}

	var blocks []string
	size := 0
	add := func(block string) {
		blocks = append(blocks, block)
		size += len(block) + 2
	}
	for section := 1; size < targetBytes; section++ {
		add(fmt.Sprintf("## Section %d", section))
		for range 1 + rng.IntN(3) {
			add(paragraph())
		}
		if rng.IntN(2) == 0 {
			add(bulletList())
		}
		if rng.IntN(3) == 0 {
			add(orderedList())
		}
		for subsection := 1; subsection <= 1+rng.IntN(2); subsection++ {
			add(fmt.Sprintf("### Subsection %d.%d", section, subsection))
			add(paragraph())
			switch rng.IntN(3) {
			case 0:
				add(table())
			case 1:
				add(codeBlock(section))
			}
			add(paragraph())
		}
	}
	return strings.Join(blocks, "\n\n") + "\n"
}
