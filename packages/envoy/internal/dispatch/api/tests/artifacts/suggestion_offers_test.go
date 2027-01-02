//go:build testhooks

package artifacts_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type offerRow struct {
	ID                string
	CreatedAt         time.Time
	SourceKind        string
	SourceIssueKey    *string
	SourceArtifactID  *string
	SourceAskID       *string
	ActorKind         string
	ActorID           string
	Role              string
	Rank              int
	SuggestedKind     string
	SuggestedID       string
	SuggestedIssueKey *string
	Outcome           string
	OutcomeDetail     *string
	Swept             bool
}

func (row offerRow) String() string {
	return fmt.Sprintf("write_suggestions{id=%s created_at=%s source_kind=%s source_issue_key=%s "+
		"source_artifact_id=%s source_ask_id=%s actor=%s/%s role=%s rank=%d suggested_kind=%s "+
		"suggested_id=%s suggested_issue_key=%s outcome=%s outcome_detail=%s swept=%t}",
		row.ID, row.CreatedAt.UTC().Format(time.RFC3339Nano), row.SourceKind, offerText(row.SourceIssueKey),
		offerText(row.SourceArtifactID), offerText(row.SourceAskID), row.ActorKind, row.ActorID, row.Role,
		row.Rank, row.SuggestedKind, row.SuggestedID, offerText(row.SuggestedIssueKey), row.Outcome,
		offerText(row.OutcomeDetail), row.Swept)
}

func offerText(value *string) string {
	if value == nil {
		return "null"
	}
	return *value
}

