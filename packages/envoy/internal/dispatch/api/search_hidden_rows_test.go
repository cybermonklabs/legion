package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// hiddenRowsEmbedder returns deterministic unit vectors for TestRowsAReaderMayNotReadChangeNoneOfItsResults:
// every query embeds as queryVector(), any document holding hiddenMarker scores 0.95 cosine with
// it (above every readable row, so any hidden row leaking into the meaning leg would rank above
// every readable row and shift their fused ranks too), and readable texts carrying distinct
// markers score distinct cosines so readable rows have a strict, tie-free meaning order.
type hiddenRowsEmbedder struct {
	hiddenMarker string
	readable     []struct {
		marker string
		cosine float64
		axis   int
	}
}

func (e hiddenRowsEmbedder) Embed(_ context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, text := range texts {
		if inputType == embed.InputQuery {
			out[i] = queryVector()
			continue
		}
		lower := strings.ToLower(text)
		if e.hiddenMarker != "" && strings.Contains(lower, e.hiddenMarker) {
			out[i] = angledVector(0.95, 2)
			continue
		}
		vec := defaultVector()
		for _, r := range e.readable {
			if strings.Contains(lower, r.marker) {
				vec = angledVector(r.cosine, r.axis)
				break
			}
		}
		out[i] = vec
	}
	return out, nil
}

func (hiddenRowsEmbedder) Identity() string     { return embed.BedrockModel }
func (hiddenRowsEmbedder) Limits() embed.Limits { return new(embed.BedrockClient).Limits() }

type hiddenSearchHit struct {
	kind string
	id   string
	rank float64
}

type hiddenTierSnapshot struct {
	hits      []hiddenSearchHit
	total     int
	broadened bool
}

type hiddenBothTiers struct {
	full      hiddenTierSnapshot
	keystroke hiddenTierSnapshot
}

func snapshotFromResponse(t *testing.T, label string, resp model.SearchResponse) hiddenTierSnapshot {
	t.Helper()
	if resp.Total == nil {
		t.Fatalf("%s answered nil total, want a count", label)
	}
	hits := make([]hiddenSearchHit, len(resp.Results))
	for i, r := range resp.Results {
		hits[i] = hiddenSearchHit{kind: r.Kind, id: r.ID, rank: r.Rank}
	}
	return hiddenTierSnapshot{hits: hits, total: *resp.Total, broadened: resp.Query.Broadened}
}

func runSearchForLogin(t *testing.T, handler http.Handler, login string, query url.Values) model.SearchResponse {
	t.Helper()
	rec := dispatchRequest(t, handler, http.MethodGet, "/api/v1/search/results?"+query.Encode(), nil, login)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/search/results?%s as %s: status=%d body=%s", query.Encode(), login, rec.Code, rec.Body.String())
	}
	return decodeBody[model.SearchResponse](t, rec)
}

func captureBothTiers(t *testing.T, handler http.Handler, login string, base url.Values) hiddenBothTiers {
	t.Helper()
	fullQuery := url.Values{}
	for k, v := range base {
		fullQuery[k] = slices.Clone(v)
	}
	fullResp := runSearchForLogin(t, handler, login, fullQuery)
	if fullResp.Degraded != "" {
		t.Fatalf("full search degraded (%q), want a real fused meaning+keyword run", fullResp.Degraded)
	}
	keyQuery := url.Values{}
	for k, v := range base {
		keyQuery[k] = slices.Clone(v)
	}
	keyQuery.Set("keywords_only", "true")
	keyResp := runSearchForLogin(t, handler, login, keyQuery)
	return hiddenBothTiers{
		full:      snapshotFromResponse(t, "full search", fullResp),
		keystroke: snapshotFromResponse(t, "keystroke search", keyResp),
	}
}

func snapshotsEqual(a, b hiddenTierSnapshot) bool {
	return a.total == b.total && a.broadened == b.broadened && slices.Equal(a.hits, b.hits)
}

func requireSameSnapshot(t *testing.T, label string, want, got hiddenTierSnapshot) {
	t.Helper()
	if !snapshotsEqual(want, got) {
		t.Fatalf("%s changed:\n  want: total=%d broadened=%t hits=%+v\n  got:  total=%d broadened=%t hits=%+v",
			label, want.total, want.broadened, want.hits, got.total, got.broadened, got.hits)
	}
}

func requireSameBothTiers(t *testing.T, phase string, want, got hiddenBothTiers) {
	t.Helper()
	requireSameSnapshot(t, phase+" (full search)", want.full, got.full)
	requireSameSnapshot(t, phase+" (keystroke search)", want.keystroke, got.keystroke)
}

