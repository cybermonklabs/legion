package api

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// impactO5bHiddenRowsSettings are the values of DISPATCH_O5B_CHANGES TestImpactO5bHiddenRows runs
// the carried tests under: no change ("none", the variable unset), each change alone, and all four.
var impactO5bHiddenRowsSettings = []string{"none", "count", "author", "batch", "filter", "all"}

// impactO5bHiddenRowsSetting is one setting of TestImpactO5bHiddenRows: what NewDeps reads from
// its value of DISPATCH_O5B_CHANGES (o5bSettingsFrom), which every server of the setting runs.
type impactO5bHiddenRowsSetting struct {
	o5b o5bSettings
	// O5c reuses the same two carried tests, changing only the server's scorer setting.
	o5c o5cChanges
}

// impactO5bHiddenRowsSettingOf reads name as NewDeps reads DISPATCH_O5B_CHANGES set to name, and
// DISPATCH_O5B_REFERENCE_BOUND unset; "none" is the variable unset. The process's environment is
// not set (t.Setenv), so the settings run in parallel.
func impactO5bHiddenRowsSettingOf(t *testing.T, name string) impactO5bHiddenRowsSetting {
	t.Helper()
	settings, err := o5bSettingsFrom(func(variable string) (string, bool) {
		if variable == o5bChangesVariable && name != "none" {
			return name, true
		}
		return "", false
	})
	if err != nil {
		t.Fatalf("%s=%s: %v", o5bChangesVariable, name, err)
	}
	return impactO5bHiddenRowsSetting{o5b: settings}
}

// newRegisteredTestServer is the package's newRegisteredTestServer with the server in O5's mode
// (testServerOptions.impactSearch) and holding the setting's O5b settings from before its first
// request: register copies Deps.o5b, which NewDeps reads from the environment, into server.o5b,
// and this sets server.o5b to what NewDeps reads from the setting's value. The server's searches
// of the present fail until its test builds the postings (impactO5bBuild).
func (s impactO5bHiddenRowsSetting) newRegisteredTestServer(t *testing.T, options testServerOptions) (http.Handler, *store.Store, Deps, *server) {
	t.Helper()
	options.impactSearch = true
	handler, database, deps, served := newRegisteredTestServer(t, options)
	served.o5b = s.o5b
	served.o5c = s.o5c
	return handler, database, deps, served
}

// newTestServer is the package's newTestServer through the setting's newRegisteredTestServer.
func (s impactO5bHiddenRowsSetting) newTestServer(t *testing.T, options testServerOptions) (http.Handler, *store.Store, Deps) {
	t.Helper()
	handler, database, deps, _ := s.newRegisteredTestServer(t, options)
	return handler, database, deps
}

// TestImpactO5bHiddenRows runs the keyword steps of cb-hidden-rows on O5b, as
// dispatch://INFRA-7302/comment/51b97e39-df24-4a0d-b7e8-396c4ac04177 names them: the search steps
// of TestRowsAReaderMayNotReadChangeNoneOfItsResults and the whole of
// TestAOneWordCommentMadeAuthorOnlyChangesNoneOfTheReadersResults, each as commit c7bab3230fcd
// holds it (search_hidden_rows_test.go and search_one_word_revocation_test.go, which this tree
// holds unchanged), under each setting of impactO5bHiddenRowsSettings.
//
// Each server of a setting runs O5 with the setting's changes (impactO5bHiddenRowsSetting), and
// builds O5's postings and then O5b's objects (impactO5bBuild) once the fixture's first rows are
// indexed; from then on O5b's upkeep trigger keeps the postings after each write of search_items.
// The steps, their order and their assertions are the head's; only the server each fixture opens
// and the build after its first rows differ.
//
// Left out, as the comment says, since none of them reads O5's ranking: the related-item check
// (its three requests of hiddenStepsRequests, the keyed create and its replay (D6), and its
// author-only control (D5)), the near-copy gate (its reads before and during the steps, and its
// control) and search at a past time (as_of).
func TestImpactO5bHiddenRows(t *testing.T) {
	t.Parallel()
	for _, name := range impactO5bHiddenRowsSettings {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			setting := impactO5bHiddenRowsSettingOf(t, name)
			t.Logf("%s=%s: every server runs O5 with O5b changes %s", o5bChangesVariable, name, setting.o5b.changes)
			t.Run("TestRowsAReaderMayNotReadChangeNoneOfItsResults", func(t *testing.T) {
				t.Parallel()
				impactO5bRowsAReaderMayNotReadChangeNoneOfItsResults(t, setting)
			})
			t.Run("TestAOneWordCommentMadeAuthorOnlyChangesNoneOfTheReadersResults", func(t *testing.T) {
				t.Parallel()
				for _, word := range []string{"aurora", "tidewater"} {
					t.Run("the third comment holds "+word+" alone", func(t *testing.T) {
						t.Parallel()
						impactO5bOneWordRevocation(t, setting, word)
					})
				}
			})
		})
	}
}

