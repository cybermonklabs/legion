package api

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/testwait"
)

// snapshotSearchWord is the word the title of every issue these tests search for holds, and
// snapshotSearchSecret the word only the taken project's issue holds beside it, which none of their
// requests sends: an answer names it only where it answers that issue.
const (
	snapshotSearchWord   = "Snapshotwort"
	snapshotSearchSecret = "Quillfeather"
)

// newSnapshotSearchRig is the private project rig on a server whose pool hook traces, with the
// snapshot reader recorded, and with two issues alice files while both projects are public: seen,
// of brokerTestProject, which the reader keeps, and taken, of privateTestProject, which hook.act
// takes from the reader. Both titles hold snapshotSearchWord, and a search reads every write
// committed before it (drainSearchItemsBeforeSearch), so both are indexed before any request the
// test makes. meaning gives the server an embedder, so a search runs its meaning statement and a
// related check its meaning stage beside its keyword stage. It waits for every read the creates
// left running (awaitQuietDatabase), so none of them is the read of what a caller sees that hook
// acts on once it is armed.
func newSnapshotSearchRig(t *testing.T, hook *afterTheViewerRead, meaning bool) (rig *privateProjectRig, seen, taken string) {
	t.Helper()
	options := testServerOptions{tracer: hook}
	if meaning {
		options.embedder = &fakeEmbedder{}
	}
	rig = newPrivateProjectRig(t, options)
	seedSnapshotReader(t, rig.database)
	seen = rig.issue(t, brokerTestProject, snapshotSearchWord+" orrery the reader keeps", nil)
	taken = rig.issue(t, privateTestProject, snapshotSearchWord+" orrery "+snapshotSearchSecret, nil)
	hook.act = func() { takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject) }
	awaitQuietDatabase(t, rig.database, false)
	return rig, seen, taken
}

// A search holds the rows it reads to the grants of the transaction it reads them in
// (snapshotViewerOf in runKeywordSearch and runMeaningSearch): the reader loses PRIV between the
// sight gate's read of what it sees and the search's transaction, and PRIV's issue, filed and
// indexed while PRIV was public, is not in the answer, while BRK's, which the reader still sees,
// is, so the search ran its statements. The owner's same search answers PRIV's issue, the control
// that it is a row the search would show, and reads what its caller sees twice: the gate's read
// and its transaction's. Each version's search runs by keywords on a server with no embedder and by
// meaning on one with an embedder, so both transactions beginSearchScan opens for a search are read.
func TestASearchHoldsItsRowsToTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	query := "?" + url.Values{"q": {snapshotSearchWord}}.Encode()
	for _, search := range []struct {
		name    string
		path    string
		meaning bool
	}{
		{"v1 search by keywords", "/api/v1/search", false},
		{"v1 search results by meaning", "/api/v1/search/results", true},
		{"v2 search results by keywords", "/api/v2/search-results", false},
		{"v2 search results by meaning", "/api/v2/search-results", true},
	} {
		t.Run(search.name, func(t *testing.T) {
			t.Parallel()
			hook := &afterTheViewerRead{}
			rig, seen, taken := newSnapshotSearchRig(t, hook, search.meaning)
			path := search.path + query
			hook.armed.Store(true)
			response := rig.serve(withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), snapshotReader))
			if !hook.ran.Load() {
				t.Fatalf("%s as %s read nothing of what its caller sees, so nothing was taken from it: %d %s",
					path, snapshotReader, response.Code, response.Body.String())
			}
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), seen) {
				t.Fatalf("%s as %s: %d %s, want 200 with %s, the issue of %s the reader still sees",
					path, snapshotReader, response.Code, response.Body.String(), seen, brokerTestProject)
			}
			for _, secret := range []string{taken, snapshotSearchSecret, privateTestProject} {
				if strings.Contains(response.Body.String(), secret) {
					t.Errorf("%s as %s, who lost %s before the search's transaction, names %q: %s",
						path, snapshotReader, privateTestProject, secret, response.Body.String())
				}
			}
			owner := rig.asPerson(t, http.MethodGet, path, nil)
			if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), taken) {
				t.Fatalf("control: %s as %s, who reads %s: %d %s, want %s in the answer",
					path, brokerTestPerson, privateTestProject, owner.Code, owner.Body.String(), taken)
			}
			awaitQuietDatabase(t, rig.database, false)
			requireTwoViewerReads(t, rig.served, hook, path+" as "+brokerTestPerson, func() int {
				return rig.asPerson(t, http.MethodGet, path, nil).Code
			})
		})
	}
}

