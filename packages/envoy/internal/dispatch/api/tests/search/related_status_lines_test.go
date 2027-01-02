//go:build testhooks

package search_test

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	statusLinesServer   = "the server"
	statusLinesOwner    = apitest.BrokerTestPerson
	statusLinesOutsider = "erin@example.com"
	statusLinesKeyless  = "THE"
)

var statusLinesPaths = []struct {
	name, project string
	listed        bool
}{
	{"a hidden key that makes a word, kept counts", apitest.PrivateTestProject, false},
	{"a hidden key that makes no word, kept counts", statusLinesKeyless, false},
	{"a hidden key that makes a word, counted live", apitest.PrivateTestProject, true},
	{"a hidden key that makes no word, counted live", statusLinesKeyless, true},
}

type statusLinesWorld struct {
	rig                     *testserver.PrivateProjectRig
	parent, hidden, visible string
}

func newStatusLinesWorld(t *testing.T, serving testserver.TestServerOptions, project string, body func(hidden, visible string) string) statusLinesWorld {
	t.Helper()
	rig := testserver.NewPrivateProjectRig(t, serving)
	testserver.SeedMember(t, rig.Database, rig.Deps, statusLinesOutsider, "full", "")
	if project != apitest.PrivateTestProject {
		rig.CreateProject(t, project)
	}
	home := apitest.BrokerTestProject
	for _, title := range []string{"Lantern wick rota", "Beacon keeper logbook"} {
		rig.Issue(t, home, title, nil)
	}
	w := statusLinesWorld{rig: rig, parent: rig.Issue(t, home, "Harbour parent", nil), visible: rig.Issue(t, home, "Harbour child", nil)}
	w.hidden = rig.Issue(t, project, "Ledger kept apart", nil)
	testserver.StoreLegacyStatusComment(t, rig, w.parent, body(w.hidden, w.visible))
	rig.MakeProjectPrivate(t, project)
	return w
}

func (w statusLinesWorld) settle(t *testing.T, listed bool) {
	t.Helper()
	ctx := t.Context()
	home := apitest.BrokerTestProject
	apitest.DrainSearchItems(t, ctx, w.rig.Database)
	if _, err := w.rig.Database.FillSearchWordCounts(ctx, map[string]int{}); err != nil {
		t.Fatalf("fill the kept word counts: %v", err)
	}
	if listed {
		if err := w.rig.Database.RecountSearchWordCounts(ctx, home); err != nil {
			t.Fatalf("list %s for a recount: %v", home, err)
		}
	}
	if got := apitest.SearchWordsListed(t, w.rig.Database, home); got != listed {
		t.Fatalf("%s listed for a recount = %t, want %t", home, got, listed)
	}
}

func (w statusLinesWorld) readers(t *testing.T) map[string]model.Viewer {
	t.Helper()
	readers := map[string]model.Viewer{statusLinesServer: apitest.EveryProjectViewer}
	for _, login := range []string{statusLinesOwner, statusLinesOutsider} {
		viewer, err := access.Resolve(t.Context(), w.rig.Database.Pool, model.BrowserActor(login))
		if err != nil {
			t.Fatalf("resolve what %s may read: %v", login, err)
		}
		readers[login] = viewer
	}
	return readers
}

func (w statusLinesWorld) counts(t *testing.T, viewer model.Viewer, lexemes []string) map[string]int {
	t.Helper()
	return w.countsOn(t, t.Context(), api.ServerDepsForTest(w.rig.Served).Store, viewer, lexemes)
}

func (w statusLinesWorld) countsOn(t *testing.T, ctx context.Context, database *store.Store, viewer model.Viewer, lexemes []string) map[string]int {
	t.Helper()
	_, df, err := searchkit.ReadRelatedTermCountsForTest(ctx, database.Pool, apitest.BrokerTestProject, lexemes, searchkit.RelatedExclusion{}, viewer)
	if err != nil {
		t.Fatalf("count %v: %v", lexemes, err)
	}
	return df
}

