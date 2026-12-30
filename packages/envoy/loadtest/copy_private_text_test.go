package main

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/gosource"
)

type copyDecisionsView struct {
	Entries []struct {
		Document *struct {
			BlockID string `json:"block_id"`
		} `json:"document"`
		Uncertainty *string `json:"uncertainty"`
		Replaced    bool    `json:"replaced"`
	} `json:"entries"`
	Decisions []struct {
		BlockID  string `json:"block_id"`
		Unsure   bool   `json:"unsure"`
		Replaced bool   `json:"replaced"`
	} `json:"decisions"`
}

func readCopyDecisions(t *testing.T, handler http.Handler, reader, key string) (entries, decisions []string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/issues/"+key+"/decisions", nil)
	req.Header.Set("X-Dispatch-User", reader)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET the decisions of %s -> %d: %s", key, rec.Code, rec.Body.String())
	}
	var view copyDecisionsView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode the decisions of %s: %v", key, err)
	}
	for _, e := range view.Entries {
		block, uncertainty := "", "none"
		if e.Document != nil {
			block = e.Document.BlockID
		}
		if e.Uncertainty != nil {
			uncertainty = *e.Uncertainty
		}
		entries = append(entries, block+" "+uncertainty+" "+strconv.FormatBool(e.Replaced))
	}
	for _, d := range view.Decisions {
		decisions = append(decisions, d.BlockID+" "+strconv.FormatBool(d.Unsure)+" "+strconv.FormatBool(d.Replaced))
	}
	slices.Sort(entries)
	slices.Sort(decisions)
	return entries, decisions
}

// copiedWriter answers the login that the copy holds for the person who wrote an issue: a person whom no
// public row names has a made-up one there.
func copiedWriter(t *testing.T, database *store.Store, issue string) string {
	t.Helper()
	var login string
	if err := database.Pool.QueryRow(t.Context(), `select actor->>'id' from events where issue_key = $1 and actor->>'kind' = 'user' order by seq limit 1`, issue).Scan(&login); err != nil {
		t.Fatalf("read who wrote %s: %v", issue, err)
	}
	return login
}