// A related check holds the rows it offers to the grants of the transaction each of its stages
// reads them in (snapshotViewerOf in relatedKeywordSearch and relatedMeaningSearch): the reader
// loses PRIV between the sight gate's read of what it sees and the check's transactions, and the
// check of PRIV, which the gate and the route admitted on that earlier read, is made and offers
// nothing of PRIV, not the issue filed there while it was public. The owner's same check offers
// that issue, the control that it is one the check would offer. The /api/v1 check runs by keywords
// on a server with no embedder, where its keyword stage alone answers, and reads what its caller
// sees twice, the gate's read and that stage's transaction's; the /api/v2 check runs on a server
// with an embedder, where its meaning stage, in a transaction beginSearchScan opens, answers
// beside its keyword stage, and both are held. The keyword stage picks the text's words under its
// own read too (pickRelatedTerms), so PRIV's issue lends the reader's check no word, where the
// owner's check searches for the words that issue holds.
func TestARelatedCheckHoldsItsRowsToTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	const title, text = snapshotSearchWord + " orrery", snapshotSearchWord + " orrery drift"
	related := "/projects/" + privateTestProject
	for _, check := range []struct {
		name    string
		method  string
		path    string
		body    any
		meaning bool
	}{
		{"v1 related by keywords", http.MethodGet,
			"/api/v1" + related + "/related?" + url.Values{"title": {title}, "text": {text}}.Encode(), nil, false},
		{"v2 related searches by meaning", http.MethodPost,
			"/api/v2" + related + "/related-searches", map[string]any{"title": title, "text": text}, true},
	} {
		t.Run(check.name, func(t *testing.T) {
			t.Parallel()
			hook := &afterTheViewerRead{}
			rig, _, taken := newSnapshotSearchRig(t, hook, check.meaning)
			hook.armed.Store(true)
			response := rig.serve(withPerson(brokerRequest(t, check.method, check.path, check.body, "", ""), snapshotReader))
			if !hook.ran.Load() {
				t.Fatalf("%s as %s read nothing of what its caller sees, so nothing was taken from it: %d %s",
					check.path, snapshotReader, response.Code, response.Body.String())
			}
			if response.Code != http.StatusOK {
				t.Fatalf("%s as %s: %d %s, want 200", check.path, snapshotReader, response.Code, response.Body.String())
			}
			// A check that was not made offers nothing either, so the reader's check must be one
			// that ran its statements and found nothing.
			made := decodeBody[displaymodel.Suggestions](t, response)
			if made.Outcome != relatedNone {
				t.Errorf("%s as %s answered outcome %q, want %q, a check made that offers nothing: %s",
					check.path, snapshotReader, made.Outcome, relatedNone, response.Body.String())
			}
			if made.SearchQuery != "" {
				t.Errorf("%s as %s searched for %q, want no word: the words are counted over the rows of %s, which the reader lost before the check's transactions",
					check.path, snapshotReader, made.SearchQuery, privateTestProject)
			}
			for _, secret := range []string{taken, snapshotSearchSecret} {
				if strings.Contains(response.Body.String(), secret) {
					t.Errorf("%s as %s, who lost %s before the check's transactions, names %q: %s",
						check.path, snapshotReader, privateTestProject, secret, response.Body.String())
				}
			}
			owner := rig.asPerson(t, check.method, check.path, check.body)
			if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), taken) {
				t.Fatalf("control: %s as %s, who reads %s: %d %s, want %s offered",
					check.path, brokerTestPerson, privateTestProject, owner.Code, owner.Body.String(), taken)
			}
			if picked := decodeBody[displaymodel.Suggestions](t, owner).SearchQuery; !strings.Contains(picked, snapshotSearchWord) {
				t.Fatalf("control: %s as %s searched for %q, want %s, a word the issue of %s lends the pick",
					check.path, brokerTestPerson, picked, snapshotSearchWord, privateTestProject)
			}
			if check.meaning {
				return
			}
			awaitQuietDatabase(t, rig.database, false)
			requireTwoViewerReads(t, rig.served, hook, check.path+" as "+brokerTestPerson, func() int {
				return rig.asPerson(t, check.method, check.path, check.body).Code
			})
		})
	}
}

