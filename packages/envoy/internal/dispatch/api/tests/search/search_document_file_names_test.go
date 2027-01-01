//go:build testhooks

package search_test

import (
	"cmp"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

func fileNameForms(stem, ending string) []string {
	underscored := strings.ReplaceAll(stem, "-", "_")
	return []string{
		stem + ending,
		stem,
		underscored + ending,
		`"` + stem + ending + `"`,
		`"` + stem + `"`,
	}
}

func searchAnswerOf(t *testing.T, handler http.Handler, login string, query url.Values) displaymodel.SearchResponse {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/search?"+query.Encode(), nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("search %s as %s: status=%d body=%s", query.Encode(), login, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[displaymodel.SearchResponse](t, response)
}

func searchHitsOf(body displaymodel.SearchResponse) []string {
	hits := make([]string, 0, len(body.Results))
	for _, result := range body.Results {
		hits = append(hits, result.Kind+"/"+result.ID)
	}
	return hits
}

func searchHitsNamedOf(body displaymodel.SearchResponse) string {
	named := make([]string, 0, len(body.Results))
	for _, result := range body.Results {
		hit := result.Kind + "/" + result.ID
		if result.Artifact != nil {
			hit += " " + result.Artifact.Name
		}
		if result.Issue != nil {
			hit += " of " + result.Issue.Key
		}
		named = append(named, fmt.Sprintf("%s (rank %.6f)", hit, result.Rank))
	}
	return "[" + strings.Join(named, ", ") + "]"
}

// A document is found by its file name. The first five names below have the shapes of the names
// whose whole file name, searched with its ending in four live searches, found none of their
// documents, while the name without its ending found each one first (dispatch://INFRA-7302/comment/cce61311-6ae2-4f1a-9bc0-55b7fc47901e).
// Each name is searched with its ending and without, with its dashes written as underscores, and
// in quotes as the document writes it, with its ending and without. PostgreSQL reads
// `lq73-reindex-playbook.md` and `lq73_reindex_playbook.md` as one word each, and
// `lq73-reindex-playbook` as the whole name and its three parts. `Kettle.js upgrade.md` loses only
// the `.md` of its last word: the `.js` of its first word stays, as the stored name keeps it. Where
// an issue's text writes the file name, a quoted name has other hits, and the document meets the
// quotes in its own name.
// The first two documents' texts hold a word of their names; the other three hold none of them, so
// only their names can find them. Issues and comments write the names' words and the file names
// themselves in their texts, so the keyword list has hits of its own. The documents' own issues
// hold no word of their names: an issue that is a hit stands directly above the highest of its own
// documents, a rule of its own. For each form of each name, a keyword-only search lists a document
// whose name no other document has in its first three. `Quokka .md` has a space before its ending:
// its stored name is `quokka`, and a search reads the name so too. `pelican-tide-tables.markdown`
// has the longer ending. Neither text holds a word of its name.
// Of documents with the same name, the one that the keyword score ranks higher comes first, and the
// newest comes first among equals, so a keyword-only search lists that one in its first three and
// the others after it: of two vault-rotation-notes.md, the older one, whose text writes the name
// and its words, comes before the newer one, whose text holds none of them; of three
// orrery-sextant-log.md on three issues, whose texts are of one length and hold none, the newest
// comes first. A search with the meaning half finds each of them; this test server finds nothing
// by meaning, so it shows no place that the meaning list moves
// (dispatch://INFRA-7302/comment/964ddb2e-4074-4b08-a244-44926fa9639c).
func TestADocumentIsFoundByItsFileName(t *testing.T) {
	t.Parallel()
	aDocumentIsFoundByItsFileName(t, kindLists)
}

// TestADocumentIsFoundByItsFileNameOnTheOneKeywordList asks the same with
// DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestADocumentIsFoundByItsFileNameOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	aDocumentIsFoundByItsFileName(t, oneList)
}

