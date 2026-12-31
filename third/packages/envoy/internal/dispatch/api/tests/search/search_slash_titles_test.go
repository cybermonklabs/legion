//go:build testhooks

package search_test

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The owner's example (INFRA-8556): `write the spec for legion` finds the issue titled
// `Write "The Spec" for Dispatch/Legion/Envoy`, whose title holds legion only between slashes,
// which PostgreSQL's parser reads as one token with the words around it. It is the one issue
// whose name holds every word of the query, so the title list holds it and the answer leads with
// it, above issues whose texts hold some of the words more often than its own does.
func TestASearchFindsATitleWordWrittenBetweenSlashes(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	spec := apitest.CreateInteractionIssue(t, handler, "RSLASH", `Write "The Spec" for Dispatch/Legion/Envoy`,
		"One document that says what the three programs promise.")
	for _, issue := range []struct{ title, spec string }{
		{"Write a spec for the CLI", "Write the spec first. The spec says how to write each command: write it before the code, and spec every flag."},
		{"Legion spec cleanup", "The Legion spec lists each Legion role. Clean the spec of the Legion roles no daemon runs."},
		{"Write down the Legion daemon restarts", "Write down each restart of the Legion daemon: Legion, Legion, Legion."},
		{"Spec review checklist", "Each spec review reads the spec whole."},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "RSLASH", "title": issue.title, "spec": issue.spec, "force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create the issue %q: status=%d body=%s", issue.title, response.Code, response.Body.String())
		}
	}
	const q = "write the spec for legion"
	ctx := t.Context()
	apitest.DrainSearchItems(t, ctx, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	read, err := testserver.ReadBM25ForTest(ctx, tx, *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: q, Limit: core.SearchDefaultLimitForTest, Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer}), time.Minute)
	_ = tx.Rollback(ctx)
	if err != nil {
		t.Fatalf("read %q: %v", q, err)
	}
	var titled []string
	for i := range core.SearchBM25ReadIdsForTest(&read) {
		if core.SearchBM25ReadListsForTest(&read)[i] == core.SearchListTitleForTest {
			titled = append(titled, core.SearchBM25ReadKindsForTest(&read)[i]+"/"+core.SearchBM25ReadIdsForTest(&read)[i])
		}
	}
	if !slices.Equal(titled, []string{"issue/" + spec.Key}) {
		t.Errorf("q=%q: the title list holds %v; want only the issue %s, whose name holds every word", q, titled, spec.Key)
	}
	for _, mode := range []string{"true", "false"} {
		body := apitest.SearchResponse(t, handler, url.Values{"q": {q}, "kind": {"issue"}, "project": {"RSLASH"}, "keywords_only": {mode}}.Encode())
		var found []string
		for _, result := range body.Results {
			found = append(found, result.ID)
		}
		if len(found) == 0 || found[0] != spec.Key {
			t.Errorf("keywords_only=%s: q=%q answers %v; want %s first, the one issue whose title holds every word", mode, q, found, spec.Key)
		}
	}
}

func slashTitleLists(t *testing.T, database *store.Store, q string, builtin bool) (titled, keyword []string) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: q, Limit: core.SearchDefaultLimitForTest,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})
	(*core.SearchParametersBuiltinForTest(&parameters)) = builtin
	read, err := testserver.ReadBM25ForTest(ctx, tx, parameters, time.Minute)
	if err != nil {
		t.Fatalf("read %q (built-in %v): %v", q, builtin, err)
	}
	for i := range core.SearchBM25ReadIdsForTest(&read) {
		switch core.SearchBM25ReadListsForTest(&read)[i] {
		case core.SearchListTitleForTest:
			titled = append(titled, core.SearchBM25ReadKindsForTest(&read)[i]+"/"+core.SearchBM25ReadIdsForTest(&read)[i])
		case core.SearchListKeywordForTest:
			keyword = append(keyword, core.SearchBM25ReadKindsForTest(&read)[i]+"/"+core.SearchBM25ReadIdsForTest(&read)[i])
		}
	}
	return titled, keyword
}

