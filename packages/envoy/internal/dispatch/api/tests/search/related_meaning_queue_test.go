//go:build testhooks

package search_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestTheRelatedCheckReachesItsNearestIssueAtItsOneProjectDepth(t *testing.T) {
	t.Parallel()
	const project = "HOME"
	query := (core.RelatedRequest{Title: walkTwinCheckTitle, Text: walkTwinCheckText}).CheckText()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{query: apitest.QueryVector()}}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Embedder: embedder, MeaningVectorArms: true, MeaningVectorExactWindows: 1,
	})
	apitest.CreateSuggestionProject(t, handler, project)
	served.MeaningGraphTuning = func(kind store.MeaningGraphKind) store.MeaningGraphKind {
		if kind.Key == "issue" {
			kind.L, kind.D, kind.OneProjectDepth = 5, 5, 15
		}
		return kind
	}
	for n := range 10 {
		title := fmt.Sprintf("Meridian gauge %d", n+1)
		embedder.Vectors[apitest.IssueEmbeddingText(title, "")] = walkTwinDecoy(0.6+float64(n)/1000, 2+n, 1500+n)
		apitest.CreateSearchIssue(t, handler, project, title, "")
	}
	const title = "Sextant calibration record"
	embedder.Vectors[apitest.IssueEmbeddingText(title, "")] = apitest.AngledVector(0.8, 40)
	nearest := apitest.CreateSearchIssue(t, handler, project, title, "")
	testserver.AwaitBackgroundWrites(t, served)
	testserver.WindowOwedOwners(t, (*api.ServerDepsForTest(served)))
	apitest.ProcessAllPending(t, database, embedder)
	buildWalkTwinGraphs(t, database, project)

	response := apitest.WantStatus(t, "the related-item check of HOME", apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/projects/HOME/related", map[string]any{"title": walkTwinCheckTitle, "text": walkTwinCheckText}, "alice"), http.StatusOK)
	offered := apitest.DecodeBody[displaymodel.Suggestions](t, response)
	if !slices.ContainsFunc(offered.Related, func(item displaymodel.WriteSuggestion) bool { return item.Owner.Key == nearest }) {
		t.Errorf("the related-item check of HOME offered %v without %s, the nearest issue by its full vector, which its walk reaches only at the one-project depth (search %s)",
			offered.Related, nearest, offered.Search)
	}

	exactOptions := testserver.TestServerOptions{Store: database, Embedder: embedder, MeaningVectorArms: true, MeaningVectorExactWindows: 1 << 30}
	exact, _, _, _ := testserver.NewRegisteredTestServer(t, exactOptions)
	reference := apitest.DecodeBody[displaymodel.Suggestions](t, apitest.WantStatus(t, "the exact related-item check of HOME",
		apitest.DispatchRequest(t, exact, http.MethodPost, "/api/v1/projects/HOME/related",
			map[string]any{"title": walkTwinCheckTitle, "text": walkTwinCheckText}, "alice"), http.StatusOK))
	if !slices.ContainsFunc(reference.Related, func(item displaymodel.WriteSuggestion) bool { return item.Owner.Key == nearest }) {
		t.Fatalf("the exact related-item check offered %v without its nearest issue %s", reference.Related, nearest)
	}
}

func relatedQueueOptions(embedder embed.Embedder) testserver.TestServerOptions {
	return testserver.TestServerOptions{Embedder: embedder, MeaningVectorArms: true, Clock: clocktest.Held()}
}

func failTheReachRead(t *testing.T, database *store.Store) {
	t.Helper()
	apitest.SeedExec(t, database, "make the reach unavailable", `alter table public.meaning_vectors_residency rename to unavailable_residency`)
}

func loseTheFillRecord(t *testing.T, database *store.Store, served *api.ServerForTest) (restore func()) {
	t.Helper()
	forget := func() {
		core.FillRecordReadLastForTest(&served.MeaningVectorsFill).Store(int32(core.FillNotDoneForTest))
		core.FillRecordReadRereadAtForTest(&served.MeaningVectorsFill).Store(0)
	}
	apitest.SeedExec(t, database, "take the fill's record away", `alter table public.meaning_vectors_fill rename to meaning_vectors_fill_away`)
	forget()
	return func() {
		t.Helper()
		apitest.SeedExec(t, database, "bring the fill's record back", `alter table public.meaning_vectors_fill_away rename to meaning_vectors_fill`)
		forget()
	}
}