func aDocumentIsFoundByItsFileName(t *testing.T, lists searchkit.SearchKeywordListsForTest) {
	t.Helper()
	handler, database, _ := testserver.NewTestServer(t, serverOnLists(lists))
	const project = "RFILE"
	home := apitest.CreateInteractionIssue(t, handler, project, "Quarter plans", "The plan for the quarter.").Key
	other := apitest.CreateSearchIssue(t, handler, project, "Index upkeep", "Weekly upkeep of the index.")
	third := apitest.CreateSearchIssue(t, handler, project, "Bearing checks", "Checks of the bearings.")
	create := func(owner, stem, text string) string {
		return testserver.CreateIssueDocument(t, handler, owner, stem+".md", text).ID
	}
	runbook := create(home, "lq73-reindex-playbook", "# Steps\n\nReindex the table after the refresh finishes.\n")
	lantern := create(home, "lantern-and-gate-design", "# Choices\n\nThe lantern hangs on the left.\n")
	sketch := create(home, "sketch-quorum", "# Draft\n\nA first cut of the ranking, kept for the record.\n")
	kettle := create(home, "Kettle.js upgrade", "# Plan\n\nBump the runtime after the freeze.\n")
	ideas := create(home, "harbor-ideas-tern", "# Notes\n\nWhat the survey proposed, kept for the record.\n")
	worded := create(home, "vault-rotation-notes", "# Rotation\n\nRotate as vault-rotation-notes.md and vault_rotation_notes.md say: the rotation notes of the vault.\n")
	unworded := create(other, "vault-rotation-notes", "# Keys\n\nThe first way, before the queue.\n")
	oldest := create(home, "orrery-sextant-log", "# Bearings\n\nTaken at dawn.\n")
	older := create(other, "orrery-sextant-log", "# Bearings\n\nTaken at noon.\n")
	newest := create(third, "orrery-sextant-log", "# Bearings\n\nTaken at dusk.\n")
	spaced := create(home, "Quokka ", "# Notes\n\nKept for the record.\n")
	tables := testserver.CreateIssueDocument(t, handler, home, "pelican-tide-tables.markdown", "# Tables\n\nKept for the record.\n").ID
	shared := []struct {
		stem, ending string
		ids          []string
	}{
		{stem: "lq73-reindex-playbook", ids: []string{runbook}},
		{stem: "lantern-and-gate-design", ids: []string{lantern}},
		{stem: "sketch-quorum", ids: []string{sketch}},
		{stem: "Kettle.js upgrade", ids: []string{kettle}},
		{stem: "harbor-ideas-tern", ids: []string{ideas}},
		{stem: "vault-rotation-notes", ids: []string{worded, unworded}},
		{stem: "orrery-sextant-log", ids: []string{newest, older, oldest}},
		{stem: "Quokka ", ids: []string{spaced}},
		{stem: "pelican-tide-tables", ending: ".markdown", ids: []string{tables}},
	}
	for _, issue := range []struct{ title, spec string }{
		{"Reindex the lq73 table", "Follow lq73-reindex-playbook.md and lq73_reindex_playbook.md: the lq73 reindex playbook says reindex, then check the playbook again."},
		{"Gate the lantern", "The lantern and the gate design: gate each lamp, design each gate, and keep the lantern lit."},
		{"Quorum sketch review", "The sketch quorum pass: a sketch for each quorum, see sketch-quorum.md for the quorum sketch."},
		{"Runtime bump", "Read Kettle.js upgrade.md first: the Kettle.js upgrade waits for the freeze, then the upgrade of each kettle."},
		{"Tern harbor ideas", "Harbor ideas from tern: harbor-ideas-tern.md lists the ideas, and tern harbors more ideas."},
	} {
		key := apitest.CreateSearchIssue(t, handler, project, issue.title, issue.spec)
		apitest.CreateThreadComment(t, handler, key, map[string]any{"body": issue.spec}, "alice")
	}
	apitest.DrainSearchItems(t, t.Context(), database)
	for _, name := range shared {
		for _, q := range fileNameForms(name.stem, cmp.Or(name.ending, ".md")) {
			for _, mode := range []string{"true", "false"} {
				body := apitest.SearchResponse(t, handler, url.Values{"q": {q}, "project": {project}, "keywords_only": {mode}}.Encode())
				hits := searchHitsOf(body)
				places := make([]int, len(name.ids))
				for i, id := range name.ids {
					places[i] = slices.Index(hits, "document/"+id)
				}
				switch {
				case slices.Contains(places, -1):
					t.Errorf("keywords_only=%s: q=%s answers %s; want each of %v", mode, q, searchHitsNamedOf(body), name.ids)
				case mode == "true" && places[0] >= 3:
					t.Errorf("keywords_only=%s: q=%s answers %s; want document/%s among the first three", mode, q, searchHitsNamedOf(body), name.ids[0])
				case mode == "true" && !slices.IsSorted(places):
					t.Errorf("keywords_only=%s: q=%s answers %s; want the documents in the order %v", mode, q, searchHitsNamedOf(body), name.ids)
				}
			}
		}
	}
}