func readOfferRows(t *testing.T, database *store.Store, where string, args ...any) []offerRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id::text, created_at, source_kind, source_issue_key, source_artifact_id::text, source_ask_id::text,
		       actor_kind, actor_id, role, rank, suggested_kind, suggested_id, suggested_issue_key,
		       outcome, outcome_detail, swept
		  from write_suggestions
		 where `+where+`
		 order by role, rank`, args...)
	if err != nil {
		t.Fatalf("read write_suggestions where %s: %v", where, err)
	}
	defer rows.Close()
	var read []offerRow
	for rows.Next() {
		var row offerRow
		if err := rows.Scan(&row.ID, &row.CreatedAt, &row.SourceKind, &row.SourceIssueKey, &row.SourceArtifactID,
			&row.SourceAskID, &row.ActorKind, &row.ActorID, &row.Role, &row.Rank, &row.SuggestedKind,
			&row.SuggestedID, &row.SuggestedIssueKey, &row.Outcome, &row.OutcomeDetail, &row.Swept); err != nil {
			t.Fatalf("scan a write_suggestions row: %v", err)
		}
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read write_suggestions where %s: %v", where, err)
	}
	return read
}

func offerRanks(rows []offerRow) []int {
	ranks := make([]int, len(rows))
	for index, row := range rows {
		ranks[index] = row.Rank
	}
	return ranks
}

func offerSuggestedIDs(rows []offerRow) []string {
	ids := make([]string, len(rows))
	for index, row := range rows {
		ids[index] = row.SuggestedID
	}
	return ids
}

type offerFixture struct {
	handler      http.Handler
	database     *store.Store
	deps         core.Deps
	host         string
	hostArtifact string
	owner        string
	offered      []string
}

func seedCrossProjectOffers(t *testing.T, asking, other string, count int) offerFixture {
	t.Helper()
	embedder := apitest.NewCrossProjectEmbedder()
	for _, text := range apitest.CrossProjectQueryTexts() {
		embedder.Vectors[text] = apitest.QueryVector()
	}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder, RelatedBound: apitest.MeaningVerdictBound(t), Clock: clocktest.Held()})
	_, _, host, hostArtifact := testserver.CrossProjectAsker(t, handler, database, embedder, asking)
	apitest.CreateSuggestionProject(t, handler, other)
	owner := apitest.CreateSearchIssue(t, handler, other, "Backlog runbook", "What to do when the backlog grows.")
	seeds := []struct {
		question, answer string
		similarity       float64
		axis             int
	}{
		{"When the backlog grows, which store do we empty first?",
			"Empty the page store first; the index store costs more to rebuild.", 0.9, 2},
		{"Which buffer do we empty when the backlog grows?",
			"Empty the write buffer; the read buffer refills itself.", 0.8, 3},
	}
	offered := make([]string, 0, count)
	for _, seed := range seeds[:count] {
		offered = append(offered, testserver.SeedAnsweredQuestion(t, handler, database, embedder, owner,
			seed.question, seed.answer, seed.similarity, seed.axis))
	}
	apitest.ProcessAllPending(t, database, embedder)
	return offerFixture{
		handler: handler, database: database, deps: deps,
		host: host, hostArtifact: hostArtifact, owner: owner, offered: offered,
	}
}

func askTheQuestion(t *testing.T, fixture offerFixture, path string) (*displaymodel.Suggestions, string) {
	t.Helper()
	response := apitest.DispatchRequest(t, fixture.handler, http.MethodPost, path,
		map[string]any{"question": apitest.CrossProjectQuestion}, "alice")
	return apitest.CrossAdvice(t, "the ask create", response), apitest.DecodeBody[model.Ask](t, response).ID
}

func TestSuggestionOffersOfAnAskCreateAreRankedRowsOfTheirOwnRole(t *testing.T) {
	t.Parallel()
	fixture := seedCrossProjectOffers(t, "XREC", "XRECO", 2)

	offered, askID := askTheQuestion(t, fixture, "/api/v1/issues/"+fixture.host+"/asks")
	if ids := apitest.CrossProjectItemIDs(offered.OtherProjects); !slices.Equal(ids, fixture.offered) {
		t.Fatalf("the ask create offered %v, want the two answered questions of XRECO, %v", ids, fixture.offered)
	}

	rows := readOfferRows(t, fixture.database, "source_ask_id = $1 and role = 'other_project'", askID)
	if !slices.Equal(offerSuggestedIDs(rows), fixture.offered) || !slices.Equal(offerRanks(rows), []int{0, 1}) {
		t.Fatalf("recorded %v at ranks %v, want %v at ranks [0 1]", offerSuggestedIDs(rows), offerRanks(rows), fixture.offered)
	}
	for _, row := range rows {
		if row.SourceKind != "ask" || offerText(row.SourceIssueKey) != fixture.host || row.SourceArtifactID != nil ||
			offerText(row.SourceAskID) != askID {
			t.Fatalf("row %s, want it sourced on the ask %s of the issue %s with no document", row, askID, fixture.host)
		}
		if row.SuggestedKind != "ask" || offerText(row.SuggestedIssueKey) != fixture.owner {
			t.Fatalf("row %s, want an ask of the issue %s", row, fixture.owner)
		}
		if row.ActorKind != "user" || row.ActorID != "alice" || row.Outcome != "ignored" || row.OutcomeDetail != nil || row.Swept {
			t.Fatalf("row %s, want alice's row pending, unswept and with no detail", row)
		}
	}
	related := readOfferRows(t, fixture.database, "source_ask_id = $1 and role = 'related'", askID)
	if len(related) != len(offered.Related) || len(related) == 0 {
		t.Fatalf("the same check recorded %d related rows for %d related items, want one each",
			len(related), len(offered.Related))
	}
	t.Logf("measured: the ask create %s offered %v and recorded them as\n\t%s\n\t%s\nbeside %d row(s) of the role related",
		askID, fixture.offered, rows[0], rows[1], len(related))
}

func TestSuggestionOffersOfAnAskOnAProjectDocumentAreRecorded(t *testing.T) {
	t.Parallel()
	fixture := seedCrossProjectOffers(t, "XDOC", "XDOCO", 1)
	document := testserver.UploadProjectDocument(t, fixture.handler, "XDOC", "backlog-notes.md",
		"# Backlog notes\n\nWhat the weekly planning meeting decided.\n")

	offered, askID := askTheQuestion(t, fixture, "/api/v2/artifacts/"+document+"/asks")
	if ids := apitest.CrossProjectItemIDs(offered.OtherProjects); !slices.Equal(ids, fixture.offered) {
		t.Fatalf("the document ask offered %v, want %v", ids, fixture.offered)
	}

	rows := readOfferRows(t, fixture.database, "source_ask_id = $1 and role = 'other_project'", askID)
	if len(rows) != 1 || rows[0].Rank != 0 || rows[0].SuggestedID != fixture.offered[0] {
		t.Fatalf("recorded %v, want the one offered question %s at rank 0", rows, fixture.offered[0])
	}
	if rows[0].SourceKind != "ask" || rows[0].SourceIssueKey != nil || offerText(rows[0].SourceArtifactID) != document {
		t.Fatalf("row %s, want it sourced on the project document %s and on no issue", rows[0], document)
	}
	t.Logf("measured: the ask %s on the project document %s of XDOC offered %s and recorded\n\t%s",
		askID, document, fixture.offered[0], rows[0])
}

func TestSuggestionOffersOfANewDecisionBlockReachNoRow(t *testing.T) {
	t.Parallel()
	fixture := seedCrossProjectOffers(t, "XBLOCK", "XBLOCKO", 1)
	before := readOfferRows(t, fixture.database, "role = 'other_project'")

	checks, present := apitest.DecisionBlockChecksOf(t, apitest.EditDocument(t, fixture.handler, fixture.hostArtifact,
		apitest.InsertAtEnd(":::ask{#evict}\n"+apitest.CrossProjectQuestion+"\n:::")))
	if !present || len(checks) != 1 || checks[0].Suggestions == nil {
		t.Fatalf("decision_block_checks = %+v (present %t), want one with its suggestions", checks, present)
	}
	if ids := apitest.CrossProjectItemIDs(checks[0].Suggestions.OtherProjects); !slices.Equal(ids, fixture.offered) {
		t.Fatalf("the ask block offered %v, want %v: the case measures a check that had an offer to record",
			ids, fixture.offered)
	}

	after := readOfferRows(t, fixture.database, "role = 'other_project'")
	if len(after) != len(before) {
		t.Fatalf("the rows of the role went from %d to %d, want the block's offer recorded nowhere: %v", len(before), len(after), after)
	}
	blocks := readOfferRows(t, fixture.database, "role = 'other_project' and source_ask_id is null")
	if len(blocks) != 0 {
		t.Fatalf("write_suggestions holds %v of the role with no ask, want the block's offer recorded nowhere", blocks)
	}
	t.Logf("measured: the ask block offered %s and left write_suggestions at %d row(s) of the role other_project, "+
		"each of them an ask create's", fixture.offered[0], len(after))
}

func TestSuggestionOfferIsSweptAndStaysIgnoredWithoutLaterActivity(t *testing.T) {
	t.Parallel()
	fixture := seedCrossProjectOffers(t, "XSWEEP", "XSWEEPO", 1)
	srv := testserver.DirectServer(fixture.deps)

	_, askID := askTheQuestion(t, fixture, "/api/v1/issues/"+fixture.host+"/asks")
	recorded := readOfferRows(t, fixture.database, "source_ask_id = $1 and role = 'other_project'", askID)
	if len(recorded) != 1 || recorded[0].Swept || recorded[0].Outcome != "ignored" {
		t.Fatalf("recorded %v, want one row pending and unswept", recorded)
	}

	if err := sweepSuggestionOutcomes(t, srv); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	swept := readOfferRows(t, fixture.database, "id = $1", recorded[0].ID)
	if len(swept) != 1 || !swept[0].Swept || swept[0].Outcome != "ignored" || swept[0].OutcomeDetail != nil {
		t.Fatalf("after the sweep the row is %v, want it swept, still ignored and with no detail", swept)
	}
	t.Logf("measured: the recorded row is\n\t%s\nand after the sweep\n\t%s", recorded[0], swept[0])
}

func TestSuggestionOfferBecomesActedOnWhenTheSourceCitesTheOfferedAsk(t *testing.T) {
	t.Parallel()
	fixture := seedCrossProjectOffers(t, "XCITE", "XCITEO", 1)
	srv := testserver.DirectServer(fixture.deps)

	_, askID := askTheQuestion(t, fixture, "/api/v1/issues/"+fixture.host+"/asks")
	recorded := readOfferRows(t, fixture.database, "source_ask_id = $1 and role = 'other_project'", askID)
	if len(recorded) != 1 {
		t.Fatalf("recorded %v, want the one offered question", recorded)
	}
	testwait.Until(t, fmt.Sprintf("the database's clock to pass the offer row's created_at %s (its clock)", recorded[0].CreatedAt), func() (time.Time, bool) {
		var now time.Time
		if err := fixture.database.Pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&now); err != nil {
			t.Fatalf("read the database's clock: %v", err)
		}
		return now, now.After(recorded[0].CreatedAt)
	})

	citation := "dispatch://" + fixture.owner + "/ask/" + fixture.offered[0]
	postOutcomeMessage(t, fixture.handler, fixture.host, "alice", "XCITEO settled this already: "+citation)

	if err := sweepSuggestionOutcomes(t, srv); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	judged := readOfferRows(t, fixture.database, "id = $1", recorded[0].ID)
	if len(judged) != 1 || judged[0].Outcome != "acted_on" || !judged[0].Swept {
		t.Fatalf("after the sweep the row is %v, want it acted_on and swept", judged)
	}
	t.Logf("measured: the message citing %s on %s made the row acted_on, %q:\n\t%s",
		citation, fixture.host, offerText(judged[0].OutcomeDetail), judged[0])
}
