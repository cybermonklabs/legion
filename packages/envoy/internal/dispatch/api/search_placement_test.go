package api

import (
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// placementTiers are the two tiers of search each row of the placement runs in: the full search,
// and the keystroke tier (keywords_only=true), which runs the keyword statement alone.
var placementTiers = []struct{ name, suffix string }{{"full search", ""}, {"keywords_only", "&keywords_only=true"}}

// TestSearchPutsAnIssueDirectlyAboveItsBestOwnDocument holds RB5's placement
// (dispatch://INFRA-5537/spec#b-rb5-issue-leads, cb-issue-leads; searchPlacement): before a
// search of the present cuts its page, an issue that ranks below the best of its own documents on
// the list, or that no list found, stands directly above that document with that document's rank
// and matched passage; an issue that ranks above it stays where it ranks; an issue the query names
// by key leads; an issue holding a word the query excludes is not added, since a -word appears in
// no match (RB1); and comments, asks and messages keep their rows and move no issue. Each row runs
// in the full search and in the keystroke tier. The full search runs the meaning statement: the
// server's embedder is configured, and no vector of the fixture is embedded, so its meaning list
// is empty and its fused list is the keyword list; the last row has a server of its own, whose
// meaning list alone finds a document.
//
// The fixture rule: with keywords alone an issue's primary spec never outscores the issue, whose
// own vector holds the spec at weight C (20261105145242_issues_search_spec) where the document's
// holds it at D, so each document that outscores its issue here is another of the issue's
// documents, a plan.md or a notes.md. ts_rank_cd with length normalisation scores a word at D
// n times n/(n+10), so a plan holding the word five times (1/3) outranks notes holding it three
// times (3/13), and both outrank an issue whose spec holds it once at C (1/6).
func TestSearchPutsAnIssueDirectlyAboveItsBestOwnDocument(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{embedder: &fakeEmbedder{vectors: map[string][]float32{}}})
	const project = "PLCE"
	createTestProject(t, handler, project)
	issue := func(title, spec string) string { return createSearchIssue(t, handler, project, title, spec) }
	document := func(key, name, body string) string { return uploadSearchDocument(t, handler, key, name, body).ID }
	comment := func(key, body string) string {
		return createThreadComment(t, handler, key, map[string]any{"body": body}, "alice").ID
	}

	// Row 1: the issue's spec holds the word once, its notes three times and its plan five times.
	crane := issue("Harbour crane maintenance", "The gantry needs oil.")
	cranePlan := document(crane, "plan.md", "# Plan\n\nThe gantry rail, the gantry cab, the gantry hoist, the gantry brake and the gantry motor.\n")
	craneNotes := document(crane, "notes.md", "# Notes\n\nThe gantry rail, the gantry cab and the gantry hoist.\n")
	craneSpec := readTestIssue(t, handler, crane).PrimaryArtifactID
	// Row 2: the issue's title holds the word, above a comment holding it twice and its spec once.
	bollard := issue("Bollard survey", "One bollard is cracked.")
	bollardComment := comment(bollard, "The bollard paint and the bollard cap.")
	bollardSpec := readTestIssue(t, handler, bollard).PrimaryArtifactID
	// Rows 3, 4 and 10: the issue holds no word of the query, and its plan does.
	clock := issue("Tide clock repairs", "")
	clockPlan := document(clock, "plan.md", "# Plan\n\nGrease the capstan before the season.\n")
	// Row 5: the plan's author is bob, and the issue's creator alice.
	winch := issue("Winch inspection", "")
	uploaded := multipartRequest(t, handler, "/api/v1/issues/"+winch+"/artifacts", map[string]string{"name": "plan.md"},
		"body.md", "text/markdown", []byte("# Plan\n\nThe windlass pawl sticks.\n"), "bob")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload bob's plan onto %s: status=%d body=%.200s", winch, uploaded.Code, uploaded.Body.String())
	}
	winchPlan := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	// Row 6: the issue is reserved for alice, its author, and its plan is every reader's.
	lamp := issue("Signal lamp wiring", "")
	lampPlan := document(lamp, "plan.md", "# Plan\n\nRepaint the semaphore arm.\n")
	reserveIssueForAuthor(t, database, lamp)
	// Row 7: the issue's comment outscores its plan, which outscores its message and its ask; a
	// second issue's comment holds the word five times, the best match there is, and the issue
	// holds no document.
	dock := issue("Dry dock schedule", "")
	dockComment := comment(dock, "The keelson, the keelson, the keelson and the keelson again.")
	dockPlan := document(dock, "plan.md", "# Plan\n\nThe keelson, the keelson and the keelson.\n")
	dockMessage := createIssueMessage(t, handler, dock, map[string]any{"body": "Check the keelson and the keelson bolts."}, "alice").ID
	dockAsk := createSearchAsk(t, handler, dock, "Replace the keelson bolts?", "Yes", "No")
	mooring := issue("Mooring lines", "")
	mooringComment := comment(mooring, "The keelson and the keelson and the keelson and the keelson and the keelson.")
	// Row 9: an issue's title cites the named issue twice, above the named issue's own key, and
	// another issue's plan names it once.
	horn := issue("Fog horn", "")
	citing := issue(horn+" follow-up, after "+horn, "")
	buoy := issue("Buoy chain", "")
	buoyPlan := document(buoy, "plan.md", "# Plan\n\nWait for "+horn+" before the buoy work.\n")
	// Row 11: the issue's title holds the word the query excludes, and its plan, which holds the
	// query's other word, does not.
	lanyard := issue("Lanyard spares", "")
	lanyardPlan := document(lanyard, "plan.md", "# Plan\n\nCoil the hawser before the gale.\n")

	// read is the answer to query in tier as login; neither tier is degraded.
	read := func(t *testing.T, query url.Values, suffix, login string) model.SearchResponse {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/search?"+query.Encode()+suffix, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("search %s as %s: status=%d body=%s", query.Encode()+suffix, login, response.Code, response.Body.String())
		}
		body := decodeBody[model.SearchResponse](t, response)
		if body.Degraded != "" {
			t.Fatalf("search %s answered degraded %q, want each tier's own statement", query.Encode()+suffix, body.Degraded)
		}
		return body
	}
	// both runs check over the answer to query as login in each tier.
	both := func(t *testing.T, query url.Values, login string, check func(*testing.T, model.SearchResponse)) {
		t.Helper()
		for _, tier := range placementTiers {
			t.Run(tier.name, func(t *testing.T) { check(t, read(t, query, tier.suffix, login)) })
		}
	}
	q := func(text string) url.Values { return url.Values{"q": {text}} }

	t.Run("1. an issue both of whose documents outscore it stands directly above the better, with its passage", func(t *testing.T) {
		both(t, q("gantry"), "alice", func(t *testing.T, body model.SearchResponse) {
			requireRows(t, body, "issue "+crane, "document "+cranePlan, "document "+craneNotes, "document "+craneSpec)
			requireLiftedAbove(t, body, crane, cranePlan)
		})
	})
	t.Run("2. an issue that ranks above its spec stays where it ranks", func(t *testing.T) {
		both(t, q("bollard"), "alice", func(t *testing.T, body model.SearchResponse) {
			requireRows(t, body, "issue "+bollard, "comment "+bollardComment, "document "+bollardSpec)
			own, spec := body.Results[0], body.Results[2]
			if want := searchRankFusionKeywordWeight / float64(searchRankFusionK+1); math.Abs(own.Rank-want) > 1e-12 || own.Rank == spec.Rank {
				t.Fatalf("the issue scored %v, want %v, its own first place on the list, and not its spec's %v", own.Rank, want, spec.Rank)
			}
			if !strings.Contains(own.Snippet, "<mark>Bollard</mark> survey") {
				t.Fatalf("the issue's snippet is %q, want its own title's", own.Snippet)
			}
		})
	})
	t.Run("3. an issue that matches nothing, whose plan matches, is added directly above the plan", func(t *testing.T) {
		both(t, q("capstan"), "alice", func(t *testing.T, body model.SearchResponse) {
			requireRows(t, body, "issue "+clock, "document "+clockPlan)
			requireLiftedAbove(t, body, clock, clockPlan)
			if counted(body.Total) != 2 || counted(body.Reachable) != 2 {
				t.Fatalf("total=%d reachable=%d, want 2 and 2: the added issue counts in both", counted(body.Total), counted(body.Reachable))
			}
		})
	})
	t.Run("4. under kind=document no issue row is added", func(t *testing.T) {
		both(t, url.Values{"q": {"capstan"}, "kind": {"document"}}, "alice", func(t *testing.T, body model.SearchResponse) {
			requireRows(t, body, "document "+clockPlan)
			if counted(body.Total) != 1 || counted(body.Reachable) != 1 {
				t.Fatalf("total=%d reachable=%d, want 1 and 1", counted(body.Total), counted(body.Reachable))
			}
		})
	})
	t.Run("5. under an author the issue's creator is not, no issue row is added", func(t *testing.T) {
		both(t, url.Values{"q": {"windlass"}, "author": {"bob"}}, "alice", func(t *testing.T, body model.SearchResponse) {
			requireRows(t, body, "document "+winchPlan)
		})
		// The control: with no author named the issue stands above its plan, so the filter is what
		// leaves it out.
		both(t, q("windlass"), "alice", func(t *testing.T, body model.SearchResponse) {
			requireRows(t, body, "issue "+winch, "document "+winchPlan)
		})
	})
	t.Run("6. an issue the reader may not see is not added", func(t *testing.T) {
		both(t, q("semaphore"), "bob", func(t *testing.T, body model.SearchResponse) {
			requireRows(t, body, "document "+lampPlan)
		})
		// The control: its author sees it, above its plan.
		both(t, q("semaphore"), "alice", func(t *testing.T, body model.SearchResponse) {
			requireRows(t, body, "issue "+lamp, "document "+lampPlan)
		})
	})
	t.Run("7. the issue's comment, ask and message keep their rows and move no issue", func(t *testing.T) {
		both(t, q("keelson"), "alice", func(t *testing.T, body model.SearchResponse) {
			requireRows(t, body, "comment "+mooringComment, "comment "+dockComment, "issue "+dock, "document "+dockPlan,
				"message "+dockMessage, "ask "+dockAsk)
			requireLiftedAbove(t, body, dock, dockPlan)
		})
	})
	t.Run("8. offsets walk every row of the placed list once", func(t *testing.T) {
		query := url.Values{"q": {"gantry or capstan"}, "limit": {strconv.Itoa(searchMaxLimit)}}
		for _, tier := range placementTiers {
			t.Run(tier.name, func(t *testing.T) {
				whole := read(t, query, tier.suffix, "alice")
				requireLiftedAbove(t, whole, crane, cranePlan)
				requireLiftedAbove(t, whole, clock, clockPlan)
				listed := searchRowsOf(whole)
				var walked []string
				for offset := 0; offset <= len(listed); offset++ {
					page := read(t, url.Values{"q": query["q"], "limit": {"1"}, "offset": {strconv.Itoa(offset)}}, tier.suffix, "alice")
					if counted(page.Total) != len(listed) || counted(page.Reachable) != len(listed) {
						t.Fatalf("offset %d: total=%d reachable=%d, want the %d rows of the whole list", offset,
							counted(page.Total), counted(page.Reachable), len(listed))
					}
					walked = append(walked, searchRowsOf(page)...)
				}
				if !slices.Equal(walked, listed) {
					t.Fatalf("offsets 0 to %d with limit=1 walked %v, want each row of the list %v once, in its order", len(listed), walked, listed)
				}
			})
		}
	})
	t.Run("9. a key query puts the named issue first and another issue directly above its plan", func(t *testing.T) {
		both(t, q(horn), "alice", func(t *testing.T, body model.SearchResponse) {
			requireRows(t, body, "issue "+horn, "issue "+citing, "issue "+buoy, "document "+buoyPlan)
			requireLiftedAbove(t, body, buoy, buoyPlan)
			// The named issue leads by its place: its rank is its fused score, its second place on
			// the list, below the issue citing it twice.
			if named, cites := body.Results[0], body.Results[1]; named.Rank >= cites.Rank {
				t.Fatalf("the named issue scored %v and the issue citing it %v, want the named issue's own score, below it", named.Rank, cites.Rank)
			}
		})
	})
	t.Run("10. a lifted row is an issue hit", func(t *testing.T) {
		for _, row := range []struct{ query, key, title, document string }{
			{"gantry", crane, "Harbour crane maintenance", cranePlan},
			{"capstan", clock, "Tide clock repairs", clockPlan},
		} {
			for _, tier := range placementTiers {
				t.Run(row.query+", "+tier.name, func(t *testing.T) {
					body := decodeBody[model.SearchResponse](t, treesRequest(t, handler, "/api/v1/search?"+q(row.query).Encode()+tier.suffix, true))
					requireLiftedAbove(t, body, row.key, row.document)
					hit, below := searchResultOf(body, "issue", row.key), searchResultOf(body, "document", row.document)
					want := model.SearchIssue{Key: row.key, Title: row.title, Status: "triage"}
					if hit.Owner != (model.SearchOwner{Kind: "issue", Key: want.Key, Title: want.Title, Status: want.Status}) ||
						hit.Issue == nil || *hit.Issue != want {
						t.Errorf("the lifted row's owner is %+v and its issue %+v, want the issue %+v", hit.Owner, hit.Issue, want)
					}
					if hit.Href != "/issues/"+row.key || hit.BlockID != nil || hit.Artifact != nil {
						t.Errorf("the lifted row has href %q, block_id %v and artifact %+v, want the issue's own href and neither", hit.Href, hit.BlockID, hit.Artifact)
					}
					if len(hit.SnippetTree) == 0 || string(hit.SnippetTree) != string(below.SnippetTree) {
						t.Errorf("the lifted row's snippet_tree is %s, want the document's passage %s", hit.SnippetTree, below.SnippetTree)
					}
				})
			}
		}
	})
	t.Run("11. an issue holding a word the query excludes is not added, and its plan keeps its row", func(t *testing.T) {
		both(t, q("hawser -lanyard"), "alice", func(t *testing.T, body model.SearchResponse) {
			requireRows(t, body, "document "+lanyardPlan)
			if counted(body.Total) != 1 || counted(body.Reachable) != 1 {
				t.Fatalf("total=%d reachable=%d, want 1 and 1: the plan alone matches", counted(body.Total), counted(body.Reachable))
			}
		})
		// The control: without the -word the issue stands above its plan, so the exclusion is what
		// leaves it out.
		both(t, q("hawser"), "alice", func(t *testing.T, body model.SearchResponse) {
			requireRows(t, body, "issue "+lanyard, "document "+lanyardPlan)
			requireLiftedAbove(t, body, lanyard, lanyardPlan)
		})
	})

	t.Run("a document only the meaning list finds lifts its issue in the full search", func(t *testing.T) {
		const query = "sextant"
		embedder := &fakeEmbedder{vectors: map[string][]float32{query: queryVector()}}
		handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
		chart := createInteractionIssue(t, handler, "PLCM", "Chart table", "").Key
		plan := uploadSearchDocument(t, handler, chart, "plan.md", "# Plan\n\nThe brass instrument for star sights.\n").ID
		windowOwedOwners(t, deps)
		embedWindowsAs(t, database, embedder, "document_block", plan, angledVector(0.9, 2))
		processAllPending(t, database, embedder)
		full := searchResponse(t, handler, q(query).Encode())
		requireRows(t, full, "issue "+chart, "document "+plan)
		if hit, below := full.Results[0], full.Results[1]; hit.Rank != below.Rank || hit.Snippet != below.Snippet {
			t.Fatalf("the issue scored %v with the snippet %q, want its plan's %v and %q", hit.Rank, hit.Snippet, below.Rank, below.Snippet)
		}
		// The control: no word of the plan's is the query's, so the keyword list holds nothing.
		if keywords := searchResponse(t, handler, q(query).Encode()+"&keywords_only=true"); len(keywords.Results) != 0 {
			t.Fatalf("the keystroke tier answered %v, want nothing: the meaning list alone finds the plan", searchRowsOf(keywords))
		}
	})
}