// A search that writes no file name keeps its meaning. `md` alone is no file name: no document
// whose name ends in .md is found by its name, though the stored names of the documents leave the
// ending out. `go.mod` ends in a part that a document's name would leave out, but no document here
// is named so: the issue whose title writes go.mod is found, and the document whose name holds go
// alone is not. `v1.2` and `INFRA-12.3` end in no ending, and still find the titles that write them.
// A name that no document holds, lq73-reindex-playbook-two.md, finds no document by its name.
func TestASearchThatWritesNoFileNameKeepsItsMeaning(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	const project = "RNOFILE"
	home := apitest.CreateInteractionIssue(t, handler, project, "Style work", "Plans.").Key
	style := testserver.CreateIssueDocument(t, handler, home, "go-style-guide.md", "# Style\n\nWrap at one hundred columns.\n").ID
	runbook := testserver.CreateIssueDocument(t, handler, home, "lq73-reindex-playbook.md", "# Steps\n\nWait for the refresh.\n").ID
	bump := apitest.CreateSearchIssue(t, handler, project, "Bump go.mod for the release", "The module file.")
	version := apitest.CreateSearchIssue(t, handler, project, "Ship v1.2 to the fleet", "The release.")
	key := apitest.CreateSearchIssue(t, handler, project, "Follow up on INFRA-12.3", "The third step.")
	apitest.DrainSearchItems(t, t.Context(), database)
	for _, c := range []struct {
		q          string
		want, none []string
	}{
		{q: "md", none: []string{"document/" + style, "document/" + runbook}},
		{q: "go.mod", want: []string{"issue/" + bump}, none: []string{"document/" + style}},
		{q: `"go.mod"`, want: []string{"issue/" + bump}, none: []string{"document/" + style}},
		{q: "v1.2", want: []string{"issue/" + version}},
		{q: "INFRA-12.3", want: []string{"issue/" + key}},
		{q: "lq73-reindex-playbook-two.md", none: []string{"document/" + runbook}},
	} {
		hits := searchHitsOf(apitest.SearchResponse(t, handler, url.Values{"q": {c.q}, "project": {project}, "keywords_only": {"true"}}.Encode()))
		for _, want := range c.want {
			if !slices.Contains(hits, want) {
				t.Errorf("q=%s answers %v; want %s", c.q, hits, want)
			}
		}
		for _, none := range c.none {
			if slices.Contains(hits, none) {
				t.Errorf("q=%s answers %v; want no %s, which no word of the search names", c.q, hits, none)
			}
		}
	}
}

// A bare number of ten or more digits, such as a GitHub run's id, reads the same title lists as any
// other search: the statements that list first each item whose own text holds the number take their
// keyword rows from the one BM25 read. So a document whose name holds the number and whose text does
// not is found by its name, beside the issue whose own text holds the number.
func TestABareNumberFindsADocumentNamedByIt(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	const project = "RNUMBER"
	home := apitest.CreateInteractionIssue(t, handler, project, "Quarter plans", "The plan for the quarter.").Key
	named := testserver.CreateIssueDocument(t, handler, home, "run-4815162342-notes.md", "# Notes\n\nThe job stopped at the second step.\n").ID
	holder := apitest.CreateSearchIssue(t, handler, project, "Fix the failed job", "Run 4815162342 failed at the second step.")
	apitest.DrainSearchItems(t, t.Context(), database)
	for _, mode := range []string{"true", "false"} {
		body := apitest.SearchResponse(t, handler, url.Values{"q": {"4815162342"}, "project": {project}, "keywords_only": {mode}}.Encode())
		hits := searchHitsOf(body)
		for _, want := range []string{"document/" + named, "issue/" + holder} {
			if !slices.Contains(hits, want) {
				t.Errorf("keywords_only=%s: q=4815162342 answers %s; want %s", mode, searchHitsNamedOf(body), want)
			}
		}
	}
}

