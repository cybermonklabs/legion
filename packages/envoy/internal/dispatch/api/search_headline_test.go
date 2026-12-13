package api

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// searchRowShape is one row of the column shape every search statement's page shares, in the
// order scanSearchRows reads it (search.go, the select of searchPageAndTailReading): the totals, the
// hit's kind and owner, its artifact, its ids, its score, its headline, the text the headline was
// cut from, the row's sentinel pair, here markStart and markEnd, free, the stamp of the text, here
// none, which reads in the base grammar, and last whether the total stopped at searchTotalCap
// (total_capped), here not. The values are a document hit of an issue, which is the shape a
// document whose markdown is missing arrives in; $1 is that row's headline and $2 its text, so one
// call gives the scan a row with a headline and another gives it a row with none.
const searchRowShape = `select 1::int, 1::int, 'document'::text, 'issue'::text,
	'SRCH-1'::text, 'Navigation instruments'::text, 'open'::text,
	null::text, null::text, null::text, null::text,
	'spec'::text, 'spec.md'::text, true,
	'0f3b7c1e-8f0a-4a2b-9c6d-2b1f5a7e4c10'::text, null::text, null::text, 0.42::float8, $1::text, $2::text,
	'` + markStart + `'::text, '` + markEnd + `'::text, true, null::integer, false`

// markStart and markEnd are the first pair of searchSentinelLateralSQL, the one a row whose text
// holds no private-use character is cut and read with.
const (
	markStart = "\uE000"
	markEnd   = "\uE001"
)

// headlineOptionsFor is the options searchHeadlineSelectSQL hands ts_headline for a row whose pair
// is start and stop.
func headlineOptionsFor(start, stop string) string {
	return "StartSel=" + start + ", StopSel=" + stop + ", " + headlineOptions
}

// TestSearchScanTakesARowWithANullHeadline: scanSearchRows dereferenced the headline pointer, so
// one row whose headline is null took the process down for every search on it - a nil-pointer
// panic inside the scan, which no caller recovers (dispatch://INFRA-988). ts_headline answers
// null when the text it is given is null, and the document arm of the search's text join reads
// the latest artifact_versions row alone, so a document whose latest version carries no markdown
// over an earlier one that holds the markdown the keyword leg matched is such a row. The write
// path refuses that shape - a blob version under a document artifact answers
// ARTIFACT_KIND_MISMATCH - so the row is reachable by raw SQL rather than through the API, and
// the scan holds against it anyway: a snippet of nothing is an empty snippet, and the row beside
// it still carries its marks. The display-tree reading of the same headline is asked for here
// too (scanSearchRows' trees), since it reads the headline a second time and a null one is the
// snippet tree of no text.
func TestSearchScanTakesARowWithANullHeadline(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()

	rows, err := database.Pool.Query(ctx, searchRowShape, nil, nil)
	if err != nil {
		t.Fatalf("query the null-headline row: %v", err)
	}
	defer rows.Close()
	response, err := scanSearchRows(rows, "astrolabe", 20, 0, true)
	if err != nil {
		t.Fatalf("scan the null-headline row: %v", err)
	}
	if len(response.Results) != 1 {
		t.Fatalf("scanned %d results, want the one row: %+v", len(response.Results), response.Results)
	}
	if got := response.Results[0].Snippet; got != "" {
		t.Errorf("the null headline became the snippet %q, want none", got)
	}
	if got := response.Results[0].SnippetTree; len(got) != 0 {
		t.Errorf("the null headline became the snippet tree %s, want none", got)
	}
	if got := response.Results[0].Href; got == "" {
		t.Errorf("the row with no headline lost its href: %+v", response.Results[0])
	}

	marked, err := database.Pool.Query(ctx, searchRowShape, markStart+"astrolabe"+markEnd+" & sextant", "astrolabe & sextant")
	if err != nil {
		t.Fatalf("query the headline row: %v", err)
	}
	defer marked.Close()
	response, err = scanSearchRows(marked, "astrolabe", 20, 0, false)
	if err != nil {
		t.Fatalf("scan the headline row: %v", err)
	}
	if len(response.Results) != 1 {
		t.Fatalf("scanned %d results, want the one row: %+v", len(response.Results), response.Results)
	}
	if got, want := response.Results[0].Snippet, "<mark>astrolabe</mark> &amp; sextant"; got != want {
		t.Errorf("the headline became the snippet %q, want %q", got, want)
	}
}