func (w statusLinesWorld) countsOnRequests(t *testing.T, requests *store.Store, roles *storetest.RequestRoles, name string, viewer model.Viewer, lexemes []string) map[string]int {
	t.Helper()
	ctx, _ := storetest.WithOwnRequestStatements(roles.Watch(store.WithViewer(t.Context(), store.Viewer{
		Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, Open: viewer.Open,
	}), "the count of "+name))
	onPool := w.countsOn(t, ctx, requests, viewer, lexemes)
	snapshot, err := requests.Pool.Snapshot(ctx)
	if err != nil {
		t.Fatalf("begin a snapshot of the request pool for %s: %v", name, err)
	}
	defer func() { _ = snapshot.Rollback(context.WithoutCancel(ctx)) }()
	_, inSnapshot, err := searchkit.ReadRelatedTermCountsForTest(ctx, snapshot, apitest.BrokerTestProject, lexemes, searchkit.RelatedExclusion{}, viewer)
	if err != nil {
		t.Fatalf("count %v in a snapshot of the request pool: %v", lexemes, err)
	}
	if !maps.Equal(inSnapshot, onPool) {
		t.Errorf("%s counts %v in a snapshot of the request pool, as the routes read, and %v on the request pool, want one answer", name, inSnapshot, onPool)
	}
	return onPool
}

func (w statusLinesWorld) picks(t *testing.T, viewer model.Viewer, title, text string) string {
	t.Helper()
	var picks []string
	for _, drop := range []bool{searchkit.DropUnheldTermsForTest, searchkit.PriceUnheldTerms} {
		picked, err := api.ServerPickRelatedTermsForTest(w.rig.Served, t.Context(), w.rig.Database.Pool, apitest.BrokerTestProject, text, title,
			searchkit.RelatedExclusion{}, viewer, drop)
		if err != nil {
			t.Fatalf("pick the terms of %q (drop %t): %v", title, drop, err)
		}
		picks = append(picks, relatedTermsExact(picked))
	}
	return strings.Join(picks, "\n")
}

// TestAStatusLineOfAHiddenIssueCountsAsAMissingLine: BRK holds a status comment that names an issue
// of a private project on a line that alone holds one rare word, and an issue of BRK on a line that
// alone holds another. The reader who does not see the private project counts the first word in no
// item and the second in one, and counts "issue", a word that only the stand-in of the hidden line
// shows that reader, in no item. The server and the project's owner count both rare words in one item
// and "issue" in none. Each path holds: on the kept counts and on the live count of a listed project,
// where the private project's key makes a word (PRIV) and where it makes none (THE, an English stop
// word). The owner and the other reader get the same counts from a request store, where the row
// policies hide the private project, on its pool and in a snapshot transaction as the routes read, and
// its transactions run as the request role. The check of indexes at the end of the binary does not
// judge those statements: as the request role, the count reads comments and asks whole.
func TestAStatusLineOfAHiddenIssueCountsAsAMissingLine(t *testing.T) {
	t.Parallel()
	lexemes := []string{"lantern", "gristmoor", "tallowmer", "issu"}
	seen := map[string]int{"lantern": 1, "gristmoor": 1, "tallowmer": 1, "issu": 0}
	want := map[string]map[string]int{
		statusLinesServer:   seen,
		statusLinesOwner:    seen,
		statusLinesOutsider: {"lantern": 1, "gristmoor": 0, "tallowmer": 1, "issu": 0},
	}
	for _, path := range statusLinesPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			w := newStatusLinesWorld(t, testserver.TestServerOptions{}, path.project, func(hidden, visible string) string {
				return "Dispatch moved the children below.\n\n" +
					"- " + hidden + " moved from `gristmoor` to `done` (`include_children`)\n" +
					"- " + visible + " moved from `tallowmere` to `done` (`include_children`)"
			})
			w.settle(t, path.listed)
			readers := w.readers(t)
			requireCounts := func(on, name string, df map[string]int) {
				t.Helper()
				for _, lexeme := range lexemes {
					if df[lexeme] != want[name][lexeme] {
						t.Errorf("%s, %s counts %q in %d items, want %d (all counts %v)", on, name, lexeme, df[lexeme], want[name][lexeme], df)
					}
				}
			}
			for _, name := range slices.Sorted(maps.Keys(readers)) {
				requireCounts("on the owner's pool", name, w.counts(t, readers[name], lexemes))
			}
			requests, roles := storetest.Request(t, w.rig.Database), &storetest.RequestRoles{}
			for _, name := range []string{statusLinesOwner, statusLinesOutsider} {
				requireCounts("on a request store", name, w.countsOnRequests(t, requests, roles, name, readers[name], lexemes))
			}
			roles.Require(t, "the counts on a request store", store.RequestRole)
		})
	}
}