// TestAPrivateProjectsDecisionsReadTheSameFromTheCopy writes, through the server, a private
// project's issue with a document of three decisions: one unsure (uncertainty high, with a reason
// that is prose), one replaced and one sure, so the store holds the values its readers parse as
// value tuples (uncertainty, replaced). The issue's decisions read (GET
// /api/v1/issues/{key}/decisions: api's entries and decisionread's decisions) answers the three
// with their uncertainty and replaced, and after the copy at multiple 2 it answers the same for
// the issue and its replica, where a value a reader cannot parse leaves its decision out; the
// reason's words are gone from the copy.
func TestAPrivateProjectsDecisionsReadTheSameFromTheCopy(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const reason = "PrivateReason7159Delta would change it"
	t.Run("write", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		copyTestPost(t, handler, "/api/v1/projects", `{"key":"PRIVD","name":"Private decisions"}`)
		copyTestPost(t, handler, "/api/v1/issues", `{"project":"PRIVD","title":"Harbour crane calibration","spec":"# Spec\n\nThe crane.\n"}`)
		content := `:::decision{#d1 uncertainty=\"high\" uncertainty_reason=\"` + reason + `\"}\nWe pick the first region.\n:::\n\n` +
			`:::decision{#d2 replaced=\"true\"}\nWe shipped the second region first.\n:::\n\n` +
			`:::decision{#d3 uncertainty=\"low\"}\nWe keep the third region.\n:::\n`
		copyTestPost(t, handler, "/api/v1/issues/PRIVD-1/artifacts", `{"name":"choices.md","content":"`+content+`"}`)
	})
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'PRIVD'`); err != nil {
		t.Fatal(err)
	}
	if _, err := refs.RebuildAll(ctx, database.Pool, text.Origins{}); err != nil {
		t.Fatalf("the server's reference rebuild: %v", err)
	}
	if _, err := graphcensus.Backfill(ctx, database, io.Discard); err != nil {
		t.Fatalf("the server's graph backfill: %v", err)
	}
	var values int
	if err := database.Pool.QueryRow(ctx, `select count(*) from graph_tuples where to_kind = 'value' and kind in ('uncertainty', 'replaced')`).Scan(&values); err != nil {
		t.Fatal(err)
	}
	if values < 3 {
		t.Fatalf("the store holds %d uncertainty and replaced values, want the fixture's 3, so the test reads no value a reader parses", values)
	}

	var entriesBefore, decisionsBefore []string
	t.Run("read the source", func(t *testing.T) {
		entriesBefore, decisionsBefore = readCopyDecisions(t, newCopyTestServer(t, database), "alice", "PRIVD-1")
	})
	wantEntries := []string{"d1 high false", "d2 none true", "d3 low false"}
	wantDecisions := []string{"d1 true false", "d2 false true", "d3 false false"}
	if !slices.Equal(entriesBefore, wantEntries) || !slices.Equal(decisionsBefore, wantDecisions) {
		t.Fatalf("the source's decisions read answers entries %v and decisions %v, want %v and %v", entriesBefore, decisionsBefore, wantEntries, wantDecisions)
	}

	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	if len(rec.PrivateProjects) != 1 {
		t.Fatalf("the copy's record names the private projects %v, want PRIVD's alone", rec.PrivateProjects)
	}
	valuesOf := func(lines []string) []string {
		out := make([]string, len(lines))
		for i, line := range lines {
			_, out[i], _ = strings.Cut(line, " ")
		}
		slices.Sort(out)
		return out
	}
	blocks := func(lines []string) []string {
		out := make([]string, len(lines))
		for i, line := range lines {
			out[i], _, _ = strings.Cut(line, " ")
		}
		slices.Sort(out)
		return out
	}
	t.Run("read the copy", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		for _, key := range []string{rec.PrivateProjects[0] + "-1", rec.PrivateProjects[0] + "-2"} {
			entries, decisions := readCopyDecisions(t, handler, copiedWriter(t, database, key), key)
			if !slices.Equal(valuesOf(entries), valuesOf(wantEntries)) || !slices.Equal(valuesOf(decisions), valuesOf(wantDecisions)) || !slices.Equal(blocks(entries), blocks(decisions)) {
				t.Errorf("the copy's decisions read of %s answers entries %v and decisions %v, want the source's %v and %v under one block each", key, entries, decisions, wantEntries, wantDecisions)
			}
		}
	})
	var held int
	if err := database.Pool.QueryRow(ctx, `select count(*) from graph_tuples where to_id like '%PrivateReason7159Delta%'`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if held != 0 {
		t.Errorf("%d value tuples of the copy still hold the private reason's words", held)
	}
}

var copyVerdictWord = regexp.MustCompile(`[A-Za-z]{3,}`)

// TestAPrivateLensVerdictIsReplacedInItsNodeAndItsTuple writes, through the server, three lenses on
// the spec of an issue of the private project PRIVLENS: one whose verdict is prose and two whose
// verdict a person typed as JSON text, {"status":"ProprietaryHarbor"} and {"do not deploy":true},
// the second of words of the server's code and a value no string. The store holds each verdict in
// its node's attributes, which the lens read takes, and in its verdict value tuple. A lens of the
// public project PUBLENS holds the word ProprietaryHarbor too, so the id rule, which replaces only
// words no public row holds, leaves that word to the text scrub. After the private scrub no private
// lens holds a word of its verdict in its node or in its tuple, so a person's text is prose
// whatever its shape, each holds a verdict of its verdict's length, the public lens keeps its
// verdict, and the private issue's events still name the issue's status as written, a value of the
// server's that the copy keeps in an event.
func TestAPrivateLensVerdictIsReplacedInItsNodeAndItsTuple(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	handler := newCopyTestServer(t, database)
	const (
		prose  = "Keep one region near ProprietaryHarbor."
		typed  = `{"status":"ProprietaryHarbor"}`
		words  = `{"do not deploy":true}`
		public = "ProprietaryHarbor stays in the open."
	)
	copyTestPost(t, handler, "/api/v1/projects", `{"key":"PUBLENS","name":"Public lenses"}`)
	copyTestPost(t, handler, "/api/v1/projects", `{"key":"PRIVLENS","name":"Private lenses"}`)
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'PRIVLENS'`); err != nil {
		t.Fatalf("mark PRIVLENS private: %v", err)
	}
	issueOf := func(project string) string {
		var issue struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(copyTestPost(t, handler, "/api/v1/issues", `{"project":"`+project+`","title":"Lens target","spec":"The spec."}`), &issue); err != nil {
			t.Fatal(err)
		}
		return issue.Key
	}
	lensOn := func(issue, verdict string) string {
		body, err := json.Marshal(map[string]any{"on": "dispatch://" + issue + "/spec", "kind": "trade-off", "verdict": verdict})
		if err != nil {
			t.Fatal(err)
		}
		var lens struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(copyTestPost(t, handler, "/api/v1/issues/"+issue+"/lenses", string(body)), &lens); err != nil || lens.ID == "" {
			t.Fatalf("decode the lens on %s (%v): %q", issue, err, lens.ID)
		}
		return lens.ID
	}
	publicLens := lensOn(issueOf("PUBLENS"), public)
	privateIssue := issueOf("PRIVLENS")
	privateLenses := map[string]string{lensOn(privateIssue, prose): prose, lensOn(privateIssue, typed): typed, lensOn(privateIssue, words): words}
	var status string
	if err := database.Pool.QueryRow(ctx, `select status from issues where key = $1`, privateIssue).Scan(&status); err != nil {
		t.Fatal(err)
	}

	_, ids, err := scrubPrivateData(ctx, database, nil, 13, nil)
	if err != nil {
		t.Fatalf("scrubPrivateData: %v", err)
	}
	verdicts := func(lens string) (node, tuple string) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `
			select n.attributes->>'verdict', t.to_id from graph_nodes n
			join graph_tuples t on t.from_kind = n.kind and t.from_id = n.id and t.kind = 'verdict' and t.to_kind = 'value'
			where n.kind = 'lens' and n.id = $1`, lens).Scan(&node, &tuple); err != nil {
			t.Fatalf("read the verdict of the lens %s after the scrub: %v", lens, err)
		}
		return node, tuple
	}
	for lens, verdict := range privateLenses {
		node, tuple := verdicts(lens)
		for where, held := range map[string]string{"node's attributes": node, "verdict tuple": tuple} {
			if len(held) != len(verdict) {
				t.Errorf("the private lens %s holds the verdict %q in its %s after the scrub, want one of %d bytes", lens, held, where, len(verdict))
			}
			for _, word := range copyVerdictWord.FindAllString(verdict, -1) {
				if strings.Contains(held, word) {
					t.Errorf("the private lens %s holds the verdict %q in its %s after the scrub, which keeps %q of %q", lens, held, where, word, verdict)
				}
			}
		}
	}
	if node, tuple := verdicts(publicLens); node != public || tuple != public {
		t.Errorf("the public lens holds the verdict %q in its node and %q in its tuple after the scrub, want %q in both", node, tuple, public)
	}
	var named bool
	if err := database.Pool.QueryRow(ctx, `select exists (select 1 from events where issue_key = $1
		and jsonb_path_exists(payload, 'strict $.**.status ? (@ == $s)', jsonb_build_object('s', $2::text)))`,
		ids.key("PRIVLENS")+strings.TrimPrefix(privateIssue, "PRIVLENS"), status).Scan(&named); err != nil {
		t.Fatal(err)
	}
	if !named {
		t.Errorf("no event of the private issue names its status %q after the scrub, want the server's value kept in its events", status)
	}
}