// Every statement that a choice of kinds builds reads each argument it is given. Every kind alone
// and every pair of kinds, by keywords alone and in the full search, answers a word, the same word
// in quotes, and a document's file name. Each answer to the word holds the item of each kind named
// that holds it, and no answer holds an item of a kind not named; the file name finds its document
// wherever documents are named.
func TestEveryKindAloneAndEveryPairOfKindsAnswersAWordAndAFileName(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	corpus := seedKindSearchCorpus(t, handler, "PAIRS", "Astrolabe survey")
	holders := kindOf(corpus)
	named := testserver.CreateIssueDocument(t, handler, corpus.issueKey, "brass-rete-notes.md", "# Notes\n\nKept for the record.\n").ID
	apitest.DrainSearchItems(t, t.Context(), database)
	kinds := []string{"issue", "document", "comment", "ask", "message"}
	var choices [][]string
	for first := range kinds {
		choices = append(choices, []string{kinds[first]})
		for _, second := range kinds[first+1:] {
			choices = append(choices, []string{kinds[first], second})
		}
	}
	for _, chosen := range choices {
		for _, mode := range []string{"true", "false"} {
			for _, q := range []string{"astrolabe", `"astrolabe"`, "brass-rete-notes.md"} {
				response := apitest.SearchRequest(t, handler, url.Values{"q": {q}, "kind": chosen, "keywords_only": {mode}}.Encode())
				if response.Code != http.StatusOK {
					t.Errorf("kind=%v keywords_only=%s q=%s: status=%d body=%s", chosen, mode, q, response.Code, response.Body.String())
					continue
				}
				body := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
				hits := searchHitsOf(body)
				var want []string
				if q == "brass-rete-notes.md" {
					if slices.Contains(chosen, "document") {
						want = []string{"document/" + named}
					}
				} else {
					for _, kind := range chosen {
						want = append(want, kind+"/"+holders[kind])
					}
				}
				for _, id := range want {
					if !slices.Contains(hits, id) {
						t.Errorf("kind=%v keywords_only=%s q=%s answers %v; want %s", chosen, mode, q, hits, id)
					}
				}
				for _, result := range body.Results {
					if !slices.Contains(chosen, result.Kind) {
						t.Errorf("kind=%v keywords_only=%s q=%s answers %v; want no %s", chosen, mode, q, hits, result.Kind)
					}
				}
			}
		}
	}
}

