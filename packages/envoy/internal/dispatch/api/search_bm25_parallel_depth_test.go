package api

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (w *kindHelpersWorld) read(t *testing.T, viewer model.Viewer, connections int) searchBM25Read {
	t.Helper()
	w.served.deps.KeywordHelperConnections = connections
	parameters := searchParameters{text: "sextant calibration", limit: searchMaxLimit, viewer: viewer}
	helpers := w.served.prepareSearchKindRead(t.Context(), parameters, time.Now().Add(time.Minute))
	defer helpers.close()
	parameters.keywordHelpers = helpers
	tx, err := w.served.beginKeywordRead(t.Context(), parameters, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	read, err := readBM25(t.Context(), tx, parameters, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if connections != 0 && helpers.opened != 2 {
		t.Fatalf("the read opened %d helpers, want 2", helpers.opened)
	}
	return read
}

func TestKeywordKindHelpersKeepEachHundredAndTheCappedTotal(t *testing.T) {
	t.Parallel()
	w := newKindHelpersWorld(t)
	const crowd = contracts.SearchKindDepth + 11
	seedExec(t, w.database, "ranked titles", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'KHLP-' || (1000 + n), 'KHLP', 1000 + n, 'Sextant calibration ' || n,
		       '{"kind":"user","id":"alice"}', 'L' || lpad(n::text, 4, '0')
		  from generate_series(1, $1::int) n`, crowd)
	seedExec(t, w.database, "documents", `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		select 'KHLP-' || (1000 + n), 'KHLP', 'spec', 'Sextant calibration ' || n, 'doc', true, '{"kind":"user","id":"alice"}'
		  from generate_series(1, $1::int) n`, crowd)
	seedExec(t, w.database, "document versions", `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select id, 1, 'The sextant needs calibration.', '[]' from artifacts
		 where project_key = 'KHLP' and split_part(issue_key, '-', 2)::int > 1000`)
	comments := func(issue, body string) {
		t.Helper()
		seedExec(t, w.database, "comments", `
			insert into comments (issue_key, author, body)
			select $1, '{"kind":"user","id":"alice"}', $2 || n || '.' from generate_series(1, $3::int) n`, issue, body, crowd)
	}
	comments(w.issue, "The sextant needs calibration ")
	seedExec(t, w.database, "asks", `
		insert into asks (issue_key, author, question)
		select $1, '{"kind":"user","id":"alice"}', 'Which sextant needs calibration ' || n || '?'
		  from generate_series(1, $2::int) n`, w.issue, crowd)
	seedSextantMessagesBySQL(t, w.database, w.issue, decidedSearchCountCap+1)
	private := createInteractionIssue(t, w.handler, "KPRV", "A private log", "").Key
	comments(private, "Sextant sextant calibration calibration ")
	makeProjectPrivate(t, w.database, w.served.deps, "KPRV")
	seedMember(t, w.database, w.served.deps, "bob", "full", "")
	awaitBackgroundWrites(t, w.served)
	drainSearchItems(t, t.Context(), w.database)

	hidden := map[string]bool{}
	var ids []string
	if err := w.database.Pool.QueryRow(t.Context(), `select array_agg(id::text) from comments where issue_key = $1`, private).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		hidden[id] = true
	}
	bob, err := access.Resolve(t.Context(), w.database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatal(err)
	}
	for _, reader := range []struct {
		name       string
		viewer     model.Viewer
		seesHidden bool
	}{{"a reader of every project", everyProjectViewer, true}, {"bob, who may not read the private project", bob, false}} {
		want, got := w.read(t, reader.viewer, 0), w.read(t, reader.viewer, 2)
		if !slices.Equal(got.lists, want.lists) || !slices.Equal(got.kinds, want.kinds) || !slices.Equal(got.ids, want.ids) || !slices.Equal(got.written, want.written) {
			t.Errorf("%s: the split read differs from the one statement's:\ngot  %v %v\nwant %v %v", reader.name, got.kinds, got.ids, want.kinds, want.ids)
		}
		held, sawHidden := map[string]int{}, false
		for i, kind := range got.kinds {
			sawHidden = sawHidden || hidden[got.ids[i]]
			if got.lists[i] == searchListKeyword {
				held[kind]++
			}
		}
		for _, kind := range searchIndexedKinds {
			if held[kind] != contracts.SearchKindDepth {
				t.Errorf("%s: the split read holds %d %ss, want %d", reader.name, held[kind], kind, contracts.SearchKindDepth)
			}
		}
		if sawHidden != reader.seesHidden {
			t.Errorf("%s: the split read holds a comment of the private project: %t, want %t", reader.name, sawHidden, reader.seesHidden)
		}
	}

	w.served.deps.KeywordHelperConnections = 0
	want := w.search(t, "depth-single")
	w.served.deps.KeywordHelperConnections = 2
	got := w.search(t, "depth-split")
	requireSameKindPage(t, got, want)
	if !got.TotalCapped || got.Total != decidedSearchCountCap {
		t.Fatalf("the split search counts %d, capped %t, want %d and true", got.Total, got.TotalCapped, decidedSearchCountCap)
	}
}

func TestKeywordHelpersLeaveOtherPathsOnTheirSingleStatement(t *testing.T) {
	t.Parallel()
	w := newKindHelpersWorld(t)
	member := model.Viewer{Person: "bob@example.com", Restricted: true, Sees: []string{"KHLP"}}
	for _, row := range []struct {
		name       string
		viewer     model.Viewer
		parameters searchParameters
		broadened  bool
	}{
		{"the built-in ranker", everyProjectViewer, searchParameters{text: "sextant", builtin: true}, false},
		{"a restricted member", member, searchParameters{text: "sextant"}, false},
		{"an exclusion", everyProjectViewer, searchParameters{text: "sextant -missingword"}, false},
		{"a read that is broadened", everyProjectViewer, searchParameters{text: `sextant "brass quillfeather wobbles"`}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			run := func(connections int) (string, []searchStep) {
				w.served.deps.KeywordHelperConnections = connections
				trace := newSearchTrace()
				parameters := row.parameters
				parameters.limit, parameters.viewer = searchMaxLimit, row.viewer
				answer, err := w.served.runKeywordSearch(withHeldViewer(withSearchTrace(t.Context(), trace), row.viewer), parameters, time.Minute)
				if err != nil {
					t.Fatal(err)
				}
				if len(answer.Results) == 0 || answer.Query.Broadened != row.broadened {
					t.Fatalf("%d results, broadened %t; want some, and broadened %t", len(answer.Results), answer.Query.Broadened, row.broadened)
				}
				return kindPageLine(answer), trace.steps
			}
			want, _ := run(0)
			got, steps := run(2)
			if got != want {
				t.Errorf("the answer changed with helpers on:\ngot  %s\nwant %s", got, want)
			}
			if slices.ContainsFunc(steps, func(step searchStep) bool { return step.Name == "bm25_helpers" }) {
				t.Errorf("the search asked for helpers: %+v", steps)
			}
		})
	}
}