// requireRows fails t unless the page lists exactly rows, each "kind id", in that order.
func requireRows(t *testing.T, body model.SearchResponse, rows ...string) {
	t.Helper()
	if got := searchRowsOf(body); !slices.Equal(got, rows) {
		t.Fatalf("results = %v, want %v", got, rows)
	}
}

// requireLiftedAbove fails t unless the page lists the issue key directly above its document,
// scoring the document's rank and showing the passage the document matched.
func requireLiftedAbove(t *testing.T, body model.SearchResponse, key, document string) {
	t.Helper()
	rows := searchRowsOf(body)
	at := slices.Index(rows, "issue "+key)
	if at < 0 || at+1 == len(rows) || rows[at+1] != "document "+document {
		t.Fatalf("results = %v, want the issue %s directly above its document %s", rows, key, document)
	}
	hit, below := body.Results[at], body.Results[at+1]
	if hit.Rank != below.Rank {
		t.Fatalf("the issue %s scored %v, want its document's %v", key, hit.Rank, below.Rank)
	}
	if hit.Snippet != below.Snippet || !strings.Contains(hit.Snippet, "<mark>") {
		t.Fatalf("the issue %s shows %q, want the passage its document matched, %q", key, hit.Snippet, below.Snippet)
	}
}

// The columns of search's column shape (searchPageSelect's select) that placedAgainstMain reads,
// counted from 0 as searchScoreColumn is: the totals, the hit's kind, its issue, its id, and the
// headline and the text it was cut from.
const (
	searchTotalsColumns  = 2
	searchKindColumn     = 2
	searchIssueKeyColumn = 4
	searchIDColumn       = 14
	searchHeadlineColumn = 18
	searchTextColumn     = 19
)