// reserveNodeForAuthor marks the graph node (kind, id) reserved for its author
// (graphstore.VisibilityAuthor), using the store's own writer and visibility check.
func reserveNodeForAuthor(t *testing.T, database *store.Store, nodeKind, nodeID string) {
	t.Helper()
	ctx := t.Context()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		node, found, err := graphstore.ReadNode(ctx, tx, nodeKind, nodeID)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("graph_nodes holds no node for %s %s", nodeKind, nodeID)
		}
		visibility, err := graphstoretest.VisibilityFor(graphstore.VisibilityAuthor, graphstore.ProvesAuthor(node.MadeBy))
		if err != nil {
			return err
		}
		node.Visibility = visibility
		return graphstore.Write(ctx, tx, []graphstore.Node{node}, nil)
	}); err != nil {
		t.Fatalf("reserve %s %s for its author: %v", nodeKind, nodeID, err)
	}
}

// artifactRefKey reads an artifact's ref_key, the node id graph_nodes and search_items use for a
// document.
func artifactRefKey(t *testing.T, database *store.Store, artifactID string) string {
	t.Helper()
	var refKey string
	if err := database.Pool.QueryRow(t.Context(), `select ref_key from artifacts where id = $1`, artifactID).Scan(&refKey); err != nil {
		t.Fatalf("read ref_key for artifact %s: %v", artifactID, err)
	}
	return refKey
}

// createIssueInExistingProject creates an issue in an already-created project as alice.
func createIssueInExistingProject(t *testing.T, handler http.Handler, project, title, spec string) struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
} {
	t.Helper()
	resp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": project, "title": title, "spec": spec,
	}, "alice")
	if resp.Code != http.StatusCreated {
		t.Fatalf("create issue in %s: status=%d body=%s", project, resp.Code, resp.Body.String())
	}
	return decodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, resp)
}

// settleHiddenRowsRig brings every search index (windows, embeddings, search_items) up to date with
// the writes made so far.
func settleHiddenRowsRig(t *testing.T, database *store.Store, deps Deps, embedder embed.Embedder) {
	t.Helper()
	windowOwedOwners(t, deps)
	if embedder != nil {
		processAllPending(t, database, embedder)
	}
	drainSearchItems(t, database)
}

// fiveKindsFixture holds one item of each of the five searchable kinds created inside a project,
// used both for author-private rows and for other-project rows.
type fiveKindsFixture struct {
	issueKey   string
	documentID string
	commentID  string
	askID      string
	messageID  string
}

func seedFiveKinds(t *testing.T, handler http.Handler, database *store.Store, project, hostIssue, text string, reserveForAlice bool) fiveKindsFixture {
	t.Helper()
	hiddenIssue := createIssueInExistingProject(t, handler, project, text, "")
	hiddenDoc := createProjectDocument(t, handler, project, "Private note "+project, "# Note\n\n"+text+"\n")
	hiddenComment := searchComment(t, handler, hostIssue, "alice", text)
	hiddenAsk := createSearchAsk(t, handler, hostIssue, text+"?", "Yes")
	hiddenMessage := searchIssueMessage(t, handler, hostIssue, "alice", text)
	if reserveForAlice {
		reserveNodeForAuthor(t, database, graphstore.KindIssue, hiddenIssue.Key)
		if hiddenIssue.PrimaryArtifactID != "" {
			reserveNodeForAuthor(t, database, graphstore.KindArtifact, artifactRefKey(t, database, hiddenIssue.PrimaryArtifactID))
		}
		reserveNodeForAuthor(t, database, graphstore.KindArtifact, artifactRefKey(t, database, hiddenDoc.ID))
		reserveNodeForAuthor(t, database, graphstore.KindComment, hiddenComment)
		reserveNodeForAuthor(t, database, graphstore.KindAsk, hiddenAsk)
		reserveNodeForAuthor(t, database, graphstore.KindMessage, hiddenMessage)
	}
	return fiveKindsFixture{
		issueKey:   hiddenIssue.Key,
		documentID: hiddenDoc.ID,
		commentID:  hiddenComment,
		askID:      hiddenAsk,
		messageID:  hiddenMessage,
	}
}

func editCommentAndDeleteMessage(t *testing.T, handler http.Handler, commentID, messageID, newBody string) {
	t.Helper()
	if patch := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+commentID,
		map[string]any{"body": newBody}, "alice"); patch.Code != http.StatusOK {
		t.Fatalf("edit hidden comment %s: status=%d body=%s", commentID, patch.Code, patch.Body.String())
	}
	if del := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/messages/"+messageID, nil, "alice"); del.Code != http.StatusOK && del.Code != http.StatusNoContent {
		t.Fatalf("delete hidden message %s: status=%d body=%s", messageID, del.Code, del.Body.String())
	}
}

