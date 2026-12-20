package main

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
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

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// copyDecisionsView is what the test reads of GET /api/v1/issues/{key}/decisions: api's entries
// and decisionread's decisions, each by its block.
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

// readCopyDecisions answers the decisions read of issue key as alice, each entry and each decision
// as "block uncertainty replaced", sorted.
func readCopyDecisions(t *testing.T, handler http.Handler, key string) (entries, decisions []string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/issues/"+key+"/decisions", nil)
	req.Header.Set("X-Dispatch-User", "alice")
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

// TestAPrivateProjectsDecisionsReadTheSameFromTheCopy writes, through the server, a private
// project's issue with a document of three decisions: one unsure (uncertainty high, with a reason
// that is prose), one replaced and one sure, so the store holds the values its readers parse as
// value tuples (uncertainty, replaced). The issue's decisions read (GET
// /api/v1/issues/{key}/decisions: api's entries and decisionread's decisions) answers the three
// with their uncertainty and replaced, and after the copy at multiple 2 it answers the same for
// the issue and its replica, where a value a reader cannot parse leaves its decision out; the
// reason's words are gone from the copy.
func TestAPrivateProjectsDecisionsReadTheSameFromTheCopy(t *testing.T) {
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
		entriesBefore, decisionsBefore = readCopyDecisions(t, newCopyTestServer(t, database), "PRIVD-1")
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
	// The id rule gives a private project a key of its own and a block of its documents an id of
	// its own, so the copy's read answers the source's values under the copy's names: each entry's
	// block is a decision's block, and the values are the source's.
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
			entries, decisions := readCopyDecisions(t, handler, key)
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

// goStringConsts answers each string constant of the non-test Go files of dir whose name has
// prefix, or whose declared type is typ, by name.
func goStringConsts(t *testing.T, dir, prefix, typ string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, file := range parseNonTestGo(t, token.NewFileSet(), dir) {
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

// parseNonTestGo parses every non-test Go file of dir.
func parseNonTestGo(t *testing.T, fset *token.FileSet, dir string) []*ast.File {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("UNKNOWN: read %s: %v", dir, err)
	}
	var files []*ast.File
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("UNKNOWN: parse %s/%s: %v", dir, name, err)
		}
		files = append(files, file)
	}
	return files
}

// TestEveryAttributeOfAPrivateNodeIsClassified holds the value-tuple scrub's classes to the
// server's code. For each node table whose tuples the copy reads (ValueTuplesOf): one that holds
// the store's attribute nodes (schemanodes.KindAttribute) has its attributes typed by them, so
// every kind pmdoc declares (pmdoc.BlockAttributeKind) is in copyAttributeKinds; any other is
// written by the store packages whose code inserts its rows, and every attribute those packages
// name (their Attribute constants) is in copyStoreAttributes, as prose or kept with a reason. It
// fails naming each attribute and kind no class names, and each class that names none.
func TestEveryAttributeOfAPrivateNodeIsClassified(t *testing.T) {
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

	// writers is each package directory under dispatchDir whose non-test code inserts into a table.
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
			if !named[attribute] {
				t.Errorf("copyStoreAttributes[%q] classifies %q, which no package that writes %s names", nodes, attribute, nodes)
			}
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