// impactO5bRowsAReaderMayNotReadChangeNoneOfItsResults is the body of
// TestRowsAReaderMayNotReadChangeNoneOfItsResults on the setting's servers, each built after its
// fixture's first rows, with runHiddenRowSteps' search steps (impactO5bHiddenRowSteps).
func impactO5bRowsAReaderMayNotReadChangeNoneOfItsResults(t *testing.T, setting impactO5bHiddenRowsSetting) {
	readableVectors := func(hiddenMarker string) hiddenRowsEmbedder {
		return hiddenRowsEmbedder{
			hiddenMarker: hiddenMarker,
			readable: []struct {
				marker string
				cosine float64
				axis   int
			}{
				{"calibration", 0.80, 3},
				{"vernier", 0.70, 4},
				{"handbook", 0.60, 5},
			},
		}
	}

	t.Run("author-private rows of each kind", func(t *testing.T) {
		t.Parallel()
		embedder := readableVectors("concealed")
		handler, database, deps := setting.newTestServer(t, testServerOptions{embedder: embedder})
		host := createInteractionIssue(t, handler, "HIDN", "Astrolabe calibration ledger", "")
		searchComment(t, handler, host.Key, "bob", "The astrolabe vernier reads true.")
		createProjectDocument(t, handler, "HIDN", "Astrolabe handbook", "# Handbook\n\nKeep the astrolabe dry.\n")
		// Neutral host issue holding no query word so posting, editing and deleting hidden posts
		// on it does not move a readable hit's own issue updated_at.
		hiddenHost := createIssueInExistingProject(t, handler, "HIDN", "Neutral thread", "")
		settleHiddenRowsRig(t, database, deps, embedder)
		impactO5bBuild(t, database)

		query := url.Values{"q": {"astrolabe"}}
		before := captureBothTiers(t, handler, "bob", query)
		if before.full.total == 0 || before.keystroke.total == 0 {
			t.Fatalf("baseline found no rows: full=%+v keystroke=%+v", before.full, before.keystroke)
		}

		// Add one author-private row of each of the five searchable kinds inside HIDN, authored by
		// alice and reserved for her. Each holds "astrolabe" repeatedly and the concealed marker so
		// it would outrank every readable row on both legs if leaked.
		hidden := seedFiveKinds(t, handler, database, "HIDN", hiddenHost.Key,
			"Concealed astrolabe astrolabe astrolabe private entry", true)
		settleHiddenRowsRig(t, database, deps, embedder)

		// Confirm alice herself sees all five hidden items on both tiers, so a passing check for
		// bob is not an empty fixture.
		aliceTiers := captureBothTiers(t, handler, "alice", query)
		for _, want := range []struct{ kind, id string }{
			{"issue", hidden.issueKey},
			{"document", hidden.documentID},
			{"comment", hidden.commentID},
			{"ask", hidden.askID},
			{"message", hidden.messageID},
		} {
			for tierName, snap := range map[string]hiddenTierSnapshot{"full": aliceTiers.full, "keystroke": aliceTiers.keystroke} {
				found := slices.ContainsFunc(snap.hits, func(h hiddenSearchHit) bool {
					return h.kind == want.kind && h.id == want.id
				})
				if !found {
					t.Fatalf("alice's %s search did not find her own reserved %s %s: hits=%+v", tierName, want.kind, want.id, snap.hits)
				}
			}
		}

		afterAdd := captureBothTiers(t, handler, "bob", query)
		requireSameBothTiers(t, "after adding author-private rows of all five kinds", before, afterAdd)

		// Change one hidden row and delete another, then drain the worker queue and re-embed.
		editCommentAndDeleteMessage(t, handler, hidden.commentID, hidden.messageID,
			"Concealed astrolabe astrolabe revised private comment")
		settleHiddenRowsRig(t, database, deps, embedder)

		afterMutate := captureBothTiers(t, handler, "bob", query)
		requireSameBothTiers(t, "after editing and deleting author-private rows", before, afterMutate)
	})

	t.Run("another project for a one-project search", func(t *testing.T) {
		t.Parallel()
		embedder := readableVectors("otherproj")
		handler, database, deps := setting.newTestServer(t, testServerOptions{embedder: embedder})
		host := createInteractionIssue(t, handler, "HIDN", "Astrolabe calibration ledger", "")
		searchComment(t, handler, host.Key, "bob", "The astrolabe vernier reads true.")
		settleHiddenRowsRig(t, database, deps, embedder)
		impactO5bBuild(t, database)

		query := url.Values{"q": {"astrolabe"}, "project": {"HIDN"}}
		before := captureBothTiers(t, handler, "bob", query)
		if before.full.total == 0 || before.keystroke.total == 0 {
			t.Fatalf("baseline found no rows: full=%+v keystroke=%+v", before.full, before.keystroke)
		}

		otherHost := createInteractionIssue(t, handler, "OTHR", "Otherproj astrolabe astrolabe issue", "")
		other := seedFiveKinds(t, handler, database, "OTHR", otherHost.Key,
			"Otherproj astrolabe astrolabe astrolabe entry", false)
		settleHiddenRowsRig(t, database, deps, embedder)

		afterAdd := captureBothTiers(t, handler, "bob", query)
		requireSameBothTiers(t, "after adding rows in another project", before, afterAdd)

		editCommentAndDeleteMessage(t, handler, other.commentID, other.messageID,
			"Otherproj astrolabe astrolabe revised comment")
		settleHiddenRowsRig(t, database, deps, embedder)

		afterMutate := captureBothTiers(t, handler, "bob", query)
		requireSameBothTiers(t, "after editing and deleting rows in another project", before, afterMutate)
	})

	t.Run("private project the reader is not in", func(t *testing.T) {
		t.Parallel()
		embedder := readableVectors("privproj")
		handler, database, deps := setting.newTestServer(t, testServerOptions{embedder: embedder})
		host := createInteractionIssue(t, handler, "HIDN", "Astrolabe calibration ledger", "")
		searchComment(t, handler, host.Key, "bob", "The astrolabe vernier reads true.")
		settleHiddenRowsRig(t, database, deps, embedder)
		impactO5bBuild(t, database)

		// A private project owned by alice that bob is not in. Its issue is one more private row of
		// the fixture; it decides nothing about whether the row runs.
		privHost := createInteractionIssue(t, handler, "PRIV", "Privprobe isolated issue", "")
		if _, err := database.Pool.Exec(t.Context(),
			`update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`); err != nil {
			t.Fatalf("mark PRIV private: %v", err)
		}
		settleHiddenRowsRig(t, database, deps, embedder)

		// Whether the row runs is read from the head, never from search's answer: a head that
		// carries cybermonklabs/legion#6138 turns on row-level security for public.issues (its
		// migration 20261128165630_row_security_issue_rows), and a head that carries this issue's
		// binding of the viewer's projects binds a clause of package access on each search
		// statement (hiddenRowsProjectAccessRule). A probe of search's answer would skip the row
		// exactly where a keyword list leaks private rows, which is where it must fail.
		rule, ruled := hiddenRowsProjectAccessRule(t, database)
		if !ruled {
			t.Logf("the private-project row did not run: project access rule: %s (cybermonklabs/legion#6138, dispatch://INFRA-6168)", rule)
			return
		}
		t.Logf("project access rule: %s", rule)

		query := url.Values{"q": {"astrolabe"}}
		before := captureBothTiers(t, handler, "bob", query)
		if before.full.total == 0 || before.keystroke.total == 0 {
			t.Fatalf("baseline found no rows: full=%+v keystroke=%+v", before.full, before.keystroke)
		}

		priv := seedFiveKinds(t, handler, database, "PRIV", privHost.Key,
			"Privproj astrolabe astrolabe astrolabe entry", false)
		settleHiddenRowsRig(t, database, deps, embedder)

		afterAdd := captureBothTiers(t, handler, "bob", query)
		requireSameBothTiers(t, "after adding rows in a private project bob is not in", before, afterAdd)

		editCommentAndDeleteMessage(t, handler, priv.commentID, priv.messageID,
			"Privproj astrolabe astrolabe revised comment")
		settleHiddenRowsRig(t, database, deps, embedder)

		afterMutate := captureBothTiers(t, handler, "bob", query)
		requireSameBothTiers(t, "after editing and deleting rows in a private project bob is not in", before, afterMutate)
	})

	// Broadening fixture shared by the real check and the search_term_stats negative control:
	// an 8-word keystroke query (> searchBroadenWords) whose AND matches nothing. Readable rows
	// give every word in positions 1..7 count 1, so ties go to query order and broadening chooses
	// positions 1..5 (chronometer, alidade, quadrant, astrolabe, sextant), returning only the ask
	// (total 1). Adding hidden rows holding "chronometer" — one of each of the five kinds — would
	// push "chronometer" past count 1 if even a single hidden row were counted, causing broadening
	// to pick "mooring" instead and pull in the readable comment (total 2).
	const broadenQuery = "chronometer alidade quadrant astrolabe sextant mooring harbour zzzabsent"

	runBroadeningScenario := func(t *testing.T, opts testServerOptions, refreshStats bool) (before, afterAdd, afterMutate hiddenTierSnapshot) {
		t.Helper()
		handler, database, _ := setting.newTestServer(t, opts)
		host := createInteractionIssue(t, handler, "BRDN", "Instrument notes", "")
		ask := createSearchAsk(t, handler, host.Key, "Chronometer alidade quadrant astrolabe sextant?")
		searchComment(t, handler, host.Key, "bob", "The mooring at the harbour is clear.")
		hiddenHost := createIssueInExistingProject(t, handler, "BRDN", "Neutral thread", "")
		drainSearchItems(t, database)
		if refreshStats {
			RefreshEverySearchTermStats(t.Context(), database.Pool)
		}
		impactO5bBuild(t, database)

		query := url.Values{"q": {broadenQuery}, "keywords_only": {"true"}}
		beforeResp := runSearchForLogin(t, handler, "bob", query)
		before = snapshotFromResponse(t, "broadening baseline", beforeResp)
		if !before.broadened || before.total != 1 || len(before.hits) != 1 || before.hits[0].kind != "ask" || before.hits[0].id != ask {
			t.Fatalf("broadening baseline = %+v, want only ask %s (broadened)", before, ask)
		}

		hidden := seedFiveKinds(t, handler, database, "BRDN", hiddenHost.Key,
			"Chronometer private calibration note", true)
		drainSearchItems(t, database)
		if refreshStats {
			RefreshEverySearchTermStats(t.Context(), database.Pool)
		}

		afterAdd = snapshotFromResponse(t, "broadening after adding hidden rows",
			runSearchForLogin(t, handler, "bob", query))

		editCommentAndDeleteMessage(t, handler, hidden.commentID, hidden.messageID,
			"Chronometer revised private calibration note")
		drainSearchItems(t, database)
		if refreshStats {
			RefreshEverySearchTermStats(t.Context(), database.Pool)
		}

		afterMutate = snapshotFromResponse(t, "broadening after editing and deleting hidden rows",
			runSearchForLogin(t, handler, "bob", query))
		return before, afterAdd, afterMutate
	}

	t.Run("broadening ignores hidden rows", func(t *testing.T) {
		t.Parallel()
		before, afterAdd, afterMutate := runBroadeningScenario(t, testServerOptions{}, false)
		requireSameSnapshot(t, "broadening after adding author-private rows of all five kinds", before, afterAdd)
		requireSameSnapshot(t, "broadening after editing and deleting author-private rows", before, afterMutate)

		// Also check another project does not affect a one-project broadened search.
		handler, database, _ := setting.newTestServer(t, testServerOptions{})
		host := createInteractionIssue(t, handler, "BRDN", "Instrument notes", "")
		ask := createSearchAsk(t, handler, host.Key, "Chronometer alidade quadrant astrolabe sextant?")
		searchComment(t, handler, host.Key, "bob", "The mooring at the harbour is clear.")
		drainSearchItems(t, database)
		impactO5bBuild(t, database)

		scopedQuery := url.Values{"q": {broadenQuery}, "project": {"BRDN"}, "keywords_only": {"true"}}
		scopedBefore := snapshotFromResponse(t, "one-project broadening baseline",
			runSearchForLogin(t, handler, "bob", scopedQuery))
		if !scopedBefore.broadened || scopedBefore.total != 1 || scopedBefore.hits[0].id != ask {
			t.Fatalf("one-project broadening baseline = %+v, want only ask %s (broadened)", scopedBefore, ask)
		}

		otherHost := createInteractionIssue(t, handler, "OTHR", "Chronometer other project issue", "")
		other := seedFiveKinds(t, handler, database, "OTHR", otherHost.Key, "Chronometer other project note", false)
		drainSearchItems(t, database)

		scopedAfterAdd := snapshotFromResponse(t, "one-project broadening after other-project rows",
			runSearchForLogin(t, handler, "bob", scopedQuery))
		requireSameSnapshot(t, "one-project broadening after adding other-project rows", scopedBefore, scopedAfterAdd)

		editCommentAndDeleteMessage(t, handler, other.commentID, other.messageID, "Chronometer other project revised note")
		drainSearchItems(t, database)

		scopedAfterMutate := snapshotFromResponse(t, "one-project broadening after mutating other-project rows",
			runSearchForLogin(t, handler, "bob", scopedQuery))
		requireSameSnapshot(t, "one-project broadening after editing and deleting other-project rows", scopedBefore, scopedAfterMutate)
	})

	t.Run("control: search_term_stats leaks hidden rows into broadening", func(t *testing.T) {
		t.Parallel()
		before, afterAdd, _ := runBroadeningScenario(t, testServerOptions{
			rarestWordsQuery: oldSearchTermStatsRarestWords,
		}, true)
		if snapshotsEqual(before, afterAdd) {
			t.Fatalf("negative control unexpectedly passed: reading search_term_stats should have changed bob's broadened results after hidden rows were added (got %+v)", afterAdd)
		}
		if afterAdd.total <= before.total {
			t.Fatalf("negative control: expected search_term_stats to pull in the mooring/harbour comment (total > %d), got %+v", before.total, afterAdd)
		}
	})

	for _, class := range []hiddenStepsClass{hiddenInAPrivateProject, hiddenAuthorOnly} {
		t.Run(class.name, func(t *testing.T) {
			t.Parallel()
			impactO5bHiddenRowSteps(t, setting, class)
		})
	}
}