// TestTheHiddenTextOfAStatusLineChangesNoCountOrPick: two databases differ only in the status name on
// the one hidden line of a status comment in BRK. In the first it holds "issue", in the second it does
// not. The reader who does not see the line's project gets the same word counts and the same picks of
// the related-item check and of the near-copy gate from both, on each path. The control is the
// project's owner, who counts "issue" in one more item in the first database.
func TestTheHiddenTextOfAStatusLineChangesNoCountOrPick(t *testing.T) {
	t.Parallel()
	const title, text, issue = "Lantern issue", "The lantern issue rota", "issu"
	lexemes := []string{"lantern", issue, "rota"}
	for _, path := range statusLinesPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			counted := map[string][]map[string]int{}
			picked := map[string][]string{}
			for _, status := range []string{"issue-review", "review"} {
				w := newStatusLinesWorld(t, testserver.TestServerOptions{}, path.project, func(hidden, _ string) string {
					return "Dispatch moved the children below.\n\n- " + hidden + " moved from `" + status + "` to `done`"
				})
				w.settle(t, path.listed)
				readers := w.readers(t)
				for _, login := range []string{statusLinesOwner, statusLinesOutsider} {
					counted[login] = append(counted[login], w.counts(t, readers[login], lexemes))
					picked[login] = append(picked[login], w.picks(t, readers[login], title, text))
				}
			}
			if got := counted[statusLinesOwner]; got[0][issue] != got[1][issue]+1 {
				t.Fatalf("the owner counts %q in %d items beside the status name that holds it and in %d beside the one that does not, want one more: the two databases do not differ in the hidden line",
					issue, got[0][issue], got[1][issue])
			}
			got := counted[statusLinesOutsider]
			for _, lexeme := range lexemes {
				if got[0][lexeme] != got[1][lexeme] {
					t.Errorf("the reader who does not see %s counts %q in %d items beside the status name that holds %q and in %d beside the one that does not",
						path.project, lexeme, got[0][lexeme], issue, got[1][lexeme])
				}
			}
			if got := picked[statusLinesOutsider]; got[0] != got[1] {
				t.Errorf("the reader who does not see %s picks\n%s\nbeside the status name that holds %q and\n%s\nbeside the one that does not",
					path.project, got[0], issue, got[1])
			}
		})
	}
}