// A word of a title written between slashes is a word of the title by itself: legion alone finds
// `Write "The Spec" for Dispatch/Legion/Envoy`, and repo finds `Fix owner/repo links`, though no
// text of either holds the word but in that one token, which is all the search vector holds. A
// query whose words no one title holds still finds nothing. The built-in read runs on every server;
// the BM25 read and a search through it run where the server ranks with BM25, and a search runs
// through the built-in read where it does not.
func TestAWordBetweenSlashesFindsItsTitleAlone(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	spec := apitest.CreateInteractionIssue(t, handler, "RSOLO", `Write "The Spec" for Dispatch/Legion/Envoy`,
		"One document that says what the three programs promise.").Key
	repo := apitest.CreateSearchIssue(t, handler, "RSOLO", "Fix owner/repo links", "The links break when the name changes.")
	apitest.CreateSearchIssue(t, handler, "RSOLO", "Weekly crew log", "Nothing of note.")
	apitest.DrainSearchItems(t, t.Context(), database)
	how, err := database.SearchRead(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("read how the database ranks: %v", err)
	}
	reads := []bool{true}
	if !how.Builtin {
		reads = append(reads, false)
	}
	for _, c := range []struct{ q, want string }{
		{"legion", spec},
		{"envoy", spec},
		{"legion envoy", spec},
		{"dispatch/legion", spec},
		{"repo", repo},
		{"legion repo", ""},
	} {
		var want []string
		if c.want != "" {
			want = []string{"issue/" + c.want}
		}
		for _, builtin := range reads {
			titled, keyword := slashTitleLists(t, database, c.q, builtin)
			if !slices.Equal(titled, want) {
				t.Errorf("q=%q, built-in %v: the title list holds %v; want %v", c.q, builtin, titled, want)
			}
			if c.want == "" && len(keyword) > 0 {
				t.Errorf("q=%q, built-in %v: the keyword list holds %v; want nothing, since no text holds a word of it", c.q, builtin, keyword)
			}
		}
		body := apitest.SearchResponse(t, handler, url.Values{"q": {c.q}, "kind": {"issue"}, "project": {"RSOLO"}, "keywords_only": {"true"}}.Encode())
		var found []string
		for _, result := range body.Results {
			found = append(found, "issue/"+result.ID)
		}
		if !slices.Equal(found, want) {
			t.Errorf("q=%q: a search answers %v; want %v", c.q, found, want)
		}
	}
}

// A title found by a word between slashes alone is held to who may read its project, as every
// match is: bob, a full member whom VAULT's private access list does not name, finds OPEN's title
// and not VAULT's, in the built-in read, in the BM25 read where the server ranks with BM25, and
// through a search; alice, VAULT's owner, finds both.
func TestAWordBetweenSlashesFindsNoTitleItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	open := apitest.CreateInteractionIssue(t, handler, "OPEN", "Ledger/quillon/notes", "Nothing of note.").Key
	hidden := apitest.CreateInteractionIssue(t, handler, "VAULT", "Charter/quillon/plans", "Nothing of note.").Key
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
	how, err := database.SearchRead(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("read how the database ranks: %v", err)
	}
	reads := []bool{true}
	if !how.Builtin {
		reads = append(reads, false)
	}
	const q = "quillon"
	for _, reader := range []struct {
		login string
		want  []string
	}{
		{"bob", []string{"issue/" + open}},
		{"alice", []string{"issue/" + hidden, "issue/" + open}},
	} {
		slices.Sort(reader.want)
		viewer, err := access.Resolve(t.Context(), database.Pool, model.BrowserActor(reader.login))
		if err != nil {
			t.Fatalf("resolve what %s may read: %v", reader.login, err)
		}
		for _, builtin := range reads {
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: q, Limit: core.SearchDefaultLimitForTest,
				Who: model.Actor{Kind: "user", ID: reader.login}, Viewer: viewer})
			(*core.SearchParametersBuiltinForTest(&parameters)) = builtin
			read, err := testserver.ReadBM25ForTest(t.Context(), tx, parameters, time.Minute)
			_ = tx.Rollback(t.Context())
			if err != nil {
				t.Fatalf("read %q as %s (built-in %v): %v", q, reader.login, builtin, err)
			}
			var titled []string
			for i := range core.SearchBM25ReadIdsForTest(&read) {
				if core.SearchBM25ReadListsForTest(&read)[i] == core.SearchListTitleForTest {
					titled = append(titled, core.SearchBM25ReadKindsForTest(&read)[i]+"/"+core.SearchBM25ReadIdsForTest(&read)[i])
				}
			}
			slices.Sort(titled)
			if !slices.Equal(titled, reader.want) {
				t.Errorf("%s, built-in %v: the title list holds %v; want %v", reader.login, builtin, titled, reader.want)
			}
		}
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/search?"+url.Values{"q": {q}, "keywords_only": {"true"}}.Encode(), nil, reader.login)
		if response.Code != http.StatusOK {
			t.Fatalf("search as %s: status=%d body=%s", reader.login, response.Code, response.Body.String())
		}
		var found []string
		for _, result := range apitest.DecodeBody[displaymodel.SearchResponse](t, response).Results {
			found = append(found, result.Kind+"/"+result.ID)
		}
		slices.Sort(found)
		if !slices.Equal(found, reader.want) {
			t.Errorf("%s: a search answers %v; want %v", reader.login, found, reader.want)
		}
	}
}