// newImpactO5bHiddenStepsWorld is newHiddenStepsWorld on a server of the setting's, whose
// postings and O5b objects it builds once every index is up to date with the fixture.
func newImpactO5bHiddenStepsWorld(t *testing.T, setting impactO5bHiddenRowsSetting, class hiddenStepsClass, holdsRevoked bool) *hiddenStepsWorld {
	t.Helper()
	embedder := hiddenRowsEmbedder{hiddenMarker: hiddenStepsMarker, readable: []struct {
		marker string
		cosine float64
		axis   int
	}{{"ledger", 0.80, 3}, {"almanac", 0.70, 4}, {"quill", 0.60, 5}}}
	handler, database, deps, served := setting.newRegisteredTestServer(t, testServerOptions{
		embedder: embedder, relatedBound: meaningVerdictBound(t), duplicateBound: nearCopyVerdictBound(t),
	})
	database.TextVersionsReachMargin = asOfReachMargin
	w := &hiddenStepsWorld{
		class: class, handler: handler, database: database, deps: deps, served: served, embedder: embedder,
		horizon: events.NewHorizon(database.Pool), labels: map[string]string{},
	}
	seedPeople(t, database, "carol@example.com")
	seedExec(t, database, "alice, bob and carol, full members",
		`update people set member_kind = 'full' where email in ('alice', 'bob', 'carol@example.com')`)

	readable := createInteractionIssue(t, handler, hiddenStepsProject, "Aurora aurora aurora tidewater kestrel ledger", "")
	w.name("issue", readable.Key, "readable issue A")
	host := createIssueInExistingProject(t, handler, hiddenStepsProject, "Neutral thread", "")
	w.name("issue", host.Key, "the readable posts' host issue")
	w.name("comment", searchComment(t, handler, host.Key, "bob", "Tidewater tidewater tidewater aurora almanac note."), "readable comment b")
	w.name("ask", createSearchAsk(t, handler, host.Key, "Chronometer alidade quadrant astrolabe sextant?", "Yes"), "broadening's readable ask")
	w.name("comment", searchComment(t, handler, host.Key, "bob", "The mooring at the harbour is clear."), "broadening's readable comment")
	if class.authorOnly {
		w.hiddenHost = createIssueInExistingProject(t, handler, hiddenStepsProject, "Quiet host", "").Key
		w.name("issue", w.hiddenHost, "the steps' host issue")
		other := createInteractionIssue(t, handler, hiddenStepsOther, "Other neutral", "")
		w.name("issue", other.Key, "the other project's host issue")
		w.crossAsk = w.answeredCrossAsk(t, other.Key)
		w.writeVisibility(t, graphstore.KindAsk, w.crossAsk, graphstore.VisibilityAuthor, "ask", w.crossAsk)
		createDuplicateTestProject(t, handler, hiddenStepsGate)
	} else {
		w.hiddenHost = createInteractionIssue(t, handler, hiddenStepsPrivate, "Private host", "").Key
		w.name("issue", w.hiddenHost, "the steps' host issue")
		w.crossAsk = w.answeredCrossAsk(t, w.hiddenHost)
		w.makePrivate(t, hiddenStepsPrivate, class.observer)
	}
	// The revoked item is written last, so every issue before it takes the same key in the world
	// and in its twin.
	switch {
	case holdsRevoked && class.authorOnly:
		w.revoked = createIssueInExistingProject(t, handler, hiddenStepsProject, hiddenStepsRevokedTitle, "").Key
	case holdsRevoked:
		w.revoked = createInteractionIssue(t, handler, hiddenStepsRevokedProject, hiddenStepsRevokedTitle, "").Key
	case !class.authorOnly:
		createDuplicateTestProject(t, handler, hiddenStepsRevokedProject)
	}
	if w.revoked != "" {
		w.name("issue", w.revoked, "the readable item whose access the last step takes away")
	}
	w.index(t)
	impactO5bBuild(t, database)
	return w
}