// TestAHiddenLineChangesNoCountOrPickWhileAChangeWaits: two databases differ only in the status name on
// a hidden line of a status comment in BRK, which holds "issue" in the first. The totals hold the word
// counts of the state before one change, and the change waits for the pass that adds it: a visible item
// with the word beside the old line, a new line beside such an item, a line deleted, and a line
// edited. The reader who does not see the line's project gets the same counts and the same picks from
// both databases, and the count of the visible items alone. That holds with as many open changes as the
// exact count reads, with one more, where the words are counted live, and after the pass. The control
// is the project's owner, who counts the word in one more item while the first database has the line.
func TestAHiddenLineChangesNoCountOrPickWhileAChangeWaits(t *testing.T) {
	t.Parallel()
	const title, text, issue, apart = "Lantern issue", "The lantern issue rota", "issu", "review"
	lexemes := []string{"lantern", issue, "rota"}
	home := apitest.BrokerTestProject
	line := func(hidden, status string) string {
		return "Dispatch moved the children below.\n\n- " + hidden + " moved from `" + status + "` to `done`"
	}
	for _, change := range []struct {
		name        string
		lineBefore  bool
		visible     int
		ownerBefore int
		ownerAfter  int
		make        func(t *testing.T, w statusLinesWorld, status string)
	}{
		{"a new visible item beside an old hidden line", true, 1, 1, 1, func(t *testing.T, w statusLinesWorld, _ string) {
			apitest.SeedExec(t, w.rig.Database, "write a visible item", seedRelatedItemsSQL, home, title, 1)
		}},
		{"a new hidden line beside a visible item", false, 1, 0, 1, func(t *testing.T, w statusLinesWorld, status string) {
			testserver.StoreLegacyStatusComment(t, w.rig, w.parent, line(w.hidden, status))
		}},
		{"a hidden line deleted", true, 0, 1, 0, func(t *testing.T, w statusLinesWorld, _ string) {
			apitest.SeedExec(t, w.rig.Database, "delete the status comment",
				`update comments set body = '', suggestion = null, deleted_at = now() where issue_key = $1`, w.parent)
		}},
		{"a hidden line edited", true, 0, 1, 0, func(t *testing.T, w statusLinesWorld, _ string) {
			apitest.SeedExec(t, w.rig.Database, "edit the status comment",
				`update comments set body = $2, search = search_vector('', search_text($2)) where issue_key = $1`, w.parent, line(w.hidden, "waiting"))
		}},
	} {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			type answer struct {
				owner, outsider map[string]int
				picks           string
			}
			stages := []string{"before the change", "before the pass", "before the pass, with as many open changes as the exact count reads", "before the pass, with one more", "after the pass"}
			var answers [2][]answer
			for index, status := range []string{"issue-review", apart} {
				trace := &apitest.StatementTrace{}
				w := newStatusLinesWorld(t, testserver.TestServerOptions{Tracer: trace}, apitest.PrivateTestProject, func(hidden, _ string) string {
					if change.lineBefore {
						return line(hidden, status)
					}
					return line(hidden, apart)
				})
				if !change.lineBefore {
					w.rig.Issue(t, home, title, nil)
				}
				w.settle(t, false)
				readers := w.readers(t)
				ask := func(wantLive bool) {
					t.Helper()
					before := len(statementsOf(trace))
					answers[index] = append(answers[index], answer{
						owner: w.counts(t, readers[statusLinesOwner], lexemes), outsider: w.counts(t, readers[statusLinesOutsider], lexemes),
						picks: w.picks(t, readers[statusLinesOutsider], title, text),
					})
					if live := slices.Contains(statementsOf(trace)[before:], searchkit.RelatedTermShownCountsSQLForTest); live != wantLive {
						t.Errorf("%s the words were counted live = %t, want %t", stages[len(answers[index])-1], live, wantLive)
					}
				}
				open := func(upTo int) {
					t.Helper()
					var rows int
					if err := w.rig.Database.Pool.QueryRow(t.Context(), `select count(*) from search_word_changes where project_key = $1`, home).Scan(&rows); err != nil {
						t.Fatalf("count the open changes: %v", err)
					}
					if rows == 0 {
						t.Fatal("no change waits for the pass")
					}
					apitest.SeedExec(t, w.rig.Database, "leave more changes open", `
						insert into search_word_changes (project_key, items, removed, words, changes)
						select $1, 0, 0, '{}', '{}' from generate_series(1, $2::int)`, home, max(upTo-rows, 0))
				}
				ask(false)
				change.make(t, w, status)
				writeSearchItemsWithoutThePass(t, t.Context(), w.rig.Database)
				open(0)
				ask(false)
				open(searchkit.RelatedOpenChangesMaxForTest)
				ask(false)
				open(searchkit.RelatedOpenChangesMaxForTest + 1)
				ask(true)
				if err := w.rig.Database.ApplySearchWordChanges(t.Context()); err != nil {
					t.Fatalf("add the open changes to the totals: %v", err)
				}
				ask(false)
			}
			for stage, name := range stages {
				first, second := answers[0][stage], answers[1][stage]
				more, visible := change.ownerAfter, change.visible
				if stage == 0 {
					more = change.ownerBefore
					if change.lineBefore {
						visible = 0
					}
				}
				if first.owner[issue] != second.owner[issue]+more {
					t.Errorf("%s the owner counts %q in %d items and in %d, want %d more in the database whose line holds it", name, issue, first.owner[issue], second.owner[issue], more)
				}
				for index, got := range []answer{first, second} {
					if got.outsider[issue] != visible {
						t.Errorf("%s, in database %d, the reader who does not see the line counts %q in %d items, want the %d visible", name, index+1, issue, got.outsider[issue], visible)
					}
				}
				for _, lexeme := range lexemes {
					if first.outsider[lexeme] != second.outsider[lexeme] {
						t.Errorf("%s the reader who does not see the line counts %q in %d items and in %d, want one count", name, lexeme, first.outsider[lexeme], second.outsider[lexeme])
					}
				}
				if first.picks != second.picks {
					t.Errorf("%s the reader who does not see the line picks\n%s\nand\n%s\nwant one pick", name, first.picks, second.picks)
				}
				if stage > 0 && first.picks != answers[0][len(stages)-1].picks {
					t.Errorf("%s the reader who does not see the line picks\n%s\nand after the pass\n%s\nwant one pick", name, first.picks, answers[0][len(stages)-1].picks)
				}
			}
		})
	}
}