func goStringConsts(t *testing.T, dir, prefix, typ string) map[string]string {
	t.Helper()
	out := map[string]string{}
	files, err := gosource.ParseDir(token.NewFileSet(), dir, gosource.AllNonTest)
	if err != nil {
		t.Fatalf("UNKNOWN: %v", err)
	}
	for _, file := range files {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				value := spec.(*ast.ValueSpec)
				typed := false
				if ident, ok := value.Type.(*ast.Ident); ok && typ != "" && ident.Name == typ {
					typed = true
				}
				for i, name := range value.Names {
					if i >= len(value.Values) || (!typed && (prefix == "" || !strings.HasPrefix(name.Name, prefix))) {
						continue
					}
					if literal, ok := value.Values[i].(*ast.BasicLit); ok && literal.Kind == token.STRING {
						if s, err := strconv.Unquote(literal.Value); err == nil {
							out[name.Name] = s
						}
					}
				}
			}
		}
	}
	return out
}

// TestEveryAttributeOfAPrivateNodeIsClassified holds the value-tuple scrub's classes to the
// server's code. For each node table whose tuples the copy reads (ValueTuplesOf): one that holds
// the store's attribute nodes (schemanodes.KindAttribute) has its attributes typed by them, so
// every kind pmdoc declares (pmdoc.BlockAttributeKind) is in copyAttributeKinds; any other is
// written by the store packages whose code inserts its rows, and every attribute those packages
// name (their Attribute constants) is in copyStoreAttributes, as prose or kept with a reason.
// It fails naming each attribute and kind no class names, and each kept class with no reason.
func TestEveryAttributeOfAPrivateNodeIsClassified(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const dispatchDir = "../internal/dispatch"

	kinds := goStringConsts(t, filepath.Join(dispatchDir, "pmdoc"), "", "BlockAttributeKind")
	if len(kinds) == 0 {
		t.Fatal("pmdoc declares no BlockAttributeKind, so the test reads none")
	}
	for name, kind := range kinds {
		if _, ok := copyAttributeKinds[pmdoc.BlockAttributeKind(kind)]; !ok {
			t.Errorf("pmdoc declares the attribute kind %s (%q), which copyAttributeKinds does not classify: a private node's value of that kind would be read by its content alone", name, kind)
		}
	}
	for kind := range copyAttributeKinds {
		if !slices.Contains(slices.Collect(maps.Values(kinds)), string(kind)) {
			t.Errorf("copyAttributeKinds classifies %q, which pmdoc declares no BlockAttributeKind for", kind)
		}
	}

	inserts := regexp.MustCompile(`(?i)insert\s+into\s+(?:public\.)?([a-z_]+)`)
	writers := map[string][]string{}
	if err := filepath.WalkDir(dispatchDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range inserts.FindAllStringSubmatch(string(body), -1) {
			if dir := filepath.Dir(path); !slices.Contains(writers[m[1]], dir) {
				writers[m[1]] = append(writers[m[1]], dir)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("read the server's code: %v", err)
	}

	classified := map[string]bool{}
	for _, nodes := range slices.Sorted(maps.Keys(nodeTuples())) {
		var typed bool
		if err := database.Pool.QueryRow(ctx, `select exists (select 1 from `+quoteIdent(nodes)+` where kind = $1)`, schemanodes.KindAttribute).Scan(&typed); err != nil {
			t.Fatalf("read the attribute nodes of %s: %v", nodes, err)
		}
		if typed {
			t.Logf("%s holds the store's attribute nodes, which type its attributes", nodes)
			continue
		}
		classes, ok := copyStoreAttributes[nodes]
		if !ok {
			t.Errorf("%s holds no attribute node, and copyStoreAttributes classifies none of its attributes", nodes)
			continue
		}
		classified[nodes] = true
		named := map[string]bool{}
		for _, dir := range writers[nodes] {
			for constant, attribute := range goStringConsts(t, dir, "Attribute", "") {
				named[attribute] = true
				if _, ok := classes[attribute]; !ok {
					t.Errorf("%s writes %s, and names its attribute %s (%q), which copyStoreAttributes[%q] does not classify as prose or kept", dir, nodes, constant, attribute, nodes)
				}
			}
		}
		if len(named) == 0 {
			t.Errorf("no package of the server that writes %s (%v) names an attribute, so the test reads none", nodes, writers[nodes])
		}
		for _, attribute := range slices.Sorted(maps.Keys(classes)) {
			if class := classes[attribute]; !class.Prose && strings.TrimSpace(class.Why) == "" {
				t.Errorf("copyStoreAttributes[%q] keeps %q with no reason", nodes, attribute)
			}
		}
	}
	for nodes := range copyStoreAttributes {
		if !classified[nodes] {
			t.Errorf("copyStoreAttributes classifies %s, which is no node table without attribute nodes that a rule names (ValueTuplesOf)", nodes)
		}
	}
}

func replacePrivateMarkdown(src string, seed uint64) string {
	copied, err := newCopyDocumentText(copyVersionMaps{seed: seed}, "document", true).version(src)
	if err != nil {
		return ""
	}
	return copied
}

func TestPrivateMarkdownKeepsCheckProtocolWithoutKeepingProse(t *testing.T) {
	t.Parallel()
	const marker = "PrivateCheckQuokka7159"
	const markdown = ":::check{#quokkacheck surface=\"cli\" when=\"after_merge\" run=\"run " + marker + "\" negative_control=\"break " + marker + "\"}\nBody " + marker + ".\n:::\n"
	out := replacePrivateMarkdown(markdown, 31)
	if len(out) != len(markdown) || strings.Count(out, "\n") != strings.Count(markdown, "\n") || strings.Contains(out, marker) {
		t.Fatalf("the private check changed byte or line counts, or retained prose: %q", out)
	}
	tree, err := pmdoc.ParseRendering(out)
	if err != nil {
		t.Fatal(err)
	}
	var checks []*pmdoc.Node
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "check" {
			checks = append(checks, node)
		}
		return true
	})
	if len(checks) != 1 || checks[0].ID() != "quokkacheck" ||
		checks[0].Attrs.Block["surface"] != "cli" || checks[0].Attrs.Block["when"] != "after_merge" {
		t.Fatalf("the scrubbed check lost its protocol: %+v", checks)
	}
	ids := &copyPrivateIDs{words: map[string]string{"quokkacheck": "zebracranes"}}
	rewritten, err := newCopyDocumentText(copyVersionMaps{ids: ids, seed: 31}, "document", true).version(markdown)
	if err != nil || strings.Contains(rewritten, "quokkacheck") || !strings.Contains(rewritten, "#zebracranes ") || strings.Contains(rewritten, marker) {
		t.Fatalf("the check's private identifier was not rewritten with its row identity: %q, %v", rewritten, err)
	}
}