// impactO5bHiddenStepsRequests are the searches of hiddenStepsRequests: present search on its
// three routes and the broadened query, without the related-item check's three forms.
func impactO5bHiddenStepsRequests() []hiddenStepsRequest {
	return slices.DeleteFunc(hiddenStepsRequests(), func(request hiddenStepsRequest) bool {
		return strings.HasPrefix(request.name, "related-item check ")
	})
}

// impactO5bHiddenStepsAnswers is hiddenStepsWorld.answers over impactO5bHiddenStepsRequests.
func impactO5bHiddenStepsAnswers(t *testing.T, w *hiddenStepsWorld) map[string]string {
	t.Helper()
	answers := map[string]string{}
	for _, request := range impactO5bHiddenStepsRequests() {
		answers[request.name] = request.answer(t, w)
	}
	return answers
}

// impactO5bRequireHiddenStepsAnswers is hiddenStepsWorld.requireAnswers over
// impactO5bHiddenStepsRequests.
func impactO5bRequireHiddenStepsAnswers(t *testing.T, w *hiddenStepsWorld, want map[string]string, of string) {
	t.Helper()
	for _, request := range impactO5bHiddenStepsRequests() {
		t.Run(request.name, func(t *testing.T) {
			got := request.answer(t, w)
			if got != want[request.name] {
				t.Errorf("%s answered\n  %s\nwant %s\n  %s", request.name, got, of, want[request.name])
			}
			if request.broadened {
				requireVisibleBroadenedHit(t, got)
			}
		})
	}
}