// A document found by its file name alone is held to who may read its project, as every match is,
// and changes nothing in the answer of a reader who may not read it. bob, a full member whom
// VAULT's private access list does not name, searches each form of the name three times: before
// VAULT gets a document of the same name, after it, and after VAULT also gets more issues whose
// titles hold every word of the name than a title list holds, so the count of the names that hold
// them takes the title scans from the scan of few names to the ranked ones. Each time a keyword-only
// search lists OPEN's document among its first three and a search with the meaning half finds it,
// and each answer is the first one, results and total alike. alice, VAULT's owner, finds both
// documents, with keywords only among the first four: each issue's title holds ledger, so each
// issue is a hit and stands directly above its own document.
func TestADocumentFoundByItsFileNameIsHeldToWhoMayReadIt(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	const name = "quokka-ledger-notes"
	open := apitest.CreateInteractionIssue(t, handler, "OPEN", "Ledger work", "Plans for the books.").Key
	vault := apitest.CreateInteractionIssue(t, handler, "VAULT", "Ledger audit", "Plans for the audit.").Key
	openDocument := testserver.CreateIssueDocument(t, handler, open, name+".md", "# Books\n\nClose the month.\n").ID
	by := model.Actor{Kind: "user", ID: "alice"}
	apitest.AccessWrite(t, database, "make VAULT private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, "VAULT", by.ID, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, "VAULT", model.ProjectPrivate, by)
		return err
	})
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	apitest.DrainSearchItems(t, t.Context(), database)
	forms := fileNameForms(name, ".md")
	modes := []string{"true", "false"}
	before := map[string]displaymodel.SearchResponse{}
	for _, q := range forms {
		for _, mode := range modes {
			before[mode+" "+q] = searchAnswerOf(t, handler, "bob", url.Values{"q": {q}, "keywords_only": {mode}})
		}
	}
	within := func(hits []string, want, mode string, keywordsOnly int) bool {
		at := slices.Index(hits, want)
		return at >= 0 && (mode == "false" || at < keywordsOnly)
	}
	bobAsBefore := func(after string) {
		t.Helper()
		for _, q := range forms {
			for _, mode := range modes {
				first := before[mode+" "+q]
				body := searchAnswerOf(t, handler, "bob", url.Values{"q": {q}, "keywords_only": {mode}})
				hits := searchHitsOf(body)
				if !within(hits, "document/"+openDocument, mode, 3) {
					t.Errorf("bob, keywords_only=%s, after %s: q=%s answers %v; want OPEN's document %s, with keywords only among the first three", mode, after, q, hits, openDocument)
				}
				if !slices.Equal(hits, searchHitsOf(first)) || body.Total != first.Total || body.TotalCapped != first.TotalCapped {
					t.Errorf("bob, keywords_only=%s: q=%s answers %v, total %d, after %s; want %v, total %d, as before it",
						mode, q, hits, body.Total, after, searchHitsOf(first), first.Total)
				}
			}
		}
	}
	hidden := testserver.CreateIssueDocument(t, handler, vault, name+".md", "# Audit\n\nCount the vault.\n").ID
	apitest.DrainSearchItems(t, t.Context(), database)
	bobAsBefore("VAULT's document")
	for _, q := range forms {
		for _, mode := range modes {
			aliceBody := searchAnswerOf(t, handler, "alice", url.Values{"q": {q}, "keywords_only": {mode}})
			alice := searchHitsOf(aliceBody)
			for _, want := range []string{"document/" + openDocument, "document/" + hidden} {
				if !within(alice, want, mode, 4) {
					t.Errorf("alice, keywords_only=%s: q=%s answers %s; want %s, with keywords only among the first four", mode, q, searchHitsNamedOf(aliceBody), want)
				}
			}
		}
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'VAULT-' || n, 'VAULT', n, 'Quokka ledger notes ' || n, '{"kind":"user","id":"alice"}', 'U' || n
		  from generate_series(2, $1::int + 2) n`, contracts.SearchKindDepth); err != nil {
		t.Fatalf("write VAULT's issues: %v", err)
	}
	apitest.DrainSearchItems(t, t.Context(), database)
	var holding int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from search_items
		 where name <> '' and (name || '') @@ plainto_tsquery('english', $1)`, store.SearchNameWords(name)).Scan(&holding); err != nil {
		t.Fatalf("count the names that hold every word: %v", err)
	}
	if holding <= contracts.SearchKindDepth {
		t.Fatalf("%d names hold every word of %s; want more than %d, so the title scans take their ranked path", holding, name, contracts.SearchKindDepth)
	}
	bobAsBefore("VAULT's names that hold every word")
}