// placedAgainstMain holds got, every row one of search's own statements of the present reaches,
// to want, every row main's statement reaches for the same arguments, where the two differ by
// RB5's placement (searchPlacement), which main's statements do not apply, and answers the rows
// both still hold, each as fmt.Sprint writes its columns with the totals and the score left out:
// every row carries the statement's totals, which the placement adds to, and search's statements
// score by rank where main's take a weighted sum (unscoredRowText). added is how many issues the
// placement added. Each row is its columns as pgx reads them (statementAnswer.values).
//
// A row the placement placed is an issue's row directly above a document of that issue, with
// that document's score and passage (its headline and the text that was cut from), and it is
// taken out of got. An issue that want lists as well was moved there: its row must be want's row
// in every other column, and that row is taken out of want. An issue want does not list was
// added.
//
// With kept, every issue owning a document on got's list is one the search keeps - its filters
// and its kinds pass it - so the placement must stand each of them above the first of its
// documents, and it fails t for any issue it did not.
func placedAgainstMain(t *testing.T, got, want [][]any, kept bool) (gotRows, wantRows []string, added int) {
	t.Helper()
	listed := func(rows [][]any) [][]any {
		return slices.DeleteFunc(slices.Clone(rows), func(row []any) bool { return row[searchKindColumn] == nil })
	}
	compared := func(row []any) string {
		return fmt.Sprint(slices.Delete(slices.Clone(row), searchScoreColumn, searchScoreColumn+1)[searchTotalsColumns:]...)
	}
	got, want = listed(got), listed(want)
	listedIssues := map[any]int{}
	for at, row := range want {
		if row[searchKindColumn] == "issue" {
			listedIssues[row[searchIDColumn]] = at
		}
	}
	moved := map[int]bool{}
	above, documented := map[any]bool{}, map[any]bool{}
	for at, row := range got {
		switch row[searchKindColumn] {
		case "issue":
			key := row[searchIDColumn]
			above[key] = true
			if at+1 < len(got) && placedAbove(row, got[at+1]) {
				from, held := listedIssues[key]
				if !held {
					added++
					continue
				}
				own := slices.Clone(want[from])
				own[searchHeadlineColumn], own[searchTextColumn] = row[searchHeadlineColumn], row[searchTextColumn]
				if compared(own) != compared(row) {
					t.Errorf("the placement moved the issue %v above its document as\n%s\nwant main's row of it\n%s",
						key, compared(row), compared(want[from]))
				}
				moved[from] = true
				continue
			}
		case "document":
			if issue := row[searchIssueKeyColumn]; issue != nil && !documented[issue] {
				documented[issue] = true
				if kept && !above[issue] {
					t.Errorf("the issue %v stands below its document %v, or nowhere: the placement did not stand it above",
						issue, row[searchIDColumn])
				}
			}
		}
		gotRows = append(gotRows, compared(row))
	}
	for at, row := range want {
		if !moved[at] {
			wantRows = append(wantRows, compared(row))
		}
	}
	return gotRows, wantRows, added
}

// placedAbove reports whether issue is a row the placement stood directly above below: below is a
// document of that issue, whose score and passage issue carries.
func placedAbove(issue, below []any) bool {
	return below[searchKindColumn] == "document" && below[searchIssueKeyColumn] == issue[searchIDColumn] &&
		below[searchScoreColumn] == issue[searchScoreColumn] &&
		below[searchHeadlineColumn] == issue[searchHeadlineColumn] && below[searchTextColumn] == issue[searchTextColumn]
}