// TestSearchScanReadsTheSnippetOutOfTheTextTheHeadlineWasCutFrom: ts_headline drops the
// punctuation it does not count as words, so for a search of CORE-1 it answers "CORE-1` locally
// please" for the comment "Run `CORE-1` locally please", and the snippet read from that headline
// alone showed the key as prose, and as a reference, where the comment holds it in code
// (a code span). The scan reads the snippet out of the text the headline was cut from, which the
// row carries beside it, so both the HTML snippet and its tree keep the key in its code span.
func TestSearchScanReadsTheSnippetOutOfTheTextTheHeadlineWasCutFrom(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const source = "Run `CORE-1` locally please"
	var headline string
	if err := database.Pool.QueryRow(ctx,
		`select ts_headline('english', search_text($1), websearch_to_tsquery('english', $2), $3)`,
		source, "CORE-1", headlineOptionsFor(markStart, markEnd)).Scan(&headline); err != nil {
		t.Fatalf("cut the headline: %v", err)
	}
	rows, err := database.Pool.Query(ctx, searchRowShape, headline, source)
	if err != nil {
		t.Fatalf("query the headline row: %v", err)
	}
	defer rows.Close()
	response, err := scanSearchRows(rows, "CORE-1", 20, 0, true)
	if err != nil {
		t.Fatalf("scan the headline row: %v", err)
	}
	if len(response.Results) != 1 {
		t.Fatalf("scanned %d results, want the one row: %+v", len(response.Results), response.Results)
	}
	result := response.Results[0]
	if want := "Run `<mark>CORE</mark><mark>-1</mark>` locally please"; result.Snippet != want {
		t.Errorf("the headline %q became the snippet %q, want %q", headline, result.Snippet, want)
	}
	if !strings.Contains(string(result.SnippetTree), `"inlineCode"`) {
		t.Errorf("the snippet tree holds no code span: %s", result.SnippetTree)
	}
}

func TestMathSearchSourceWindowsKeepTheirOriginalBlockContext(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	database := storetest.Open(t)
	_, blocks := apiMathReadingCorpus(t)
	for _, build := range []struct {
		name     string
		creating bool
	}{{"ordinary", false}, {"creating", true}} {
		func() {
			if build.creating {
				defer pmdoc.CreateStagedForTest()()
			}
			for _, form := range []struct {
				name  string
				block int
			}{{"display", 1}, {"fence", len(blocks) - 1}} {
				lines := strings.Split(blocks[form.block], "\n")
				var other []string
				for index, block := range blocks {
					if index != form.block {
						other = append(other, block)
					}
				}
				source := lines[0] + "\n" + strings.Repeat("a ", 3000) + lines[1] + "\n" + lines[2] + "\n\n" + strings.Join(other, "\n\n")
				window := source[1500:5500]
				mathStamp, baseStamp := pmdoc.MathRendererVersion, pmdoc.RendererVersion
				for _, row := range []struct {
					name, kind string
					stamp      *int
					whole      bool
				}{
					{"authored", "comment", nil, build.creating},
					{"math-stamped", "document", &mathStamp, true},
					{"base-stamped", "document", &baseStamp, false},
				} {
					t.Run("search-result: SQL source window "+build.name+" "+form.name+" "+row.name, func(t *testing.T) {
						statement := `select ` + searchSnippetSourceSQL() + `
from (select $1::text as text, $2::integer as stamp) txt
cross join (select $3::text as text) src
cross join (select $4::text as kind) r`
						var got string
						if err := database.Pool.QueryRow(context.Background(), statement, source, row.stamp, window, row.kind).Scan(&got); err != nil {
							t.Fatal(err)
						}
						want := window
						if row.whole {
							want = source
						}
						if got != want {
							t.Fatalf("source window has %d bytes, want %d with whole=%t", len(got), len(want), row.whole)
						}
					})
				}
			}
		}()
	}
}

