package api

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
)

// Search and related-item checks over a set of the new store hold every row to the projects the
// caller may read now, as they do over the embeddings store's set (search_project_access_test.go).
// Both use the same statement builders (searchKinds.statementsOf, relatedMeaningStatementsOf), so
// these tests check that rendering them for a set reads embedding_set_rows under the set's own
// access tests, and that a row the caller may not read takes no candidate place.

// nextStoreItemSimilarity is how near the query every text of this fixture is embedded, above the
// set's floor (nextSetFloor), and nextStoreCrowdSimilarity how near the crowd of rows of the
// private project is: nearer than any item, so a walk that does not drop them on their label
// spends its whole limit ($7, contracts.SearchKindDepth) on them. nextStoreUnlabelledSimilarity is
// the private project's own issue row, nearer still, which carries no label and so is read through
// its issue (meaning_issue_unlabelled) or not at all.
const (
	nextStoreItemSimilarity       = 0.9
	nextStoreCrowdSimilarity      = 0.95
	nextStoreUnlabelledSimilarity = 0.99
)

// nextStoreNoKeywordQuery is a word no item of the fixture holds, so a search for it is answered
// by the meaning arms alone.
const nextStoreNoKeywordQuery = "nonmatchingprojectword"

// nextStoreAccessFixture is a server whose one vector set is a set of the new store, holding OPEN,
// a public project, and VAULT, a private project alice owns. Each holds the same items, each
// holding projectAccessWord and embedded near the query in that set: an issue with its spec, an
// answered question, a message and a comment. bob is a full member, so an open reader who sees
// OPEN and not VAULT.
type nextStoreAccessFixture struct {
	handler  http.Handler
	database *store.Store
	set      vectorsets.Set
	// items is each project's items as a search hit names them, "<kind> <id>".
	items map[string][]string
	// issues and asks are each project's issue key and the id of its answered question, which the
	// cross-project leg of a check of the other project offers.
	issues, asks map[string]string
}

