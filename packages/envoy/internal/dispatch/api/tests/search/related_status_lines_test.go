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