// A private version's identities and references take their shared maps' complete images, where
// a reference names its block's id percent-encoded and its project's key, whatever their width:
// the copy differs from the source by exactly the bytes those images add or take away, keeps every
// line, enum and line ending, and its prose is equal-length made-up text.
func TestPrivateVersionCopyAccountsForMappedIdentityWidths(t *testing.T) {
	t.Parallel()
	const marker = "PrivateWidthQuokka7159"
	const source = ":::check{#quokkacheck surface=\"api\" run=\"" + marker + "\"}\r\n" + marker + "\r\n:::\r\n\r\n" +
		":::plan_task{id=\"猫猫\" needs=\"dispatch://PRIVW-1/spec#b-%E7%8C%AB%E7%8C%AB dispatch://PRIVW-1/spec#b-quokkacheck\" issue=\"dispatch://PRIVW-2\"}\r\nDo " + marker + ".\r\n:::\r\n"
	maps := copyVersionMaps{
		ids:  &copyPrivateIDs{words: map[string]string{"quokkacheck": "zebracrane", "猫猫": "nekoneko"}},
		keys: []copyRename{{old: "PRIVW", new: "QZXBTW"}},
		seed: 31,
	}
	copied, err := newCopyDocumentText(maps, "document", true).version(source)
	if err != nil {
		t.Fatalf("copy a valid private version with unequal identity widths: %v", err)
	}
	keyGrowth := len("QZXBTW") - len("PRIVW")
	idGrowth := len("zebracrane") - len("quokkacheck")
	want := len(source) + idGrowth +
		len("#nekoneko") - len(`id="猫猫"`) +
		len("nekoneko") - len("%E7%8C%AB%E7%8C%AB") +
		idGrowth + 3*keyGrowth
	if len(copied) != want || strings.Count(copied, "\n") != strings.Count(source, "\n") || strings.Count(copied, "\r\n") != strings.Count(source, "\r\n") {
		t.Errorf("the copy holds %d bytes in %d lines, want exactly %d in %d: %q", len(copied), strings.Count(copied, "\n"), want, strings.Count(source, "\n"), copied)
	}
	for _, private := range []string{marker, "quokkacheck", "猫猫", "PRIVW", "%E7%8C%AB"} {
		if strings.Contains(copied, private) {
			t.Errorf("the copy keeps %q: %q", private, copied)
		}
	}
	blocks, err := pmdoc.VersionSource(copied)
	if err != nil {
		t.Fatal(err)
	}
	var typed []pmdoc.SourceBlock
	for _, block := range blocks {
		if block.Typed != nil {
			typed = append(typed, block)
		}
	}
	if len(typed) != 2 || typed[0].SavedID != "zebracrane" || typed[1].SavedID != "nekoneko" {
		t.Fatalf("the copy reads typed blocks %+v, want the mapped check and task", typed)
	}
	surfaceKept := false
	for _, attribute := range typed[0].Typed.Attributes {
		surfaceKept = surfaceKept || attribute.Name == "surface" && attribute.Value == "api" && attribute.Kind == string(pmdoc.BlockAttributeEnum)
	}
	if !surfaceKept {
		t.Errorf("the copied check lost its enum surface: %+v", typed[0].Typed.Attributes)
	}
	for _, attribute := range typed[1].Typed.Attributes {
		if attribute.Name == "needs" && attribute.Value != "dispatch://QZXBTW-1/spec#b-nekoneko dispatch://QZXBTW-1/spec#b-zebracrane" ||
			attribute.Name == "issue" && attribute.Value != "dispatch://QZXBTW-2" {
			t.Errorf("the copied task's %s reads %q, not the mapped references", attribute.Name, attribute.Value)
		}
	}
}