// impactO5bHiddenRowSteps is runHiddenRowSteps' search steps for one class of hidden rows, on a
// world of the setting's (newImpactO5bHiddenStepsWorld) that holds the item whose access the last
// step takes away and on its twin, which never holds it.
//
// For the reader (bob) it records the answer of each search (impactO5bHiddenStepsRequests). Then,
// one step at a time, it adds the ten hidden comments and the ten that hold "tidewater" alone (in
// the author-only class, also the gate's two author-only near copies), changes them and deletes
// them, and reads every search before the keyword index takes the step and again after; each
// answer must equal the one before the steps. Each step's observer control has the class's
// observer find every hidden comment after the index took the step, and none after the delete.
// Last it takes the revoked item's access away by a change of visibility alone and reads every
// search before the keyword index takes the change and again after; each answer must equal the
// twin's to the same search.
func impactO5bHiddenRowSteps(t *testing.T, setting impactO5bHiddenRowsSetting, class hiddenStepsClass) {
	world := newImpactO5bHiddenStepsWorld(t, setting, class, true)
	twin := newImpactO5bHiddenStepsWorld(t, setting, class, false)
	rule, _ := hiddenRowsProjectAccessRule(t, world.database)
	t.Logf("project access rule: %s", rule)

	expected := impactO5bHiddenStepsAnswers(t, world)
	t.Run("the answers before the steps name no hidden item", func(t *testing.T) {
		for _, request := range impactO5bHiddenStepsRequests() {
			if answer := expected[request.name]; strings.Contains(answer, "hidden") || strings.Contains(answer, "unlabelled") {
				t.Errorf("%s answered a row the reader may not read before the steps: %s", request.name, answer)
			}
			if request.broadened {
				requireVisibleBroadenedHit(t, expected[request.name])
			}
		}
	})
	readEveryAnswer := func(t *testing.T) {
		impactO5bRequireHiddenStepsAnswers(t, world, expected, "the answer before the steps")
	}
	for _, step := range []struct {
		name    string
		write   func(w *hiddenStepsWorld, t *testing.T)
		observe func(t *testing.T)
	}{
		{"add ten hidden items", (*hiddenStepsWorld).addHidden, func(t *testing.T) {
			world.requireObserverSees(t, hiddenStepsQuery, world.hidden, true)
			world.requireObserverSees(t, "tidewater", world.tidewaterOnly, true)
		}},
		{"change them, more matches and other words", (*hiddenStepsWorld).changeHidden, func(t *testing.T) {
			world.requireObserverSees(t, "revised", world.hidden, true)
			world.requireObserverSees(t, "brackish", world.tidewaterOnly, true)
		}},
		{"delete them", (*hiddenStepsWorld).deleteHidden, func(t *testing.T) {
			world.requireObserverSees(t, hiddenStepsQuery, world.hidden, false)
			world.requireObserverSees(t, "tidewater", world.tidewaterOnly, false)
		}},
	} {
		step.write(world, t)
		step.write(twin, t)
		world.embed(t)
		t.Run(step.name+", before the keyword index takes it", readEveryAnswer)
		world.index(t)
		twin.index(t)
		t.Run(step.name+", after the keyword index takes it", readEveryAnswer)
		t.Run(step.name+", control: "+class.observer+" sees the step once the index takes it", step.observe)
	}

	revocation := "its project made private"
	if class.authorOnly {
		revocation = "its node made author-only"
	}
	world.index(t)
	twin.revoke(t)
	twin.index(t)
	never := impactO5bHiddenStepsAnswers(t, twin)
	marksBefore := world.keywordMarks(t, world.revoked)
	world.revoke(t)
	if class.authorOnly {
		marked := world.keywordMarks(t, world.revoked) - marksBefore
		t.Run("access taken away, "+revocation+": the change of visibility alone wrote the item's keyword mark", func(t *testing.T) {
			if marked == 0 {
				t.Errorf("making %s author-only wrote no `keyword` mark of it", world.label("issue", world.revoked))
			}
		})
	}
	t.Run("access taken away, "+revocation+", before the keyword index takes the change", func(t *testing.T) {
		impactO5bRequireHiddenStepsAnswers(t, world, never, "the answer on a fixture that never held the item")
	})
	world.index(t)
	t.Run("access taken away, "+revocation+", after the keyword index takes the change", func(t *testing.T) {
		impactO5bRequireHiddenStepsAnswers(t, world, never, "the answer on a fixture that never held the item")
	})
}