// betweenTheStagesReads is a tracer that runs act once, once armed, between the two reads of what
// its caller sees that a related check holds its offers to: its keyword stage's
// (relatedKeywordSearch) and its meaning stage's (relatedMeaningSearch), which waits for the
// keyword stage's match (relatedKeywordMatchesQuery). With leg unset, act runs as that match
// answers. With leg set, act runs as the cross-project leg (relatedOtherProjects) starts its
// statement, its own read of the caller's grants done, and the match waits for act. act runs on
// the goroutine of the statement it rides, so it may write through the server but not end the
// test; acted closes once it has run.
type betweenTheStagesReads struct {
	leg   bool
	act   func()
	armed atomic.Bool
	acted chan struct{}
}

// relatedMatchKey marks, on a statement's context, the related check's match, whose end act rides.
type relatedMatchKey struct{}

func (h *betweenTheStagesReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !h.armed.Load() {
		return ctx
	}
	switch data.SQL {
	case relatedKeywordMatchesQuery:
		if !h.leg {
			return context.WithValue(ctx, relatedMatchKey{}, true)
		}
		// A leg that never reads leaves act unrun, which the test reads from acted.
		_, _ = testwait.ReceiveInHelper("betweenTheStagesReads", "the cross-project leg to read its grants", h.acted)
	case relatedOtherProjectsSQL, relatedOtherProjectsBeforeFillSQL:
		if h.leg {
			h.run()
		}
	}
	return ctx
}

func (h *betweenTheStagesReads) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if match, _ := ctx.Value(relatedMatchKey{}).(bool); match {
		h.run()
	}
}

func (h *betweenTheStagesReads) run() {
	if h.armed.CompareAndSwap(true, false) {
		h.act()
		close(h.acted)
	}
}

// requireActed fails t unless hook ran act and act took PRIV from the snapshot reader.
func (h *betweenTheStagesReads) requireActed(t *testing.T, what string, taken *error) {
	t.Helper()
	select {
	case <-h.acted:
	default:
		t.Fatalf("%s: nothing was taken from %s between the check's two reads of its grants", what, snapshotReader)
	}
	if *taken != nil {
		t.Fatalf("%s: take %s from %s: %v", what, privateTestProject, snapshotReader, *taken)
	}
}