func TestPrivateMarkdownScrubsDirectiveExamplesAsProse(t *testing.T) {
	t.Parallel()
	const marker = "PrivateCodeQuokka7159"
	const source = "```markdown\n:::check{#" + marker + " surface=\"cli\"}\n" + marker + "\n:::\n```\n"
	out := replacePrivateMarkdown(source, 31)
	if strings.Contains(out, marker) || strings.Contains(out, ":::check") || len(out) != len(source) {
		t.Fatalf("the copy retained a directive-shaped code example: %q", out)
	}
}

func TestPrivateOwnerPlanDeclarationsKeepWorkflowConsumerJoins(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const project, issue = "OPLAN", "OPLAN-1"
	const role, task, modelName = "release", "work", "quokkamodel"
	const planID = "14671590-1234-4234-8234-123456789abc"
	const runID = "24671590-1234-4234-8234-123456789abc"
	var artifact string
	t.Run("write the owner plan", func(t *testing.T) {
		writeSmallCopySource(t, database, project, 1)
		handler := newCopyTestServer(t, database)
		copyTestPost(t, handler, "/api/v1/issues/"+issue+"/artifacts",
			`{"name":"plan.md","content":":::plan_role{#release type=\"testing\" model=\"quokkamodel\"}\nPrivateOwnerRoleQuokka7159.\n:::\n\n:::plan_task{#work steps=\"release:ship+tester reviewer\"}\nPrivateOwnerTaskQuokka7159.\n:::\n"}`)
		if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and role = 'plan'`, issue).Scan(&artifact); err != nil {
			t.Fatal(err)
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	at := time.Now().UTC().Add(-time.Minute)
	actor := model.Actor{Kind: "session", ID: "legion-daemon:" + project, Proven: true}
	if _, _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
		ID: planID, Issue: issue, Project: new(project), Source: new("owner"), Generation: new(int64(1)),
		Document: workflowstore.PlanDocument{ArtifactID: artifact, Version: 1},
		Tasks:    []workflowstore.PlanTask{{ID: task, BlockID: task, Steps: []string{"release:ship+tester", "reviewer"}}},
	}, actor, at); err != nil {
		t.Fatal(err)
	}
	if _, _, err := workflowstore.PutStep(ctx, tx, workflowstore.StepWrite{
		ID: runID, Issue: issue, Project: new(project), Task: new(task), Kind: new("step"), Role: new(role),
		Type: new("testing"), Model: new(modelName), Generation: new(int64(1)), Place: new(1), StartedAt: &at,
	}, actor, at); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = $1`, project); err != nil {
		t.Fatal(err)
	}
	record, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 2, SkipMigrate: true, RecoveryPoint: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	for replica := range 2 {
		key := replicaKey(t, record.PrivateProjects[0]+"-1", 1, replica)
		plan, err := workflowstore.NewestPlan(ctx, database.Pool, key)
		if err != nil {
			t.Fatal(err)
		}
		runs, err := workflowstore.IssueSteps(ctx, database.Pool, key)
		if err != nil {
			t.Fatal(err)
		}
		if plan == nil || plan.Source != "owner" || plan.Document == nil || len(plan.Tasks) != 1 || len(runs) != 1 {
			t.Fatalf("%s lost its owner plan or run: plan=%+v runs=%+v", key, plan, runs)
		}
		run := runs[0]
		if run.Role == role || run.Type != "testing" || run.Task != plan.Tasks[0].ID {
			t.Errorf("%s lost its mapped workflow identity: plan=%+v run=%+v", key, plan, run)
		}
		stored, err := versions.Text(ctx, database.Pool, plan.Document.ArtifactID, plan.Document.Version)
		if err != nil {
			t.Fatal(err)
		}
		tree, err := docs.ReadStoredVersion(stored)
		if err != nil {
			t.Fatal(err)
		}
		var roles, tasks []*pmdoc.Node
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			switch node.Type {
			case "plan_role":
				roles = append(roles, node)
			case "plan_task":
				tasks = append(tasks, node)
			}
			return true
		})
		if len(roles) != 1 || len(tasks) != 1 {
			t.Fatalf("%s's stored owner plan lost its declarations: roles=%d tasks=%d", key, len(roles), len(tasks))
		}
		if roles[0].ID() != run.Role || roles[0].Attrs.Block["type"] != run.Type || roles[0].Attrs.Block["model"] != run.Model {
			t.Errorf("%s's document role does not join its testing run: id=%q attributes=%+v run=%+v", key, roles[0].ID(), roles[0].Attrs.Block, run)
		}
		steps, holdsSteps := tasks[0].Attrs.Block["steps"].(string)
		if tasks[0].ID() != plan.Tasks[0].BlockID || !holdsSteps || !slices.Equal(strings.Fields(steps), plan.Tasks[0].Steps) {
			t.Errorf("%s's document task does not join its registered plan: id=%q attributes=%+v task=%+v", key, tasks[0].ID(), tasks[0].Attrs.Block, plan.Tasks[0])
		}
		if strings.Contains(stored.Text, "PrivateOwnerRoleQuokka7159") || strings.Contains(stored.Text, "PrivateOwnerTaskQuokka7159") {
			t.Errorf("%s's owner plan keeps private prose", key)
		}
	}
}