func compactCutShows(t *testing.T, tree json.RawMessage) string {
	t.Helper()
	var root footnotedTreeNode
	if err := json.Unmarshal(tree, &root); err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	var inline func(footnotedTreeNode)
	inline = func(node footnotedTreeNode) {
		switch node.Type {
		case "math_inline", "math_block", "svg":
			return
		case "hard_break":
			text.WriteByte(' ')
			return
		}
		text.WriteString(node.Text)
		for _, child := range node.Content {
			inline(child)
		}
	}
	var block func(footnotedTreeNode)
	block = func(node footnotedTreeNode) {
		switch node.Type {
		case "math_inline", "math_block", "svg":
			return
		case "paragraph", "heading", "code_block":
			if len(node.Content) > 0 {
				text.WriteByte(' ')
				for _, child := range node.Content {
					inline(child)
				}
			}
			return
		}
		for _, child := range node.Content {
			block(child)
		}
	}
	block(root)
	return strings.Join(strings.Fields(text.String()), " ")
}

func TestMathSearchHeadlineBoundariesKeepWholeFormulas(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	database := storetest.Open(t)
	_, blocks := apiMathReadingCorpus(t)
	sourceOf := func(index int) string {
		if index == 0 {
			line := blocks[0]
			return line[strings.IndexByte(line, '$')+1 : strings.LastIndexByte(line, '$')]
		}
		return strings.Split(blocks[index], "\n")[1]
	}
	filler := strings.TrimSpace(strings.Repeat("filler ", 30))
	var evidence []map[string]any
	for _, record := range []struct {
		name, file, form string
		block            int
		ending           bool
	}{
		{"display ends", "display-end", "display-formula", 1, true},
		{"display starts", "display-start", "display-formula", 1, false},
		{"fence ends", "fence-end", "math-fence", len(blocks) - 1, true},
		{"fence starts", "fence-start", "math-fence", len(blocks) - 1, false},
		{"inline ends", "inline-end", "inline-formula", 0, true},
		{"inline starts", "inline-start", "inline-formula", 0, false},
	} {
		t.Run("search-result: SQL headline cuts "+record.name, func(t *testing.T) {
			raw, err := os.ReadFile("../pmdoc/testdata/corpus/math-search-cut-" + record.file + ".md")
			if err != nil {
				t.Fatal(err)
			}
			source := strings.TrimSuffix(string(raw), "\n")
			formulaSource := `\text{` + filler + `} ` + sourceOf(record.block)
			sourceAt := strings.Index(source, formulaSource)
			if sourceAt < 0 {
				t.Fatalf("record holds no target source %q", formulaSource)
			}
			var headline string
			if err := database.Pool.QueryRow(context.Background(),
				`select ts_headline('english', search_text($1), websearch_to_tsquery('english', $2), $3)`,
				source, "anchor", headlineOptionsFor(markStart, markEnd)).Scan(&headline); err != nil {
				t.Fatal(err)
			}
			plain := strings.NewReplacer(markStart, "", markEnd, "").Replace(headline)
			from := strings.Index(source, plain)
			to := from + len(plain)
			inside := func(at int) bool { return sourceAt < at && at < sourceAt+len(formulaSource) }
			if from < 0 || record.ending && !inside(to) || !record.ending && !inside(from) {
				t.Fatalf("headline [%d,%d) does not cut inside formula source [%d,%d): %q", from, to, sourceAt, sourceAt+len(formulaSource), headline)
			}
			if pmdoc.WritesMath(nil) {
				t.Fatal("ordinary measurement requires math creation to be disabled")
			}
			ordinaryGrammar := pmdoc.DisplayGrammarNow()
			ordinarySnippet := pmdoc.SearchSnippet(headline, source, markStart, markEnd, pmdoc.DisplayBody, ordinaryGrammar)
			ordinaryTree := pmdoc.DisplaySnippetJSON(ordinarySnippet, markStart, markEnd, pmdoc.DisplayBody, ordinaryGrammar)
			var snippet string
			var tree json.RawMessage
			func() {
				defer pmdoc.CreateStagedForTest()()
				held := mathCutTreeSources(t, displaymodel.DisplayTree(pmdoc.DisplayJSON(source, pmdoc.DisplayBody)))
				for index := range blocks {
					expected := sourceOf(index)
					if index == record.block {
						expected = formulaSource
					}
					if !slices.Contains(held, expected) {
						t.Fatalf("record formulas %q omit corpus source %q", held, expected)
					}
				}
				grammar := pmdoc.DisplayGrammarNow()
				snippet = pmdoc.SearchSnippet(headline, source, markStart, markEnd, pmdoc.DisplayBody, grammar)
				tree = pmdoc.DisplaySnippetJSON(snippet, markStart, markEnd, pmdoc.DisplayBody, grammar)
			}()
			sources := mathCutTreeSources(t, displaymodel.DisplayTree(tree))
			want := []string{}
			intact := []string{}
			if record.form == "math-fence" {
				want = []string{formulaSource}
				intact = []string{record.form}
			} else if !bytes.Equal(tree, ordinaryTree) {
				t.Fatalf("cut tree = %s, want ordinary tree %s", tree, ordinaryTree)
			}
			if !slices.Equal(sources, want) {
				t.Fatalf("snippet formulas = %q, want %q", sources, want)
			}
			shows, ordinary := compactCutShows(t, tree), compactCutShows(t, ordinaryTree)
			t.Logf("query=anchor\nsource=%q\nheadline=%q\ncreating_snippet=%q\nordinary_snippet=%q\nshows=%q\nordinary=%q\ncreated_tree=%s\nordinary_tree=%s",
				source, headline, snippet, ordinarySnippet, shows, ordinary, tree, ordinaryTree)
			entry := map[string]any{
				"name": record.name, "source": source, "query": "anchor", "actual_headline": headline,
				"actual_snippet": snippet, "created_tree": tree, "ordinary_snippet": ordinarySnippet,
				"ordinary_tree": ordinaryTree, "intact": intact, "intact_math_sources": want,
				"shows": shows, "ordinary": ordinary,
			}
			if len(want) > 0 {
				entry["sources"] = map[string][]string{record.form: want}
			}
			evidence = append(evidence, entry)
		})
	}
	if output := os.Getenv("DISPATCH_TEST_MATH_BOUNDARIES"); output != "" && !t.Failed() {
		encoded, err := json.MarshalIndent(evidence, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(output, encoded, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMathSearchRouteKeepsSQLWindowContext(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	_, blocks := apiMathReadingCorpus(t)
	line := blocks[0]
	inline := line[strings.IndexByte(line, '$') : strings.LastIndexByte(line, '$')+1]
	fences := strings.Split(blocks[1], "\n")
	formula := `\text{` + strings.Repeat("padding ", 400) + "anchor " + inline + " " + strings.Repeat("padding ", 400) + "}"
	body := blocks[0] + "\n\n" + fences[0] + "\n" + formula + "\n" + fences[2] + "\n\n" + strings.Join(blocks[2:], "\n\n")
	for _, build := range []struct {
		name     string
		creating bool
	}{{"ordinary", false}, {"creating", true}} {
		func() {
			if build.creating {
				defer pmdoc.CreateStagedForTest()()
			}
			t.Run("search-result: SQL window cuts both sides inside a formula on "+build.name, func(t *testing.T) {
				handler := newTestHandler(t)
				issue := createInteractionIssue(t, handler, "MATHCTX", "Math source context", "A spec.")
				comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": body}, "alice")
				answer := treesRequest(t, handler, "/api/v1/search?q=anchor&kind=comment", true)
				response := decodeBody[displaymodel.SearchResponse](t, answer)
				for _, hit := range response.Results {
					if hit.Kind != "comment" || hit.ID != comment.ID {
						continue
					}
					t.Logf("query=anchor\nsource=%q\nsnippet=%q\ntree=%s", body, hit.Snippet, hit.SnippetTree)
					var root footnotedTreeNode
					if err := json.Unmarshal(hit.SnippetTree, &root); err != nil {
						t.Fatal(err)
					}
					var sources []string
					var visit func(footnotedTreeNode)
					visit = func(node footnotedTreeNode) {
						if node.Type == "math_inline" || node.Type == "math_block" {
							var source strings.Builder
							for _, child := range node.Content {
								source.WriteString(child.Text)
							}
							sources = append(sources, node.Type+" "+source.String())
							return
						}
						for _, child := range node.Content {
							visit(child)
						}
					}
					visit(root)
					want := []string{"math_block " + formula}
					if build.creating && !slices.Equal(sources, want) || !build.creating && len(sources) != 0 {
						t.Fatalf("creating=%t: snippet formulas = %q", build.creating, sources)
					}
					return
				}
				t.Fatalf("search found no comment %s: %s", comment.ID, answer.Body.String())
			})
		}()
	}
}