// newImpactO5bOneWordWorld is newOneWordWorld on a server of the setting's, whose postings and
// O5b objects it builds once every index is up to date with the fixture.
func newImpactO5bOneWordWorld(t *testing.T, setting impactO5bHiddenRowsSetting, word string) *oneWordWorld {
	t.Helper()
	embedder := hiddenRowsEmbedder{}
	handler, database, deps, served := setting.newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	w := &oneWordWorld{word: word, hiddenStepsWorld: &hiddenStepsWorld{
		handler: handler, database: database, deps: deps, served: served, embedder: embedder,
		horizon: events.NewHorizon(database.Pool), labels: map[string]string{},
	}}
	// As newHiddenStepsWorld makes them.
	seedExec(t, database, "alice and bob, full members",
		`update people set member_kind = 'full' where email in ('alice', 'bob')`)
	w.hosts[0] = createInteractionIssue(t, handler, oneWordProject, "Neutral host alpha", "").Key
	w.hosts[1] = createIssueInExistingProject(t, handler, oneWordProject, "Neutral host bravo", "").Key
	w.hosts[2] = createIssueInExistingProject(t, handler, oneWordProject, "Neutral host charlie", "").Key
	w.name("issue", w.hosts[0], "the host of the "+oneWordMostlyAuroraLabel)
	w.name("issue", w.hosts[1], "the host of the "+oneWordMostlyTidewaterLabel)
	w.name("issue", w.hosts[2], "the host of the third comment")
	for index, readable := range []struct{ body, label string }{
		{oneWordMostlyAurora, oneWordMostlyAuroraLabel},
		{oneWordMostlyTidewater, oneWordMostlyTidewaterLabel},
	} {
		w.readable[index] = searchComment(t, handler, w.hosts[index], oneWordAuthor, readable.body)
		w.name("comment", w.readable[index], readable.label)
	}
	// A post's detached work lands before the recency is set, so none of it moves the recency
	// after.
	awaitBackgroundWrites(t, served)
	for index, recency := range oneWordRecency {
		seedExec(t, database, "the recency of "+w.label("issue", w.hosts[index]),
			`update issues set updated_at = $2 where key = $1`, w.hosts[index], recency)
	}
	w.index(t)
	impactO5bBuild(t, database)
	return w
}