// TestAWordThatTheCheckedIssueJustTookCountsForTheOtherItem: the totals hold a word for one other item.
// The checked issue takes the word in a retitle, which waits for the pass. A count that leaves the issue
// out still has the other item, for each reader. Where the other items that hold a word are one more
// than the match budget, the checked issue's own row brings their count back into it for none.
func TestAWordThatTheCheckedIssueJustTookCountsForTheOtherItem(t *testing.T) {
	t.Parallel()
	w := newStatusLinesWorld(t, testserver.TestServerOptions{}, apitest.PrivateTestProject, func(hidden, _ string) string {
		return "Dispatch moved the children below.\n\n- " + hidden + " moved from `review` to `done`"
	})
	home := apitest.BrokerTestProject
	w.rig.Issue(t, home, "Astrolabe drift", nil)
	checked := w.rig.Issue(t, home, "Harbour notes", nil)
	apitest.SeedExec(t, w.rig.Database, "write items for the totals", seedRelatedItemsSQL, home, "ballast", searchkit.RelatedMatchBudgetForTest+100)
	w.settle(t, false)
	if err := w.rig.Database.ApplySearchWordChanges(t.Context()); err != nil {
		t.Fatalf("add the items' changes to the totals: %v", err)
	}
	apitest.SeedExec(t, w.rig.Database, "retitle the checked issue", `update issues set title = 'Astrolabe quokka' where key = $1`, checked)
	writeSearchItemsWithoutThePass(t, t.Context(), w.rig.Database)
	apitest.SeedExec(t, w.rig.Database, "write other items with a new word", seedRelatedItemsSQL, home, "quokka", searchkit.RelatedMatchBudgetForTest+1)
	exclude := *searchkit.NewRelatedExclusionForTest(core.RelatedExclusionFieldsForTest{IssueKey: checked})
	require := func(when string) {
		t.Helper()
		for name, viewer := range w.readers(t) {
			_, df, err := searchkit.ReadRelatedTermCountsForTest(t.Context(), w.rig.Database.Pool, home, []string{"astrolab", "quokka"}, exclude, viewer)
			if err != nil {
				t.Fatalf("count for %s: %v", name, err)
			}
			if df["astrolab"] != 1 || df["quokka"] != searchkit.RelatedMatchBudgetForTest+1 {
				t.Errorf("%s, without the checked issue %s counts %v, want astrolab in 1 item and quokka in %d", when, name, df, searchkit.RelatedMatchBudgetForTest+1)
			}
		}
	}
	require("before the pass")
	if err := w.rig.Database.ApplySearchWordChanges(t.Context()); err != nil {
		t.Fatalf("add the open changes to the totals: %v", err)
	}
	require("after the pass")
}