// total counts each item that the lists give once, for two kinds of row whose words the search
// vector lacks or holds otherwise than the text (dispatch://INFRA-7302/comment/964ddb2e-4074-4b08-a244-44926fa9639c):
// a document whose name alone holds the words, and an issue whose title writes a_b. Each search's
// answer fits one page, so total is the number of distinct results, and the item named is among
// them.
func TestTheTotalCountsEachItemTheListsGiveOnce(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	const project = "RTOTAL"
	home := apitest.CreateInteractionIssue(t, handler, project, "Ledger work", "Plans for the books.").Key
	named := testserver.CreateIssueDocument(t, handler, home, "zephyr-quokka-notes.md", "# Books\n\nClose the month.\n").ID
	underscored := apitest.CreateSearchIssue(t, handler, project, "Retire the quill_ledger job", "Nothing else.")
	apitest.CreateThreadComment(t, handler, home, map[string]any{"body": "The zephyr notes and the quokka notes."}, "alice")
	apitest.DrainSearchItems(t, t.Context(), database)
	for _, c := range []struct{ q, want string }{
		{"zephyr-quokka-notes.md", "document/" + named},
		{"quill_ledger", "issue/" + underscored},
	} {
		for _, mode := range []string{"true", "false"} {
			body := apitest.SearchResponse(t, handler, url.Values{"q": {c.q}, "project": {project}, "keywords_only": {mode}, "limit": {"50"}}.Encode())
			hits := searchHitsOf(body)
			distinct := slices.Clone(hits)
			slices.Sort(distinct)
			distinct = slices.Compact(distinct)
			if len(distinct) != len(hits) || body.Total != len(distinct) || body.TotalCapped {
				t.Errorf("keywords_only=%s: q=%s answers %v with total %d (capped %t); want total %d, the distinct items listed",
					mode, c.q, hits, body.Total, body.TotalCapped, len(distinct))
			}
			if !slices.Contains(hits, c.want) {
				t.Errorf("keywords_only=%s: q=%s answers %v; want %s", mode, c.q, hits, c.want)
			}
		}
	}
}

// A quoted file name meets its quotes in the document's own name, joined to the document's text
// vector where the two fit together. Where PostgreSQL would refuse to join them, the text vector
// alone answers the quotes, and the search still answers. An issue's text writes the name, so the
// search has a hit before the document's name is read. The text vectors here hold more words than
// a vector has places, so a name of several words meets its quotes only where it stands first, and
// PostgreSQL stores them compressed, so only their size as read shows that they do not fit.
func TestAQuotedFileNameMeetsItsQuotesInTheNameWhereTheVectorsFit(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	const project = "RQUOTE"
	home := apitest.CreateInteractionIssue(t, handler, project, "Quarter plans", "The plan for the quarter.").Key
	named := testserver.CreateIssueDocument(t, handler, home, "kestrel-lease-ledger.md", "# Ledger\n\nThe first entry.\n").ID
	apitest.CreateSearchIssue(t, handler, project, "Ledger upkeep", "Keep kestrel-lease-ledger.md current, as the kestrel-lease-ledger notes say.")
	apitest.DrainSearchItems(t, t.Context(), database)
	for _, row := range []struct {
		name  string
		words int
		found bool
	}{
		{"a text vector that fits beside the name", 70_000, true},
		{"a text vector that PostgreSQL refuses to join to the name", 87_380, false},
	} {
		apitest.SeedExec(t, database, row.name, `update search_items set search = to_tsvector('english',
			(select string_agg('w' || lpad(n::text, 6, '0'), ' ') from generate_series(1, $2::int) n))
			where kind = 'document' and id = $1`, named, row.words)
		var stored, read int
		if err := database.Pool.QueryRow(t.Context(), `select pg_column_size(search), pg_column_size(setweight(search, 'D', '{}'::text[]))
			from search_items where kind = 'document' and id = $1`, named).Scan(&stored, &read); err != nil {
			t.Fatalf("%s: read the vector's size: %v", row.name, err)
		}
		if stored >= read {
			t.Fatalf("control, %s: the stored vector takes %d bytes and %d as read; want it stored compressed", row.name, stored, read)
		}
		for _, q := range []string{`"kestrel-lease-ledger.md"`, `"kestrel-lease-ledger"`} {
			for _, mode := range []string{"true", "false"} {
				hits := searchHitsOf(apitest.SearchResponse(t, handler, url.Values{"q": {q}, "project": {project}, "keywords_only": {mode}}.Encode()))
				if slices.Contains(hits, "document/"+named) != row.found {
					t.Errorf("%s, keywords_only=%s: q=%s answers %v; want document/%s found: %v", row.name, mode, q, hits, named, row.found)
				}
			}
		}
	}
}