// oldSearchTermStatsRarestWords runs the pre-D6 statement that read document frequencies from
// search_term_stats, used only as the negative control in TestRowsAReaderMayNotReadChangeNoneOfItsResults.
func oldSearchTermStatsRarestWords(ctx context.Context, tx pgx.Tx, parameters searchParameters, limit int) ([]string, error) {
	scope := parameters.projectScope()
	statement := `
with words as (
  select distinct on (w.lexeme) w.word, w.at, w.lexeme
    from (select t.word, t.at,
                 (select l.lexeme from unnest(to_tsvector('english', t.word)) l limit 1) as lexeme
            from unnest($1::text[]) with ordinality as t(word, at)) w
   where w.lexeme is not null
   order by w.lexeme, w.at
),
df as (
  select s.lexeme, sum(s.ndoc) as ndoc
    from search_term_stats s
   where s.lexeme in (select lexeme from words) and ` + scope.of("s.project_key") + `
   group by s.lexeme
)
select w.word from words w left join df on df.lexeme = w.lexeme
 order by df.ndoc nulls last, w.at
 limit $3`
	rows, err := tx.Query(ctx, statement, parameters.queryReading().words, parameters.projectArgument(), limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// TestRowsAReaderMayNotReadChangeNoneOfItsResults holds check cb-hidden-rows (RB16): rows a reader
// may not read, or that the search's scope leaves out, change none of the reader's results —
// ordered ids, ranks and total — across full search, keystroke search, and keystroke broadening,
// whether added, changed or deleted after the search table's worker drains its queue.
//
// The prefix case above 500 matches and the 64-rarest-terms case of cb-hidden-rows wait for the
// ranking scorer (t-statement) and are left out here until that scorer lands.
func TestRowsAReaderMayNotReadChangeNoneOfItsResults(t *testing.T) {
	t.Parallel()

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
		handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
		host := createInteractionIssue(t, handler, "HIDN", "Astrolabe calibration ledger", "")
		searchComment(t, handler, host.Key, "bob", "The astrolabe vernier reads true.")
		createProjectDocument(t, handler, "HIDN", "Astrolabe handbook", "# Handbook\n\nKeep the astrolabe dry.\n")
		// Neutral host issue holding no query word so posting, editing and deleting hidden posts
		// on it does not move a readable hit's own issue updated_at.
		hiddenHost := createIssueInExistingProject(t, handler, "HIDN", "Neutral thread", "")
		settleHiddenRowsRig(t, database, deps, embedder)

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
		handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
		host := createInteractionIssue(t, handler, "HIDN", "Astrolabe calibration ledger", "")
		searchComment(t, handler, host.Key, "bob", "The astrolabe vernier reads true.")
		settleHiddenRowsRig(t, database, deps, embedder)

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
		handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
		host := createInteractionIssue(t, handler, "HIDN", "Astrolabe calibration ledger", "")
		searchComment(t, handler, host.Key, "bob", "The astrolabe vernier reads true.")
		settleHiddenRowsRig(t, database, deps, embedder)

		// A private project owned by alice that bob is not in. Its issue is one more private row of
		// the fixture; it decides nothing about whether the row runs.
		privHost := createInteractionIssue(t, handler, "PRIV", "Privprobe isolated issue", "")
		if _, err := database.Pool.Exec(t.Context(),
			`update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`); err != nil {
			t.Fatalf("mark PRIV private: %v", err)
		}
		settleHiddenRowsRig(t, database, deps, embedder)

		// Whether the row runs is read from the migrated catalog, never from search's answer: a
		// head that carries cybermonklabs/legion#6138 turns on row-level security for
		// public.issues (its migration 20261128165630_row_security_issue_rows), and nothing on a
		// base without it does. A probe of search's answer would skip the row exactly where a
		// keyword list leaks private rows, which is where it must fail.
		var rowSecurity bool
		if err := database.Pool.QueryRow(t.Context(),
			`select relrowsecurity from pg_class where oid = 'public.issues'::regclass`).Scan(&rowSecurity); err != nil {
			t.Fatalf("read whether row-level security is on for public.issues: %v", err)
		}
		if !rowSecurity {
			t.Log("the private-project row did not run because this base turns on no row-level security for public.issues, so its search applies no project access (cybermonklabs/legion#6138, dispatch://INFRA-6168)")
			return
		}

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
		handler, database, _ := newTestServer(t, opts)
		host := createInteractionIssue(t, handler, "BRDN", "Instrument notes", "")
		ask := createSearchAsk(t, handler, host.Key, "Chronometer alidade quadrant astrolabe sextant?")
		searchComment(t, handler, host.Key, "bob", "The mooring at the harbour is clear.")
		hiddenHost := createIssueInExistingProject(t, handler, "BRDN", "Neutral thread", "")
		drainSearchItems(t, database)
		if refreshStats {
			RefreshEverySearchTermStats(t.Context(), database.Pool)
		}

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
		handler, database, _ := newTestServer(t, testServerOptions{})
		host := createInteractionIssue(t, handler, "BRDN", "Instrument notes", "")
		ask := createSearchAsk(t, handler, host.Key, "Chronometer alidade quadrant astrolabe sextant?")
		searchComment(t, handler, host.Key, "bob", "The mooring at the harbour is clear.")
		drainSearchItems(t, database)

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
}