// TestTheTermsStepReadsOnlyTheStatusLinesThatHoldAPickedWordAndAHiddenKey: BRK holds 3,000 items that
// hold the text's words and three sets of status comments: 40 name an issue of PRIV beside a rare word,
// 160 name an issue of PRIV without it, and 160 name an issue of BRK beside it. The server sends the
// kept-count statement that it sent before. The owner and the reader who does not see PRIV send the
// statement that subtracts hidden lines. That statement reads search_items by its indexes alone, and
// reads fewer rows of it than either set of 160: only the status comments that hold a picked word and a
// word of the key of a project that the reader does not see. The control is the rare word, which the
// server and the owner count in 200 status comments and the other reader in 160.
func TestTheTermsStepReadsOnlyTheStatusLinesThatHoldAPickedWordAndAHiddenKey(t *testing.T) {
	t.Parallel()
	const items, hiddenPicked, apart = 3000, 40, 160
	trace := &apitest.StatementTrace{}
	line := func(key, status string) string {
		return "Dispatch changed the issues below.\n\n- " + key + " moved from `" + status + "` to `done` (`include_children`)"
	}
	w := newStatusLinesWorld(t, testserver.TestServerOptions{Tracer: trace}, apitest.PrivateTestProject,
		func(hidden, _ string) string { return line(hidden, "vexmarrow") })
	for index := range hiddenPicked - 1 + 2*apart {
		key, status := w.hidden, "vexmarrow"
		switch {
		case index < hiddenPicked-1:
		case index < hiddenPicked-1+apart:
			status = "review"
		default:
			key = w.visible
		}
		testserver.StoreLegacyStatusComment(t, w.rig, w.parent, line(key, status))
	}
	w.settle(t, false)
	home := apitest.BrokerTestProject
	apitest.SeedExec(t, w.rig.Database, "write the project's other items", seedRelatedItemsSQL, home, "harbour lantern rota", items)
	if err := w.rig.Database.ApplySearchWordChanges(t.Context()); err != nil {
		t.Fatalf("add the items' words to the totals: %v", err)
	}
	apitest.SeedExec(t, w.rig.Database, "read the statistics", `analyze search_items, comments, search_word_counts`)
	texts := map[string][]string{
		"a word the hidden lines hold":  {"harbour", "lantern", "rota", "vexmarrow"},
		"no word the hidden lines hold": {"harbour", "lantern", "rota"},
	}
	wantSent := map[string]string{
		statusLinesServer:   searchkit.RelatedTermSetSQLForTest,
		statusLinesOwner:    searchkit.RelatedTermShownSetSQLForTest,
		statusLinesOutsider: searchkit.RelatedTermShownSetSQLForTest,
	}
	wantRare := map[string]int{statusLinesServer: hiddenPicked + apart, statusLinesOwner: hiddenPicked + apart, statusLinesOutsider: apart}
	kept := []string{searchkit.RelatedTermSetSQLForTest, searchkit.RelatedTermShownSetSQLForTest,
		searchkit.RelatedTermCountsSQLForTest, searchkit.RelatedTermShownCountsSQLForTest}
	readers := w.readers(t)
	for _, text := range slices.Sorted(maps.Keys(texts)) {
		lexemes := texts[text]
		for _, name := range slices.Sorted(maps.Keys(readers)) {
			viewer := readers[name]
			before := len(statementsOf(trace))
			df := w.counts(t, viewer, lexemes)
			sent := slices.DeleteFunc(statementsOf(trace)[before:], func(sql string) bool { return !slices.Contains(kept, sql) })
			if len(sent) != 1 || sent[0] != wantSent[name] {
				t.Errorf("%s, %s: the count sent %d of the terms step's statements, want the one that %s sends", text, name, len(sent), name)
				continue
			}
			if slices.Contains(lexemes, "vexmarrow") && df["vexmarrow"] != wantRare[name] {
				t.Errorf("%s counts the rare word in %d items, want %d (all counts %v)", name, df["vexmarrow"], wantRare[name], df)
			}
			arguments := []any{lexemes, home, "", nil}
			if sent[0] == searchkit.RelatedTermShownSetSQLForTest {
				words, keyless, err := searchkit.ReadRelatedHiddenKeyWordsForTest(t.Context(), w.rig.Database.Pool, viewer)
				if err != nil {
					t.Fatal(err)
				}
				arguments = append(arguments, access.VisibilityArgument(viewer), words, keyless)
			}
			plan, raw := apitest.AnalyzePlan(t, w.rig.Database, sent[0], arguments...)
			for _, node := range plan.EveryNode() {
				if node.NodeType == "Seq Scan" && node.RelationName == "search_items" && node.Loops > 0 {
					t.Errorf("%s, %s: the statement scans search_items whole:\n%s", text, name, raw)
				}
			}
			rows := plan.RowsRead("search_items")
			t.Logf("%s, %s: %.0f rows of search_items read in %.3f ms", text, name, rows, plan.TotalTime)
			if rows >= apart {
				t.Errorf("%s, %s: the statement reads %.0f rows of search_items, want fewer than %d: no more than the status comments that hold a picked word and a word of a hidden key:\n%s",
					text, name, rows, apart, raw)
			}
		}
	}
}