// A phrase in quotes meets a document's name only in the name's own order, and never runs from the
// name into the document's text. `lintel-gauge.md` and `lintel gauge` hold both words of
// `"gauge lintel"`, and the text of `heron-marsh-survey.md` starts with the words of its name, but no
// item writes `"gauge lintel"` or `"survey heron"`, so each of those searches broadens and no
// document meets its quotes. Each name in its own order meets them.
func TestAQuotedPhraseMeetsADocumentsNameInItsOwnOrder(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	const project = "RORDER"
	home := apitest.CreateInteractionIssue(t, handler, project, "Site notes", "The plan for the site.").Key
	dashed := testserver.CreateIssueDocument(t, handler, home, "lintel-gauge.md", "# Lintel\n\nLintel gauge readings, taken weekly.\n").ID
	spaced := testserver.CreateIssueDocument(t, handler, home, "lintel gauge", "# Readings\n\nTaken weekly.\n").ID
	survey := testserver.CreateIssueDocument(t, handler, home, "heron-marsh-survey.md", "Heron marsh survey, second pass.\n").ID
	apitest.DrainSearchItems(t, t.Context(), database)
	for _, c := range []struct {
		q         string
		broadened bool
		want      []string
	}{
		{q: `"gauge lintel"`, broadened: true},
		{q: `"survey heron"`, broadened: true},
		{q: `"lintel gauge"`, want: []string{"document/" + dashed, "document/" + spaced}},
		{q: `"heron marsh survey"`, want: []string{"document/" + survey}},
	} {
		for _, mode := range []string{"true", "false"} {
			body := apitest.SearchResponse(t, handler, url.Values{"q": {c.q}, "project": {project}, "keywords_only": {mode}}.Encode())
			if body.Query.Broadened != c.broadened {
				t.Errorf("keywords_only=%s: q=%s answers %s broadened=%v; want broadened=%v", mode, c.q, searchHitsNamedOf(body), body.Query.Broadened, c.broadened)
			}
			for _, want := range c.want {
				if !slices.Contains(searchHitsOf(body), want) {
					t.Errorf("keywords_only=%s: q=%s answers %s; want %s", mode, c.q, searchHitsNamedOf(body), want)
				}
			}
		}
	}
}

// A quoted file name whose `.md` PostgreSQL's parser splits off as a word of its own, after
// punctuation or after a word with a non-ASCII letter, finds its document as the same name without
// quotes does: the document title scans read the search as typed where it writes quotes and no OR
// or -word, since the parser's tokens hold a bare `md` that no stored name holds. That holds too
// where the quotes hold only the name's first word, as `"Plan" (v2).md`.
func TestAQuotedFileNameThatTheParserSplitsFindsItsDocument(t *testing.T) {
	t.Parallel()
	aQuotedFileNameThatTheParserSplitsFindsItsDocument(t, kindLists)
}

// TestAQuotedFileNameThatTheParserSplitsFindsItsDocumentOnTheOneKeywordList asks the same with
// DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestAQuotedFileNameThatTheParserSplitsFindsItsDocumentOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	aQuotedFileNameThatTheParserSplitsFindsItsDocument(t, oneList)
}