// A document found by a word of its name alone, written between slashes, is drawn as every found
// document is: where its plan task names an issue the reader may not open, its snippet is drawn
// again without that issue. The word is in no vector of the document, so its title list alone finds
// it. Before the producer's project is private, the snippet names the producer, which is the control
// that the snippet shows the task's dependencies at all; after, an outsider finds the document with
// nothing of the producer in the answer, and a reader of the private project still sees it.
//
//nolint:paralleltest // the document writer's staged schema setting is process-wide.
func TestADocumentFoundByItsNameAloneConcealsANowPrivatePlanBinding(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Settle: time.Hour})
	producer := rig.Issue(t, apitest.PrivateTestProject, "Producer for the name search", nil)
	public := rig.Issue(t, apitest.BrokerTestProject, "Public producer for the name search", nil)
	consumer := rig.Issue(t, apitest.BrokerTestProject, "Consumer whose plan is found by its name", nil)
	testserver.CreateIssueDocument(t, rig.Handler, producer, "plan.md",
		":::plan_task{#private-material role=\"implementer\"}\nPrepare the first input.\n:::\n")
	testserver.CreateIssueDocument(t, rig.Handler, public, "plan.md",
		":::plan_task{#public-material role=\"implementer\"}\nPrepare the second input.\n:::\n")
	privateRef := "dispatch://" + producer + "/artifact/plan-md#b-private-material"
	publicRef := "dispatch://" + public + "/artifact/plan-md#b-public-material"
	const body = "Assemble both inputs for delivery."
	plan := testserver.CreateIssueDocument(t, rig.Handler, consumer, "zephyr/quokka.md",
		fmt.Sprintf(":::plan_task{#make role=\"implementer\" needs=\"%s %s\"}\n%s\n:::\n", privateRef, publicRef, body))
	testserver.SettleServed(t, rig.Served)
	apitest.RequireIndexedAt(t, rig.Database, plan.ID, 1)

	const q = "quokka"
	ctx := t.Context()
	apitest.DrainSearchItems(t, ctx, rig.Database)
	var named, inVector bool
	if err := rig.Database.Pool.QueryRow(ctx, `select name @@ plainto_tsquery('english', $2), search @@ plainto_tsquery('english', $2)
		from search_items where kind = 'document' and id = $1`, plan.ID, q).Scan(&named, &inVector); err != nil {
		t.Fatalf("read the plan's search item: %v", err)
	}
	if !named || inVector {
		t.Fatalf("control: the plan's name holds %s: %v, and its vector: %v; want the name alone", q, named, inVector)
	}

	check := func(t *testing.T, token string, seesPrivate bool) {
		t.Helper()
		request := rig.Caller.Presenting(t, http.MethodGet, "/api/v1/search/results?"+url.Values{
			"q": {q}, "kind": {"document"}, "keywords_only": {"true"},
		}.Encode(), token, nil)
		request.Header.Set("Dispatch-Trees", "1")
		response := rig.Serve(request)
		apitest.RequireTaken(t, "search for the plan by its name", response, http.StatusOK)
		answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		if len(answer.Results) != 1 || answer.Results[0].Kind != "document" || answer.Results[0].ID != plan.ID {
			t.Fatalf("the search did not find the one plan %s by its name: %s", plan.ID, response.Body)
		}
		hit := answer.Results[0]
		for part, text := range map[string]string{"snippet": hit.Snippet, "snippet tree": string(hit.SnippetTree)} {
			if !strings.Contains(text, publicRef) {
				t.Errorf("the %s lost the visible dependency %q: %s", part, publicRef, text)
			}
			if seesPrivate && !strings.Contains(text, privateRef) {
				t.Errorf("the %s lost the authorized pointer %q: %s", part, privateRef, text)
			}
		}
		if !seesPrivate && (strings.Contains(response.Body.String(), producer) || strings.Contains(response.Body.String(), "private-material")) {
			t.Errorf("the answer discloses the now-private producer pointer %q: %s", privateRef, response.Body)
		}
	}
	t.Run("before-privacy-change", func(t *testing.T) { check(t, apitest.ScopedToken, true) })
	rig.MakePrivate(t)
	testserver.SettleServed(t, rig.Served)
	apitest.RequireTaken(t, "outsider can no longer read the producer",
		rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v1/issues/"+producer, nil), http.StatusNotFound)
	t.Run("authorized-after-privacy-change", func(t *testing.T) { check(t, apitest.NamingToken, true) })
	t.Run("outsider-after-privacy-change", func(t *testing.T) { check(t, apitest.ScopedToken, false) })
}