// A related check whose meaning stage answers holds what it offers to the grants that stage reads
// in its own transaction (relatedMeaningSearch), though the stage ranks the rows the keyword
// stage matched under the keyword stage's grants, and offers the answered questions the
// cross-project leg read under grants of its own: the reader loses PRIV between the keyword
// stage's read of what it sees and the meaning stage's (betweenTheStagesReads), and the check,
// searched by meaning and keywords, names nothing of PRIV. Each case runs on a held clock
// (clocktest.Held), so no bound of the check ends and the meaning stage's answer is the check's.
// The owner's same check offers what the reader's left out, the control that it is one the check
// would offer.
//
// In the first case PRIV is the check's own project, and the reader loses it once the keyword
// stage's match has found PRIV's issue: the meaning stage keeps none of the match. In the second
// the check is of BRK, which the reader keeps, PRIV is a project only the cross-project leg
// reaches, and the reader loses it once the leg has read its grants: the check offers none of the
// answered questions the leg read of PRIV.
func TestARelatedChecksMeaningStageHoldsWhatItOffersToItsOwnGrants(t *testing.T) {
	t.Parallel()
	t.Run("the check's own project", func(t *testing.T) {
		t.Parallel()
		hook := &betweenTheStagesReads{acted: make(chan struct{})}
		rig := newPrivateProjectRig(t, testServerOptions{tracer: hook, embedder: &fakeEmbedder{}, clock: clocktest.Held()})
		seedSnapshotReader(t, rig.database)
		taken := rig.issue(t, privateTestProject, snapshotSearchWord+" orrery "+snapshotSearchSecret, nil)
		var takeErr error
		hook.act = func() { takeErr = takeProject(rig.database, rig.deps.Events, privateTestProject) }
		awaitQuietDatabase(t, rig.database, false)
		path := "/api/v2/projects/" + privateTestProject + "/related-searches"
		body := map[string]any{"title": snapshotSearchWord + " orrery", "text": snapshotSearchWord + " orrery drift"}

		hook.armed.Store(true)
		response := rig.serve(withPerson(brokerRequest(t, http.MethodPost, path, body, "", ""), snapshotReader))
		hook.requireActed(t, path+" as "+snapshotReader, &takeErr)
		if response.Code != http.StatusOK {
			t.Fatalf("%s as %s: %d %s, want 200", path, snapshotReader, response.Code, response.Body.String())
		}
		if made := decodeBody[displaymodel.Suggestions](t, response); made.Search != relatedMeaningAndKeywords || made.Outcome != relatedNone {
			t.Errorf("%s as %s answered search %q, outcome %q, want %q and %q, the meaning stage's answer offering nothing: %s",
				path, snapshotReader, made.Search, made.Outcome, relatedMeaningAndKeywords, relatedNone, response.Body.String())
		}
		for _, secret := range []string{taken, snapshotSearchSecret} {
			if strings.Contains(response.Body.String(), secret) {
				t.Errorf("%s as %s, who lost %s after the keyword stage's match, names %q: %s",
					path, snapshotReader, privateTestProject, secret, response.Body.String())
			}
		}

		owner := rig.asPerson(t, http.MethodPost, path, body)
		if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), taken) {
			t.Fatalf("control: %s as %s, who reads %s: %d %s, want %s offered",
				path, brokerTestPerson, privateTestProject, owner.Code, owner.Body.String(), taken)
		}
	})
	t.Run("a project only the cross-project leg reaches", func(t *testing.T) {
		t.Parallel()
		embedder := newCrossProjectEmbedder()
		for _, text := range crossProjectQueryTexts() {
			embedder.vectors[text] = queryVector()
		}
		hook := &betweenTheStagesReads{leg: true, acted: make(chan struct{})}
		rig := newPrivateProjectRig(t, testServerOptions{tracer: hook, embedder: embedder, clock: clocktest.Held()})
		seedSnapshotReader(t, rig.database)
		// BRK's issue holds a word of the question, so the keyword stage matches it, and the
		// meaning stage waits for that match.
		rig.issue(t, brokerTestProject, "Backlog shedding drill", nil)
		owner := createSearchIssue(t, rig.handler, privateTestProject, "Backlog runbook", "What to do when the backlog grows.")
		offered := seedAnsweredQuestion(t, rig.handler, rig.database, embedder, owner,
			"When the backlog grows, which store do we empty first?",
			"Empty the page store first; the index store costs more to rebuild.", 0.9, 2)
		processAllPending(t, rig.database, embedder)
		var takeErr error
		hook.act = func() { takeErr = takeProject(rig.database, rig.deps.Events, privateTestProject) }
		awaitQuietDatabase(t, rig.database, false)
		path := "/api/v1/projects/" + brokerTestProject + "/related"
		body := map[string]any{"title": crossProjectQuestion}

		hook.armed.Store(true)
		response := rig.serve(withPerson(brokerRequest(t, http.MethodPost, path, body, "", ""), snapshotReader))
		hook.requireActed(t, path+" as "+snapshotReader, &takeErr)
		got := crossRouteSuggestions(t, path+" as "+snapshotReader, response)
		if got.Search != relatedMeaningAndKeywords {
			t.Fatalf("%s as %s answered search %q, want %q: only the meaning stage's answer offers other projects' questions",
				path, snapshotReader, got.Search, relatedMeaningAndKeywords)
		}
		if len(got.OtherProjects) != 0 {
			t.Errorf("%s as %s, who lost %s after the cross-project leg read its grants, was offered %+v, want nothing",
				path, snapshotReader, privateTestProject, got.OtherProjects)
		}
		for _, secret := range []string{offered, owner} {
			if strings.Contains(response.Body.String(), secret) {
				t.Errorf("%s as %s, who lost %s after the cross-project leg read its grants, names %q: %s",
					path, snapshotReader, privateTestProject, secret, response.Body.String())
			}
		}

		control := crossRouteSuggestions(t, "control: "+path+" as "+brokerTestPerson, rig.asPerson(t, http.MethodPost, path, body))
		if ids := crossProjectItemIDs(control.OtherProjects); len(ids) != 1 || ids[0] != offered {
			t.Fatalf("control: %s as %s, who reads %s, was offered %v, want the answered question %s",
				path, brokerTestPerson, privateTestProject, ids, offered)
		}
	})
}