func aQuotedFileNameThatTheParserSplitsFindsItsDocument(t *testing.T, lists searchkit.SearchKeywordListsForTest) {
	t.Helper()
	handler, database, _ := testserver.NewTestServer(t, serverOnLists(lists))
	const project = "RSPLIT"
	home := apitest.CreateInteractionIssue(t, handler, project, "Desk work", "The plan for the desk.").Key
	names := []string{"résumé.md", "final!.md", "Plan (v2).md", "Copy (1).md"}
	ids := map[string]string{}
	for _, name := range names {
		ids[name] = testserver.CreateIssueDocument(t, handler, home, name, "# Notes\n\nKept for the record.\n").ID
	}
	apitest.DrainSearchItems(t, t.Context(), database)
	queries := map[string]string{`"Plan" (v2).md`: "Plan (v2).md", `"Copy" (1).md`: "Copy (1).md"}
	for _, name := range names {
		queries[`"`+name+`"`] = name
	}
	for q, name := range queries {
		for _, mode := range []string{"true", "false"} {
			body := apitest.SearchResponse(t, handler, url.Values{"q": {q}, "project": {project}, "keywords_only": {mode}}.Encode())
			if !slices.Contains(searchHitsOf(body), "document/"+ids[name]) || body.Query.Broadened {
				t.Errorf("keywords_only=%s: q=%s answers %s broadened=%v; want document/%s, not broadened", mode, q, searchHitsNamedOf(body), body.Query.Broadened, ids[name])
			}
		}
	}
}

// Where more than 100 names hold a search's words, the ranked document title scan tests a quote or
// a -word on its best 100 names alone. `tidal chart -draft` lists by name the one document of 103
// whose name holds no `draft`, and its name, the shortest, is among the best 100.
//
// Control: the scan with its condition taken out lists by name documents whose names hold `draft`.
func TestTheRankedDocumentTitleScanTestsItsConditionOnItsBestNames(t *testing.T) {
	t.Parallel()
	theRankedDocumentTitleScanTestsItsConditionOnItsBestNames(t, kindLists)
}

// TestTheRankedDocumentTitleScanTestsItsConditionOnItsBestNamesOnTheOneKeywordList asks the same with
// DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestTheRankedDocumentTitleScanTestsItsConditionOnItsBestNamesOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	theRankedDocumentTitleScanTestsItsConditionOnItsBestNames(t, oneList)
}

func theRankedDocumentTitleScanTestsItsConditionOnItsBestNames(t *testing.T, lists searchkit.SearchKeywordListsForTest) {
	t.Helper()
	handler, database, _ := testserver.NewTestServer(t, serverOnLists(lists))
	const project = "RBOUND"
	home := apitest.CreateInteractionIssue(t, handler, project, "Tide work", "The plan for the tides.").Key
	kept := testserver.CreateIssueDocument(t, handler, home, "tidal-chart.md", "# Chart\n\nThe soundings.\n").ID
	for n := range 102 {
		testserver.CreateIssueDocument(t, handler, home, fmt.Sprintf("tidal-chart-draft-%03d.md", n), "# Chart\n\nAn early cut.\n")
	}
	ctx := t.Context()
	apitest.DrainSearchItems(t, ctx, database)
	documents, _ := search.ParseSearchKindsForTest([]string{"document"})
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "tidal chart -draft", Kinds: documents, Limit: searchkit.SearchDefaultLimitForTest,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer, Lists: lists})
	read, path := testserver.Bm25ReadOf(t, database, parameters)
	titles := func(read string) []string {
		answer := bm25ReadAnswerOf(t, ctx, database, read, path, parameters)
		var listed []string
		for at, list := range searchkit.SearchBM25ReadListsForTest(&answer) {
			if list == searchkit.SearchListTitleForTest {
				listed = append(listed, searchkit.SearchBM25ReadKindsForTest(&answer)[at]+"/"+searchkit.SearchBM25ReadIdsForTest(&answer)[at])
			}
		}
		return listed
	}
	want := []string{"document/" + kept}
	if got := titles(read); !slices.Equal(got, want) {
		t.Errorf("q=tidal chart -draft lists by name %v; want %v", got, want)
	}
	const join = "join search_items s on s.ctid = t.item\n  where "
	if strings.Count(read, join) != 1 {
		t.Fatalf("the read holds %d conditions after the ranked document title scan, want 1, so the control plants nothing", strings.Count(read, join))
	}
	opened := titles(strings.Replace(read, join, join+"true or ", 1))
	explaintest.RequireControlFails(t, "the scan without its condition", "the control",
		"a scan that tests the -word from one that does not", nil, func(tb testing.TB) {
			if !slices.Equal(opened, want) {
				tb.Errorf("q=tidal chart -draft lists by name %d documents; want %v", len(opened), want)
			}
		})
}
