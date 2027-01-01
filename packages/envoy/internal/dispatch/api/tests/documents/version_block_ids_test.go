//go:build testhooks

package documents_test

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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files/filestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

type versionTreeNode struct {
	Type    string            `json:"type"`
	Attrs   map[string]any    `json:"attrs"`
	Content []versionTreeNode `json:"content"`
}

type versionTreeAnswer struct {
	Markdown string           `json:"markdown"`
	Number   int              `json:"number"`
	Tree     *versionTreeNode `json:"markdown_tree"`
}

func inlineVersionNodeType(nodeType string) bool {
	switch nodeType {
	case "text", "hardbreak", "image", "html", "footnote_reference":
		return true
	default:
		return false
	}
}

type versionBlock struct {
	path    string
	node    string
	id      string
	written bool
}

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

func blockIDsByPath(tree *versionTreeNode) map[string]string {
	ids := make(map[string]string)
	for _, block := range versionBlocksOf(tree) {
		ids[block.path] = block.id
	}
	return ids
}

func readVersionTree(t *testing.T, handler http.Handler, target string) versionTreeAnswer {
	t.Helper()
	return apitest.DecodeBody[versionTreeAnswer](t, apitest.TreesRequest(t, handler, target, true))
}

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

func versionRoutePatterns() []string {
	var patterns []string
	for _, declaration := range core.RouteRegistriesDeclarationsForTest(core.PackageRegistriesForTest()) {
		if declaration.Method == http.MethodGet && strings.HasSuffix(declaration.Pattern, "/versions/{number}") {
			patterns = append(patterns, declaration.Method+" "+declaration.Pattern)
		}
	}
	for _, row := range api.ServerRouteRowsForTest(&api.ServerForTest{Server: &core.Server{}}) {
		if row.Method != http.MethodGet || !strings.HasSuffix(row.Pattern, "/versions/{number}") {
			continue
		}
		if row.Versions != core.OnlyV2ForTest {
			patterns = append(patterns, row.Method+" /api/v1"+row.Pattern)
		}
		patterns = append(patterns, row.Method+" /api/v2"+row.Pattern)
	}
	slices.Sort(patterns)
	return patterns
}

//nolint:paralleltest // it counts pmdoc.DisplayTreeBuilds, the whole process's count of display trees built, across its reads, and a parallel test's read moves that count too.
func TestEveryVersionRouteCarriesAStableIDOnEveryBlock(t *testing.T) {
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

	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	issue := apitest.CreateArtifactIssue(t, handler)
	const head = "# Release\n\n"
	const kept = ":::callout{#note kind=\"note\" title=\"\"}\nKeep this.\n:::\n"
	artifactID := apitest.UploadVersionsTo(t, handler, issue.Key, "plan.md",
		head+"Alpha.\n\nAlpha.\n\nBeta.\n\n"+kept,
		head+"Alpha.\n\nBeta.\n\n"+kept,
		head+"Beta.\n\nAlpha.\n\n"+kept)
	byID := func(number int) string {
		return "/api/v1/artifacts/" + artifactID + "/versions/" + strconv.Itoa(number)
	}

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

	for number := 1; number <= 3; number++ {
		for what, target := range map[string]string{
			"blocks=true":    byID(number) + "?blocks=true",
			"include=blocks": "/api/v2/artifacts/" + artifactID + "/versions/" + strconv.Itoa(number) + "?include=blocks",
		} {
			withBlocks := requireStableVersionIDs(t, handler, fmt.Sprintf("version %d with %s", number, what), target)
			requireSameIDs(t, fmt.Sprintf("version %d with %s", number, what), first[number-1], withBlocks)
		}
	}

	const quoted = "# Checks\n\nBefore.\n\n> Context.\n>\n> :::check{surface=\"api\" run=\"go test ./x\"}\n" +
		"> First line.\n>\n> %s\n> :::\n\nAfter.\n"
	checksID := apitest.UploadVersionsTo(t, handler, issue.Key, "checks.md",
		fmt.Sprintf(quoted, "Second line."), fmt.Sprintf(quoted, "Second line, changed."), fmt.Sprintf(quoted, "Second line."))
	const container, typed, changedChild = "2", "2.1", "2.1.1"
	nested := make([]map[string]string, 3)
	for number := 1; number <= 3; number++ {
		target := "/api/v2/artifacts/" + checksID + "/versions/" + strconv.Itoa(number)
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

	const project = "/api/v1/projects/TEST"
	for _, text := range []string{"# Notes\n\nOne.\n", "# Notes\n\nTwo.\n", "# Notes\n\nThree.\n"} {
		apitest.UploadDocument(t, handler, project, "notes.md", text)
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

	const agentVersionSession = "01a1058e-f14f-7684-87eb-3dc885955561"
	image := apitest.PngBytes("version block ids")
	if upload := apitest.MultipartRequest(t, handler, "/api/v2/agents/"+agentVersionSession+"/artifacts",
		map[string]string{"name": "shot.png"}, "shot.png", "image/png", image, "alice"); upload.Code != http.StatusCreated {
		t.Fatalf("upload the conversation's picture: status=%d body=%s", upload.Code, upload.Body.String())
	}
	file := apitest.TreesRequest(t, handler, "/api/v1/agents/"+agentVersionSession+"/artifacts/shot-png/versions/1", true)
	if !bytes.Equal(file.Body.Bytes(), image) || strings.Contains(file.Header().Get("Content-Type"), "application/json") {
		t.Errorf("the conversation's version answers %d bytes of %s, want the picture's own bytes",
			file.Body.Len(), file.Header().Get("Content-Type"))
	}
}

func TestTwoDocumentsOfEqualTextShareNoDerivedID(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	text := "# Equal\n\nThe same words.\n\n:::callout{#shared kind=\"note\" title=\"\"}\nIn both.\n:::\n"
	alpha := apitest.UploadVersionsTo(t, handler, issue.Key, "alpha.md", text)
	beta := apitest.UploadVersionsTo(t, handler, issue.Key, "beta.md", text)

	alphaIDs := requireStableVersionIDs(t, handler, "document A", "/api/v2/artifacts/"+alpha+"/versions/1")
	betaIDs := requireStableVersionIDs(t, handler, "document B", "/api/v2/artifacts/"+beta+"/versions/1")
	alphaAgain := requireStableVersionIDs(t, handler, "document A again", "/api/v2/artifacts/"+alpha+"/versions/1")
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
	if alphaIDs["2"] != "shared" || betaIDs["2"] != "shared" {
		t.Errorf("the callout is %q in document A and %q in document B, want the written id shared in both", alphaIDs["2"], betaIDs["2"])
	}
}

func TestAVersionWritingOneIDOnTwoBlocksGivesTheSecondADerivedID(t *testing.T) {
	t.Parallel()
	documentService, handler, _ := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "RPT", "A repeated block id",
		"Intro.\n\n:::callout{#region kind=\"note\" title=\"\"}\nEast.\n:::\n")
	peer := apitest.ConnectBrowserPeer(t, documentService, issue.PrimaryArtifactID)
	testcleanup.Add(t, peer.Close)
	peer.Edit(t, func(tree *pmdoc.Node) error {
		second, err := pmdoc.Parse(":::callout{#region kind=\"note\" title=\"\"}\nWest.\n:::\n")
		if err != nil {
			return err
		}
		tree.Children = append(tree.Children, second.Children...)
		return nil
	})
	peer.Barrier(t)

	named := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/versions",
		map[string]string{"summary": "The repeat"}, "alice")
	if named.Code != http.StatusCreated {
		t.Fatalf("name the version: status=%d body=%s", named.Code, named.Body.String())
	}
	number := apitest.DecodeBody[struct {
		Number int `json:"number"`
	}](t, named).Number
	target := "/api/v2/artifacts/" + issue.PrimaryArtifactID + "/versions/" + strconv.Itoa(number)
	download := apitest.DispatchRequest(t, handler, http.MethodGet, target+"?download=true", nil, "alice")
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
	requireSameIDs(t, "the version holding the repeat with include=blocks", ids,
		requireStableVersionIDs(t, handler, "the version holding the repeat with include=blocks", target+"?include=blocks"))
}