// seedNextStoreProjectAccess builds the fixture: the corpus, its rows of the set embedded by the
// set's own queue (embedqueue.Cover, then the queue itself), and VAULT made alice's and private.
// No vector of the corpus is written to the embeddings store, so every meaning answer below is a
// read of embedding_set_rows.
func seedNextStoreProjectAccess(t *testing.T) nextStoreAccessFixture {
	t.Helper()
	ctx := context.Background()
	embedder := nextSetEmbedder{rest: nextStoreItemSimilarity}
	handler, database, deps, sets := vectorSetsServer(t, vectorsets.Setup{
		Current: searchKey(nextSetKey, embedder, nextSetFloor),
	})
	set := *sets.State().Current
	if set.Store != vectorsets.SetRowsStore {
		t.Fatalf("the process registered %s, want a set of the new store", set)
	}
	f := nextStoreAccessFixture{handler: handler, database: database, set: set,
		items: map[string][]string{}, issues: map[string]string{}, asks: map[string]string{}}
	for _, project := range []string{"OPEN", "VAULT"} {
		title, spec := "The "+projectAccessWord+" survey", "Notes on the "+projectAccessWord+" survey."
		issue := createInteractionIssue(t, handler, project, title, spec)
		ask := createSearchAsk(t, handler, issue.Key, "Where is the "+projectAccessWord+" kept?", "North shed", "South shed")
		answerSearchAsk(t, handler, ask, map[string]any{"text": "In the " + projectAccessWord + " shed."})
		message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "The " + projectAccessWord + " arrived."}, "alice")
		comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "A note on the " + projectAccessWord + "."}, "alice")
		f.items[project] = []string{"issue " + issue.Key, "document " + issue.PrimaryArtifactID, "ask " + ask,
			"message " + message.ID, "comment " + comment.ID}
		f.issues[project], f.asks[project] = issue.Key, ask
	}
	windowOwedOwners(t, deps)
	if err := embedqueue.Cover(ctx, embedqueue.Deps{Store: database, Embedder: embedder, Set: set}); err != nil {
		t.Fatalf("the set's coverage pass: %v", err)
	}
	if embedded := embedSet(t, database, set, embedder, 0); embedded == 0 {
		t.Fatalf("the queue of %s embedded nothing, so no search below reads a vector of it", set)
	}
	var inEmbeddings int
	if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings where embedding is not null`).Scan(&inEmbeddings); err != nil {
		t.Fatalf("count the vectors of the embeddings store: %v", err)
	}
	if inEmbeddings != 0 {
		t.Fatalf("the embeddings store holds %d vectors, so an answer below could be a read of main's set rather than of %s", inEmbeddings, set)
	}
	seedMember(t, database, deps, "bob", "full", "")
	by := model.Actor{Kind: "user", ID: "alice"}
	accessWrite(t, database, "give VAULT to alice", func(tx pgx.Tx) error {
		_, _, err := access.SetOwner(ctx, tx, deps.Events, "VAULT", "alice", by)
		return err
	})
	accessWrite(t, database, "make VAULT private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(ctx, tx, deps.Events, "VAULT", model.ProjectPrivate, by)
		return err
	})
	return f
}

// seedNextStoreVaultCrowd writes what a walk that reads no project access would spend its limit
// on: projectAccessCrowd issue rows of the set labelled VAULT, nearer the query than any item,
// under keys no issue holds, and VAULT's own issue row left with no label and nearer still, as a
// row no label fill has reached. The rows are the set's own (embedding_set_rows), so a search
// that drops them must drop them there.
func seedNextStoreVaultCrowd(t *testing.T, f nextStoreAccessFixture) {
	t.Helper()
	seedExec(t, f.database, "VAULT's crowd of issue rows in the set", `
		insert into embedding_set_rows (set_id, kind, id, text_snapshot, content_hash, embedded_hash, embedding, embedded_at, project_key)
		select $1, 'issue', 'VAULT-' || (9000 + n), 'an issue vector of VAULT', md5(n::text), md5(n::text), $2::vector, now(), 'VAULT'
		from generate_series(1, $3) n`, f.set.ID, embed.Literal(nextSetVector(nextStoreCrowdSimilarity)), projectAccessCrowd)
	seedExec(t, f.database, "VAULT's issue row, unlabelled and nearest", `
		update embedding_set_rows set project_key = null, embedding = $3::vector
		 where set_id = $1 and kind = 'issue' and id = $2`,
		f.set.ID, f.issues["VAULT"], embed.Literal(nextSetVector(nextStoreUnlabelledSimilarity)))
	// The branch that reads a row with no label runs while a walk came back short or the label
	// fill has not recorded itself done (searchMeaningIssueArm, searchLabelFillDone), which a
	// fixture's database never runs; this writes that state rather than resting on its default.
	recordEmbeddingProjectKeyFill(t, f.database, false)
}

// nextStoreSearchHits is what a search of query answers login: each hit as "<kind> <id>", every
// project, issue key and link the hits name, and whether the answer was degraded.
func nextStoreSearchHits(t *testing.T, f nextStoreAccessFixture, query, login string) (hits, named []string, degraded string) {
	t.Helper()
	target := "/api/v1/search?" + url.Values{"q": {query}, "limit": {"50"}}.Encode()
	response := dispatchRequest(t, f.handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("%s as %s: status=%d body=%s", target, login, response.Code, response.Body.String())
	}
	found := decodeBody[displaymodel.SearchResponse](t, response)
	for _, result := range found.Results {
		hits = append(hits, result.Kind+" "+result.ID)
		named = append(named, result.Owner.Project, result.Owner.Key, result.Href)
	}
	return hits, named, found.Degraded
}

// TestNoSearchOfASetOfTheNewStoreAnswersAnItemOfAProjectItsCallerMayNotRead is
// TestNoSearchAnswersAnItemOfAProjectItsCallerMayNotRead for a process whose set search reads is a
// set of the new store: a search and a related-item check hold every row of embedding_set_rows to
// the projects their caller may read now, before any candidate limit.
//
// bob, a full member, reads no item of VAULT by words and by meaning, and no hit of his names
// VAULT, though the set holds projectAccessCrowd issue rows labelled VAULT nearer the query than
// OPEN's issue and VAULT's own issue row, nearer still, with no label: the labelled rows are
// dropped on the label inside the walk (searchLabelReadable) and the unlabelled row through its
// issue in the branch that reads such rows (meaning_issue_unlabelled, searchReadable), so OPEN's
// issue keeps its place. alice, who owns VAULT, reads VAULT's items, the unlabelled row's issue
// among them, which is what shows those rows are in the set and near the query. The check of OPEN
// offers bob no answered question of VAULT through its cross-project leg over the set, and offers
// alice VAULT's.
func TestNoSearchOfASetOfTheNewStoreAnswersAnItemOfAProjectItsCallerMayNotRead(t *testing.T) {
	t.Parallel()
	f := seedNextStoreProjectAccess(t)
	seedNextStoreVaultCrowd(t, f)
	vault, open := f.items["VAULT"], f.items["OPEN"]

	t.Run("words and meaning", func(t *testing.T) {
		hits, named, _ := nextStoreSearchHits(t, f, projectAccessWord, "bob")
		for _, hit := range hits {
			if slices.Contains(vault, hit) {
				t.Errorf("bob reads VAULT's %s", hit)
			}
		}
		if namesVault(named) {
			t.Errorf("bob reads hits that name VAULT: %v", named)
		}
		for _, item := range open {
			if !slices.Contains(hits, item) {
				t.Errorf("bob reads %v, want OPEN's %s among them", hits, item)
			}
		}
		alice, _, _ := nextStoreSearchHits(t, f, projectAccessWord, "alice")
		for _, item := range vault {
			if !slices.Contains(alice, item) {
				t.Errorf("alice reads %v, want VAULT's %s among them", alice, item)
			}
		}
	})

	// A word no item holds leaves the answer to the meaning arms, which read the set alone.
	t.Run("the meaning arms alone", func(t *testing.T) {
		hits, named, degraded := nextStoreSearchHits(t, f, nextStoreNoKeywordQuery, "bob")
		if degraded != "" {
			t.Fatalf("bob's meaning search answered degraded %q, so its meaning arms did not read %s", degraded, f.set)
		}
		for _, hit := range hits {
			if slices.Contains(vault, hit) {
				t.Errorf("bob's meaning search reads VAULT's %s", hit)
			}
		}
		if namesVault(named) {
			t.Errorf("bob's meaning search reads hits that name VAULT: %v", named)
		}
		if item := "issue " + f.issues["OPEN"]; !slices.Contains(hits, item) {
			t.Errorf("bob's meaning search reads %v, want %s: the rows of VAULT took its candidate place", hits, item)
		}
		alice, _, _ := nextStoreSearchHits(t, f, nextStoreNoKeywordQuery, "alice")
		if item := "issue " + f.issues["VAULT"]; !slices.Contains(alice, item) {
			t.Errorf("alice's meaning search reads %v, want %s, whose row of the set carries no label", alice, item)
		}
	})

	// The check's cross-project leg reads the set's ask windows: a question of VAULT is offered to
	// alice, who may read VAULT, and to nobody else.
	t.Run("the related-item check's cross-project leg", func(t *testing.T) {
		for _, row := range []struct {
			login     string
			wantVault bool
		}{{"bob", false}, {"alice", true}} {
			response := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/projects/OPEN/related",
				map[string]any{"title": projectAccessWord}, row.login)
			if response.Code != http.StatusOK {
				t.Fatalf("%s's check of OPEN: status=%d body=%s", row.login, response.Code, response.Body.String())
			}
			offered := decodeBody[model.Suggestions](t, response)
			offersVault := slices.ContainsFunc(offered.OtherProjects, func(item model.WriteSuggestion) bool {
				return item.ID == f.asks["VAULT"]
			})
			if offersVault != row.wantVault {
				t.Errorf("%s's check of OPEN offers %v by %s, VAULT's answered question among them %t, want %t",
					row.login, suggestionItems(offered), offered.Search, offersVault, row.wantVault)
			}
		}
	})
}