// TestAPrivateNodesJSONValuesKeepTheirForm writes a private plan twice, the second time as an edit of
// its text, and two private asks, one answered and one resolved. The scrub replaces the texts in each
// value that is JSON and keeps its fields, numbers, literals and lists, so the server still reads the
// plan's versions and the asks. One private word stands only in the plan's older value, behind an escape.
func TestAPrivateNodesJSONValuesKeepTheirForm(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const project, issue = "JVAL", "JVAL-1"
	const planID, documentID = "34671590-1234-4234-8234-123456789abc", "44671590-1234-4234-8234-123456789abc"
	var answered, resolved string
	t.Run("write", func(t *testing.T) {
		writeSmallCopySource(t, database, project, 1)
		handler := newCopyTestServer(t, database)
		for question, id := range map[string]*string{"Quokka lane?": &answered, "Quokka gate?": &resolved} {
			var ask struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(copyTestPost(t, handler, "/api/v1/issues/"+issue+"/asks",
				`{"question":"`+question+`","urgency":"low","options":[{"label":"Quokka & first","description":"Go on"}]}`), &ask); err != nil {
				t.Fatal(err)
			}
			*id = ask.ID
		}
		copyTestPost(t, handler, "/api/v1/asks/"+answered+"/answer", `{"expected_edited_at":null,"selected":["Quokka & first"]}`)
		copyTestPost(t, handler, "/api/v1/asks/"+resolved+"/resolve", `{"kind":"resolved","reason":"Quokka gate.\nQuokka lane."}`)
	})
	if t.Failed() {
		t.FailNow()
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	at := time.Now().UTC().Add(-time.Minute)
	actor := model.Actor{Kind: "session", ID: "legion-daemon:" + project, Proven: true}
	write := workflowstore.PlanWrite{
		ID: planID, Issue: issue, Project: new(project), Source: new("owner"), Generation: new(int64(1)),
		Document: workflowstore.PlanDocument{ArtifactID: documentID, Version: 1},
		Tasks: []workflowstore.PlanTask{
			{ID: "build", Role: "implementer", Agent: "main&wrenfold", Merges: new(false), Repository: "example/repo", PullRequest: 7, Text: "Quokka build.\nQuokka <second> line."},
			{ID: "check", Role: "tester", Needs: new([]string{"build"}), RolePrompt: new("Quokka prompt.\nQuokka end.")},
		},
	}
	if _, _, err := workflowstore.PutPlan(ctx, tx, write, actor, at); err != nil {
		t.Fatal(err)
	}
	write.Document.Version, write.TextEditBaseVersion = 2, new(1)
	write.Tasks = slices.Clone(write.Tasks)
	write.Tasks[0].Agent = ""
	if _, _, err := workflowstore.PutPlan(ctx, tx, write, actor, at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = $1`, project); err != nil {
		t.Fatal(err)
	}
	documents := func() map[string]string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select kind || ' ' || seq, to_id from workflow_tuples where to_kind = 'value' and from_id = any($1::text[])
			union all
			select kind || ' ' || seq, to_id from graph_tuples where to_kind = 'value' and from_id = any($1::text[])`,
			[]string{planID, answered, resolved})
		if err != nil {
			t.Fatal(err)
		}
		held := map[string]string{}
		var name, value string
		if _, err := pgx.ForEachRow(rows, []any{&name, &value}, func() error {
			held[name] = value
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return held
	}
	written := documents()
	counts := map[string]int{}
	for name, value := range written {
		if copyJSONForm(value) == "" {
			delete(written, name)
			continue
		}
		kind, _, _ := strings.Cut(name, " ")
		counts[kind]++
	}
	for kind, want := range map[string]int{"tasks": 2, "text_edit_receipt": 1, "selected": 1, "resolution": 1} {
		if counts[kind] != want {
			t.Fatalf("the source holds %d %s values that are JSON, want %d", counts[kind], kind, want)
		}
	}

	_, ids, err := scrubPrivateData(ctx, database, nil, 11, nil)
	if err != nil {
		t.Fatal(err)
	}
	scrubbed := documents()
	for name, value := range written {
		got := scrubbed[name]
		if want := copyJSONForm(value); copyJSONForm(got) != want {
			t.Errorf("the scrub made the %s value\n%s\nof\n%s\nwant the form %s", name, got, value, want)
		}
		if held := strings.ToLower(got); strings.Contains(held, "quokka") || strings.Contains(held, "wrenfold") {
			t.Errorf("the %s value keeps a private word: %s", name, got)
		}
	}

	key := ids.key(project) + "-1"
	plans, err := workflowstore.IssuesPlans(ctx, database.Pool, []string{key})
	if err != nil {
		t.Fatal(err)
	}
	if held := plans[key].Versions; len(held) != 2 || len(held[1].Plan.Tasks) != 2 || held[1].Plan.Tasks[0].PullRequest != 7 {
		t.Errorf("the copy reads the plan's versions as %+v, want 2 of 2 tasks, with pull request 7", held)
	}
	var owner string
	if err := database.Pool.QueryRow(ctx, `select owner from projects where key = $1`, ids.key(project)).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	handler := newCopyTestServer(t, database)
	type askRead struct {
		Ask struct {
			State  string `json:"state"`
			Answer struct {
				Selected []string `json:"selected"`
			} `json:"answer"`
			Resolution struct {
				Kind string `json:"kind"`
			} `json:"resolution"`
		} `json:"ask"`
	}
	var answer, resolution askRead
	copyProtocolRead(t, handler, "/api/v1/asks/"+answered, owner, &answer)
	if answer.Ask.State != "answered" || len(answer.Ask.Answer.Selected) != 1 {
		t.Errorf("the copy reads the answered ask as %+v, want one option selected", answer.Ask)
	}
	copyProtocolRead(t, handler, "/api/v1/asks/"+resolved, owner, &resolution)
	if resolution.Ask.State != "resolved" || resolution.Ask.Resolution.Kind != "resolved" {
		t.Errorf("the copy reads the resolved ask as %+v, want its resolution", resolution.Ask)
	}
}

// copyJSONForm answers the JSON document value with "text" for each string, or "" where value is none.
func copyJSONForm(value string) string {
	decoder := json.NewDecoder(strings.NewReader(value))
	decoder.UseNumber()
	var document any
	if !strings.HasPrefix(value, "{") && !strings.HasPrefix(value, "[") || !json.Valid([]byte(value)) || decoder.Decode(&document) != nil {
		return ""
	}
	var form func(any) any
	form = func(v any) any {
		switch v := v.(type) {
		case string:
			return "text"
		case []any:
			for i := range v {
				v[i] = form(v[i])
			}
		case map[string]any:
			for name := range v {
				v[name] = form(v[name])
			}
		}
		return v
	}
	out, _ := json.Marshal(form(document))
	return string(out)
}

func TestPrivateMarkdownKeepsParsedNestedAndLegacyContainers(t *testing.T) {
	t.Parallel()
	const marker = "PrivateContainerQuokka7159"
	for _, tc := range []struct {
		name, source string
		want         []string
	}{
		{
			name: "nested reading",
			source: "::::decision{#outer uncertainty=\"high\"}\n" + marker +
				"\n\n:::reading{#inner}\n" + marker + "\n:::\n::::\n",
			want: []string{"decision", "reading"},
		},
		{
			name: "list",
			source: "- Before.\n\n  :::callout{#listed kind=\"warning\" title=\"" + marker + "\"}\n  " +
				marker + "\n  :::\n",
			want: []string{"callout"},
		},
		{
			name: "quote",
			source: "> :::callout{#quoted kind=\"warning\" title=\"" + marker + "\"}\n> " +
				marker + "\n> :::\n",
			want: []string{"callout"},
		},
		{
			name:   "legacy bare opener",
			source: ":::requirement\n" + marker + "\n:::\n",
			want:   []string{"requirement"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original, err := pmdoc.VersionSource(tc.source)
			if err != nil {
				t.Fatalf("read original stored fixture: %v", err)
			}
			typed := func(blocks []pmdoc.SourceBlock) []pmdoc.SourceBlock {
				var out []pmdoc.SourceBlock
				for _, block := range blocks {
					if block.Typed != nil {
						out = append(out, block)
					}
				}
				return out
			}
			before := typed(original)
			var kinds []string
			for _, block := range before {
				kinds = append(kinds, block.Type)
			}
			if !slices.Equal(kinds, tc.want) {
				t.Fatalf("source does not contain the intended real typed blocks: %v, want %v", kinds, tc.want)
			}
			scrubbed := replacePrivateMarkdown(tc.source, 31)
			parsed, err := pmdoc.VersionSource(scrubbed)
			if err != nil {
				t.Fatalf("read copied stored fixture: %v", err)
			}
			after := typed(parsed)
			if len(after) != len(before) {
				t.Fatalf("the stored-version parser reads %d copied typed blocks, want %d: %+v", len(after), len(before), after)
			}
			for i, block := range before {
				if after[i].Type != block.Type || after[i].SavedID != block.SavedID || after[i].Path != block.Path {
					t.Errorf("copied block %d changed its parsed identity or container path: before=%+v after=%+v", i, block, after[i])
				}
				for _, attr := range block.Typed.Attributes {
					if attr.Kind != string(pmdoc.BlockAttributeEnum) {
						continue
					}
					if !slices.Contains(after[i].Typed.Attributes, attr) {
						t.Errorf("copied block %d lost its typed enum %+v", i, attr)
					}
				}
			}
			if strings.Contains(scrubbed, marker) || len(scrubbed) != len(tc.source) || strings.Count(scrubbed, "\n") != strings.Count(tc.source, "\n") {
				t.Errorf("the copied fixture kept private prose or changed its source size")
			}
		})
	}
}

func TestPrivateCopyKeepsMultibyteDirectiveIdentityJoined(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const sourceID = "猫猫"
	var artifact string
	t.Run("write the private check", func(t *testing.T) {
		writeSmallCopySource(t, database, "MBYTE", 1)
		copyTestPost(t, newCopyTestServer(t, database), "/api/v1/issues/MBYTE-1/artifacts",
			`{"name":"verification.md","content":":::check{#猫猫 surface=\"api\" run=\"PrivateMultibyteQuokka7159\"}\nPrivate body.\n:::\n"}`)
		if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = 'MBYTE-1' and role = 'verification'`).Scan(&artifact); err != nil {
			t.Fatal(err)
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'MBYTE'`); err != nil {
		t.Fatal(err)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 2, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}); err != nil {
		t.Fatalf("copy a valid multibyte check identity: %v", err)
	}
	var replicaArtifact string
	if err := database.Pool.QueryRow(ctx, `select md5($1 || ':1')::uuid::text`, artifact).Scan(&replicaArtifact); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{artifact, replicaArtifact} {
		var mappedID string
		if err := database.Pool.QueryRow(ctx, `select block_id from document_blocks where artifact_id = $1::uuid and type = 'check'`, id).Scan(&mappedID); err != nil {
			t.Fatal(err)
		}
		stored, err := versions.Text(ctx, database.Pool, id, 1)
		if err != nil {
			t.Fatal(err)
		}
		tree, err := docs.ReadStoredVersion(stored)
		if err != nil {
			t.Fatal(err)
		}
		var checks []*pmdoc.Node
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if node.Type == "check" {
				checks = append(checks, node)
			}
			return true
		})
		if mappedID == sourceID || len(checks) != 1 || checks[0].ID() != mappedID || checks[0].Attrs.Block["surface"] != "api" {
			t.Errorf("copied multibyte check does not join its block index: indexed=%q checks=%+v", mappedID, checks)
		}
		if strings.Contains(stored.Text, sourceID) || strings.Contains(stored.Text, "PrivateMultibyteQuokka7159") {
			t.Errorf("the copied multibyte check keeps private identity or prose")
		}
	}
}