func TestAnEmptyVersionAnswersNoTree(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts",
		map[string]any{"name": "Launch notes"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("make the empty document: status=%d body=%s", created.Code, created.Body.String())
	}
	empty := apitest.DecodeBody[apitest.UploadedArtifact](t, created)
	answer := readVersionTree(t, handler, "/api/v2/artifacts/"+empty.Artifact.ID+"/versions/1")
	if answer.Markdown != "" || answer.Tree != nil {
		t.Errorf("the empty version answers markdown %q and the tree %+v, want no text and no tree", answer.Markdown, answer.Tree)
	}
}

//nolint:paralleltest // it counts pmdoc.DisplayTreeBuilds, the whole process's count of display trees built, across its reads, and a parallel test's read moves that count too.
func TestAStoredTreeOfAnotherBuildsSchemaReadsWithItsIDs(t *testing.T) {
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateArtifactIssue(t, handler)
	text := "# Rolled\n\n" + apitest.UnshownText("Before.") + "\n\n:::callout{#rolled kind=\"note\" title=\"\"}\nFrom another build.\n:::\n"
	artifactID := apitest.UploadVersionsTo(t, handler, issue.Key, "rolled.md", text)
	target := "/api/v2/artifacts/" + artifactID + "/versions/1"

	stored := apitest.DecodeBody[versionTreeAnswer](t, apitest.TreesRequest(t, handler, target, false)).Markdown
	if stored == "" {
		t.Fatalf("the version answers no markdown")
	}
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

func BenchmarkAPastVersionReadWithTrees(b *testing.B) {
	handler, _, _ := testserver.NewTestServer(b, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(b, handler, "BIG", "A large past version", "A spec.\n")
	for _, size := range []struct {
		name  string
		bytes int
		seed  int64
	}{{name: "150KB", bytes: 150_000, seed: 1}, {name: "400KB", bytes: 400 << 10, seed: 2}} {
		upload := apitest.DispatchRequest(b, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts",
			map[string]any{"name": size.name + ".md", "content": realSizeMarkdown(size.bytes, size.seed)}, "alice")
		if upload.Code != http.StatusCreated {
			b.Fatalf("upload the %s document: status=%d body=%s", size.name, upload.Code, upload.Body.String())
		}
		target := "/api/v2/artifacts/" + apitest.DecodeBody[apitest.UploadedArtifact](b, upload).Artifact.ID + "/versions/1"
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