// impactO5bOneWordRevocation is runOneWordRevocation on a world of the setting's and its twin
// (newImpactO5bOneWordWorld).
func impactO5bOneWordRevocation(t *testing.T, setting impactO5bHiddenRowsSetting, word string) {
	world := newImpactO5bOneWordWorld(t, setting, word)
	twin := newImpactO5bOneWordWorld(t, setting, word)
	never := twin.twoTermAnswers(t)

	t.Run("the twin answers the two readable comments, tied, in their hosts' order of recency", func(t *testing.T) {
		world.requireRecency(t)
		twin.requireRecency(t)
		want := fmt.Sprintf("total=2 reachable=2 broadened=false degraded=%q hits=[%s, %s]", "", oneWordMostlyAuroraLabel, oneWordMostlyTidewaterLabel)
		for _, request := range oneWordRequests() {
			if got := never[request.name]; got != want {
				t.Errorf("the twin's %s answered\n  %s\nwant\n  %s", request.name, got, want)
			}
		}
	})
	t.Run("before the third comment is posted, the world answers as the twin", func(t *testing.T) {
		world.requireTwoTermAnswers(t, never, "the twin's answer")
	})

	metadata := world.readableMetadata(t)
	world.postThird(t)
	t.Run("the third comment is readable and indexed before its access is taken away", func(t *testing.T) {
		world.requireThirdIndexed(t)
		world.requireThirdReadBy(t, true)
		answers := world.twoTermAnswers(t)
		for _, request := range oneWordRequests() {
			t.Logf("%s, the third comment readable: %s", request.name, answers[request.name])
			if hits := answers[request.name]; strings.Contains(hits, world.label("comment", world.third)) {
				t.Errorf("%s answered %s, which matches one word of the two-term query alone: %s", request.name, world.label("comment", world.third), hits)
			}
		}
	})
	t.Run("posting the third comment moves none of the readable comments' metadata", func(t *testing.T) {
		if got := world.readableMetadata(t); got != metadata {
			t.Errorf("the readable comments' metadata after the third comment was posted\n  %s\nwant the metadata before\n  %s", got, metadata)
		}
	})

	marksBefore := world.thirdMarks(t)
	world.writeVisibility(t, graphstore.KindComment, world.third, graphstore.VisibilityAuthor, "", "")
	marksAfter := world.thirdMarks(t)
	t.Run("access taken away, the third comment made author-only: the change of visibility alone wrote its keyword mark", func(t *testing.T) {
		if marksAfter <= marksBefore {
			t.Errorf("making %s author-only wrote no `keyword` mark of it: %d marks before, %d after",
				world.label("comment", world.third), marksBefore, marksAfter)
		}
	})
	t.Run("access taken away, before the keyword worker takes the mark", func(t *testing.T) {
		world.requireTwoTermAnswers(t, never, "the answer on a fixture that never held the third comment")
		world.requireThirdReadBy(t, false)
	})

	world.index(t)
	t.Run("the keyword worker took the third comment's mark", func(t *testing.T) {
		if marks := world.thirdMarks(t); marks != 0 {
			t.Errorf("%d `keyword` marks of %s wait for the keyword worker after it ran, want none", marks, world.label("comment", world.third))
		}
	})
	t.Run("access taken away, after the keyword worker takes the mark", func(t *testing.T) {
		world.requireTwoTermAnswers(t, never, "the answer on a fixture that never held the third comment")
		world.requireThirdReadBy(t, false)
	})
	t.Run("taking the third comment's access away moves none of the readable comments' metadata", func(t *testing.T) {
		if got := world.readableMetadata(t); got != metadata {
			t.Errorf("the readable comments' metadata after the third comment was made author-only\n  %s\nwant the metadata before it was posted\n  %s", got, metadata)
		}
	})
}