// A related-item check whose meaning queue left slices out answers by keywords and says that meaning
// search failed, since its contract has no word for a part of the meaning half. So does one that
// cannot read whether the vector fill is done, which must not read the graphs of every project
// instead. The same check with the queue whole says meaning and keywords, the control.
func TestARelatedCheckWhoseMeaningQueueLeftSlicesOutAnswersByKeywords(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, relatedQueueOptions(&apitest.FakeEmbedder{}))
	apitest.CreateSuggestionProject(t, handler, "HOME")
	key := apitest.CreateSearchIssue(t, handler, "HOME", "Zeppelin hangar planning", "")
	check := func(what string) displaymodel.Suggestions {
		t.Helper()
		return apitest.DecodeBody[displaymodel.Suggestions](t, apitest.WantStatus(t, what, apitest.DispatchRequest(t, handler, http.MethodPost,
			"/api/v1/projects/HOME/related", map[string]any{"title": "Zeppelin hangar"}, "alice"), http.StatusOK))
	}
	if whole := check("control: the check with its queue whole"); whole.Search != core.RelatedMeaningAndKeywords || whole.SearchNote != "" {
		t.Fatalf("control: the check with its queue whole says %q, %q, want %q and no note", whole.Search, whole.SearchNote, core.RelatedMeaningAndKeywords)
	}
	byKeywords := func(what string) {
		t.Helper()
		partial := check(what)
		if note := core.RelatedKeywordsOnlyNoteForTest(core.RelatedReasonMeaningFailed, ""); partial.Search != core.RelatedKeywordsOnly || partial.SearchNote != note {
			t.Errorf("%s says %q, %q, want %q, %q", what, partial.Search, partial.SearchNote, core.RelatedKeywordsOnly, note)
		}
		if !slices.ContainsFunc(partial.Related, func(item displaymodel.WriteSuggestion) bool { return item.Owner.Key == key }) {
			t.Errorf("%s offers %+v, want %s", what, partial.Related, key)
		}
	}
	restore := loseTheFillRecord(t, database, served)
	byKeywords("the check that cannot read the fill's record")
	restore()
	failTheReachRead(t, database)
	byKeywords("the check whose queue left slices out")
}

// A cross-project leg whose meaning queue left slices out fails, so the check drops it as a failed
// read, as crossProjectDropReason names it, and so does one that cannot read whether the vector fill
// is done. The same leg with the queue whole offers the other
// project's answered question, the control.
func TestACrossProjectLegWhoseMeaningQueueLeftSlicesOutFails(t *testing.T) {
	t.Parallel()
	embedder := apitest.NewCrossProjectEmbedder()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, relatedQueueOptions(embedder))
	apitest.CreateSuggestionProject(t, handler, "HOME")
	apitest.CreateSuggestionProject(t, handler, "OTHER")
	owner := apitest.CreateSearchIssue(t, handler, "OTHER", "Backlog runbook", "What to do when the backlog grows.")
	offered := testserver.SeedAnsweredQuestion(t, handler, database, embedder, owner,
		"When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.9, 2)
	apitest.ProcessAllPending(t, database, embedder)
	ctx := core.WithHeldViewer(t.Context(), apitest.EveryProjectViewer)
	leg := func() ([]displaymodel.SearchResult, error) {
		return api.ServerRelatedOtherProjectsForTest(served, ctx, apitest.QueryVector(), "HOME", embedder.Identity(), apitest.EveryProjectViewer, nil)
	}
	if whole, err := leg(); err != nil || !slices.ContainsFunc(whole, func(result displaymodel.SearchResult) bool { return result.ID == offered }) {
		t.Fatalf("control: the leg with its queue whole answers %+v, %v, want the answered question %s", whole, err, offered)
	}
	fails := func(what string) {
		t.Helper()
		if partial, err := leg(); err == nil || core.CrossProjectDropReasonForTest(ctx, err) != core.CrossProjectReadFailed {
			t.Errorf("%s answers %d questions and the error %v, want a failed read", what, len(partial), err)
		}
	}
	restore := loseTheFillRecord(t, database, served)
	fails("the leg that cannot read the fill's record")
	restore()
	failTheReachRead(t, database)
	fails("the leg whose meaning queue left slices out")
}

// TestAMovingProjectAloneIsLeftOutOfTheRelatedCheck holds the related-item check of a question of
// HOME, while MOVE's vectors stand outside meaning_vectors, to three rules. It leaves out MOVE alone
// and still offers what the other projects answered. Its record counts the project it left out, and
// one line of the log names it. A reader who may not read MOVE is offered what they were offered
// before, and neither the record of their check nor the log shows that anything moves.
//
// alice may read every project, rita HOME and OTHER, and mona HOME and MOVE. MOVE's answered
// question stands nearest. A check in MOVE itself falls back to keywords while its vectors move.
func TestAMovingProjectAloneIsLeftOutOfTheRelatedCheck(t *testing.T) {
	t.Parallel()
	const alice, rita, mona = "alice", "rita@example.com", "mona@example.com"
	embedder := apitest.NewCrossProjectEmbedder()
	for _, text := range apitest.CrossProjectQueryTexts() {
		embedder.Vectors[text] = apitest.QueryVector()
	}
	logged, logger := apitest.ServerLog()
	options := relatedQueueOptions(embedder)
	options.Logger, options.RelatedBound = logger, apitest.MeaningVerdictBound(t)
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, options)
	testserver.CrossProjectAsker(t, handler, database, embedder, "HOME")
	seeded := func(project, title, question, answer string, similarity float64) string {
		t.Helper()
		apitest.CreateSuggestionProject(t, handler, project)
		owner := apitest.CreateSearchIssue(t, handler, project, title, "What to do when the backlog grows.")
		return testserver.SeedAnsweredQuestion(t, handler, database, embedder, owner, question, answer, similarity, 2)
	}
	other := seeded("OTHER", "Backlog runbook", "When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.8)
	moving := seeded("MOVE", "Drain notes", "Which queue do we drain first at peak?",
		"Drain the mail queue first; the audit queue can wait.", 0.9)
	testserver.SeedMember(t, database, deps, rita, "restricted", "HOME")
	testserver.SeedMember(t, database, deps, rita, "restricted", "OTHER")
	testserver.SeedMember(t, database, deps, mona, "restricted", "HOME")
	testserver.SeedMember(t, database, deps, mona, "restricted", "MOVE")
	apitest.ProcessAllPending(t, database, embedder)
	apitest.SeedExec(t, database, "the meaning vector fill done", `update meaning_vectors_fill set done = true, paused = false, backup_ref = 'test'`)
	graphs(t, database)

	hosts := 0
	ask := func(login string) (offered []string, record string, lines []string) {
		t.Helper()
		hosts++
		spec := "# Spec\n\nThe rota of the week.\n"
		host := testserver.CreateAdviceIssue(t, handler, "HOME", fmt.Sprintf("Weekly rota %d", hosts), &spec).Key
		testserver.AwaitBackgroundWrites(t, served)
		before := len(logged.String())
		suggestions := apitest.CrossAdvice(t, login+"'s ask create", apitest.DispatchRequest(t, handler, http.MethodPost,
			"/api/v1/issues/"+host+"/asks", map[string]any{"question": apitest.CrossProjectQuestion}, login))
		testserver.AwaitBackgroundWrites(t, served)
		if suggestions.Search != core.RelatedMeaningAndKeywords {
			t.Errorf("%s's check searched by %q (%s), want %q", login, suggestions.Search, suggestions.SearchNote, core.RelatedMeaningAndKeywords)
		}
		if err := database.Pool.QueryRow(t.Context(), `select format('dropped %s, reason %s, left out %s',
				coalesce(kept.of->>'cross_project_dropped', 'null'), coalesce(kept.of->>'cross_project_drop_reason', 'null'), coalesce(kept.of->>'cross_project_left_out', 'null'))
			from (select to_jsonb(r) as of from related_checks r where source_issue_key = $1 and source_kind = 'ask') kept`, host).Scan(&record); err != nil {
			t.Fatalf("read the record of %s's check: %v", login, err)
		}
		for line := range strings.Lines(logged.String()[before:]) {
			if strings.Contains(line, "MOVE") || strings.Contains(line, "related-item check") {
				lines = append(lines, line)
			}
		}
		return apitest.CrossProjectItemIDs(suggestions.OtherProjects), record, lines
	}
	const whole = "dropped false, reason null, left out 0"
	requireWhole := func(stage, login string, want ...string) {
		t.Helper()
		if offered, record, lines := ask(login); !slices.Equal(offered, want) || record != whole || len(lines) != 0 {
			t.Errorf("%s: %s is offered %v, recorded as %q, with the log lines %q; want %v, %q and no line", stage, login, offered, record, lines, want, whole)
		}
	}
	requireLeftOut := func(login string, want ...string) {
		t.Helper()
		offered, record, lines := ask(login)
		if !slices.Equal(offered, want) || record != "dropped false, reason null, left out 1" {
			t.Errorf("while MOVE moves %s is offered %v, recorded as %q; want %v and one project left out", login, offered, record, want)
		}
		if len(lines) != 1 || !strings.Contains(lines[0], "level=WARN") || !strings.Contains(lines[0], "MOVE") {
			t.Errorf("while MOVE moves %s's check logs %q, want one warning that names MOVE", login, lines)
		}
	}
	every := func(stage string) {
		t.Helper()
		requireWhole(stage, alice, moving, other)
		requireWhole(stage, rita, other)
		requireWhole(stage, mona, moving)
	}
	inMove := func(stage, want string) {
		t.Helper()
		if got := apitest.CrossRouteSuggestions(t, stage+": the check in MOVE", apitest.DispatchRequest(t, handler, http.MethodPost,
			"/api/v1/projects/MOVE/related", map[string]any{"title": apitest.CrossProjectQuestion}, alice)); got.Search != want {
			t.Errorf("%s: the check in MOVE searched by %q, want %q", stage, got.Search, want)
		}
	}

	every("control: before the move")
	inMove("control: before the move", core.RelatedMeaningAndKeywords)
	apitest.SeedExec(t, database, "detach MOVE's partition", `alter table public.meaning_vectors detach partition public.meaning_vectors_p_move`)
	requireLeftOut(alice, other)
	requireLeftOut(mona)
	requireWhole("while MOVE moves", rita, other)
	inMove("while MOVE moves", core.RelatedKeywordsOnly)
	if err := database.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatalf("end the move: %v", err)
	}
	every("after the move")
}
