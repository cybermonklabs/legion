//go:build testhooks

package artifacts_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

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
	handler  http.Handler
	database *store.Store
	served   *api.ServerForTest
	project  string
	host     string
	owner    string
	offered  []string
}

func seedCrossProjectOffers(t *testing.T, asking, other string, count int) offerFixture {
	t.Helper()
	embedder := apitest.NewCrossProjectEmbedder()
	for _, text := range apitest.CrossProjectQueryTexts() {
		embedder.Vectors[text] = apitest.QueryVector()
	}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: embedder, RelatedBound: apitest.MeaningVerdictBound(t), Clock: clocktest.Held()})
	_, _, host, _ := testserver.CrossProjectAsker(t, handler, database, embedder, asking)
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
		handler: handler, database: database, served: served,
		project: asking, host: host, owner: owner, offered: offered,
	}
}

func recordedCheck(t *testing.T, fixture offerFixture, source searchkit.SuggestionSource) *displaymodel.Suggestions {
	t.Helper()
	source.Actor = model.Actor{Kind: "user", ID: "alice"}
	input := testserver.CrossProjectInput(fixture.project)
	input.Source, input.Record = source, true
	return api.ServerRelatedCheckForTest(fixture.served, core.WithHeldViewerForTest(t.Context(), apitest.EveryProjectViewer), input)
}

// checkOfAnAsk is a recorded check by words and by meaning of a new ask, in place of the one by words that the ask's create ran.
func checkOfAnAsk(t *testing.T, fixture offerFixture, path string) (*displaymodel.Suggestions, string) {
	t.Helper()
	response := apitest.DispatchRequest(t, fixture.handler, http.MethodPost, path,
		map[string]any{"question": apitest.CrossProjectQuestion}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("the ask create: status=%d body=%s", response.Code, response.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, response)
	if _, err := fixture.database.Pool.Exec(t.Context(), `delete from write_suggestions where source_ask_id = $1`, ask.ID); err != nil {
		t.Fatalf("clear what the create's own check of %s recorded: %v", ask.ID, err)
	}
	return recordedCheck(t, fixture, searchkit.SuggestionSource{
		Kind: "ask", AskID: ask.ID, IssueKey: core.DerefForTest(ask.IssueKey), ArtifactID: core.DerefForTest(ask.ArtifactID),
	}), ask.ID
}

// offerToANewAsk stores an ask of the fixture's issue and the first question of the other project as offered to it.
func offerToANewAsk(t *testing.T, fixture offerFixture) offerRow {
	t.Helper()
	ask := apitest.CreateSearchAsk(t, fixture.handler, fixture.host, apitest.CrossProjectQuestion, "Yes", "No")
	apitest.SeedExec(t, fixture.database, "the offer to "+ask, `
		insert into write_suggestions
			(source_kind, source_issue_key, source_ask_id, actor_kind, actor_id, role, rank, suggested_kind, suggested_id, suggested_issue_key)
		values ('ask', $1, $2::uuid, 'user', 'alice', 'other_project', 0, 'ask', $3, $4)`, fixture.host, ask, fixture.offered[0], fixture.owner)
	rows := readOfferRows(t, fixture.database, "source_ask_id = $1 and role = 'other_project'", ask)
	if len(rows) != 1 || rows[0].Swept || rows[0].Outcome != "ignored" {
		t.Fatalf("stored %v, want one row pending and unswept", rows)
	}
	return rows[0]
}

// TestAnAskCreateRecordsEachItemThatItsAnswerOffers: an ask that shares words with two issues of its project offers them in
// its answer, and stores one row for each of them, in the order of the answer.
func TestAnAskCreateRecordsEachItemThatItsAnswerOffers(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateSuggestionProject(t, handler, "XREAL")
	near := []string{
		apitest.CreateSearchIssue(t, handler, "XREAL", "Zymurgy ledger reconciliation", ""),
		apitest.CreateSearchIssue(t, handler, "XREAL", "Audit of the zymurgy ledger", ""),
	}
	host := apitest.CreateSearchIssue(t, handler, "XREAL", "Quarterly planning", "")

	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+host+"/asks",
		map[string]any{"question": "Should zymurgy ledger totals round down?"}, "alice")
	offered := apitest.CrossAdvice(t, "the ask create", response).Related
	if keys := slices.Sorted(slices.Values(apitest.RelatedOwnerKeys(offered))); !slices.Equal(keys, slices.Sorted(slices.Values(near))) {
		t.Fatalf("the ask create offers %v, want %v", keys, near)
	}
	ask := apitest.DecodeBody[model.Ask](t, response).ID
	rows := readOfferRows(t, database, "source_ask_id = $1", ask)
	if len(rows) != len(offered) {
		t.Fatalf("the ask create stored %v, want one row for each of %+v", rows, offered)
	}
	for rank, row := range rows {
		if row.Role != "related" || row.Rank != rank || row.SuggestedKind != offered[rank].Kind || row.SuggestedID != offered[rank].ID {
			t.Errorf("row %s, want the related item %s %s at rank %d", row, offered[rank].Kind, offered[rank].ID, rank)
		}
		if row.SourceKind != "ask" || offerText(row.SourceIssueKey) != host || row.ActorKind != "user" || row.ActorID != "alice" ||
			row.Outcome != "ignored" || row.OutcomeDetail != nil || row.Swept {
			t.Errorf("row %s, want alice's row of the ask on %s, pending and unswept", row, host)
		}
	}
}

func TestSuggestionOffersOfACheckOfAnAskAreRankedRowsOfTheirOwnRole(t *testing.T) {
	t.Parallel()
	fixture := seedCrossProjectOffers(t, "XREC", "XRECO", 2)

	offered, askID := checkOfAnAsk(t, fixture, "/api/v1/issues/"+fixture.host+"/asks")
	if ids := apitest.CrossProjectItemIDs(offered.OtherProjects); !slices.Equal(ids, fixture.offered) {
		t.Fatalf("the check of the ask offered %v, want the two answered questions of XRECO, %v", ids, fixture.offered)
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
	t.Logf("measured: the check of the ask %s offered %v and recorded them as\n\t%s\n\t%s\nbeside %d row(s) of the role related",
		askID, fixture.offered, rows[0], rows[1], len(related))
}

func TestSuggestionOffersOfAnAskOnAProjectDocumentAreRecorded(t *testing.T) {
	t.Parallel()
	fixture := seedCrossProjectOffers(t, "XDOC", "XDOCO", 1)
	document := testserver.UploadProjectDocument(t, fixture.handler, "XDOC", "backlog-notes.md",
		"# Backlog notes\n\nWhat the weekly planning meeting decided.\n")

	offered, askID := checkOfAnAsk(t, fixture, "/api/v2/artifacts/"+document+"/asks")
	if ids := apitest.CrossProjectItemIDs(offered.OtherProjects); !slices.Equal(ids, fixture.offered) {
		t.Fatalf("the check of the document ask offered %v, want %v", ids, fixture.offered)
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

	offered := recordedCheck(t, fixture, searchkit.SuggestionSource{Kind: "decision_block", BlockID: "evict", IssueKey: fixture.host})
	if ids := apitest.CrossProjectItemIDs(offered.OtherProjects); !slices.Equal(ids, fixture.offered) {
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
		"each of them an ask's", fixture.offered[0], len(after))
}

func TestSuggestionOfferIsSweptAndStaysIgnoredWithoutLaterActivity(t *testing.T) {
	t.Parallel()
	fixture := seedCrossProjectOffers(t, "XSWEEP", "XSWEEPO", 1)
	from := testserver.DatabaseNow(t, fixture.database.Pool)

	offer := offerToANewAsk(t, fixture)

	if err := sweepSuggestionOutcomes(t, fixture.served); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	swept := readOfferRows(t, fixture.database, "id = $1", offer.ID)
	if len(swept) != 1 || !swept[0].Swept || swept[0].Outcome != "ignored" || swept[0].OutcomeDetail != nil {
		t.Fatalf("after the sweep the row is %v, want it swept, still ignored and with no detail", swept)
	}

	to := testserver.DatabaseNow(t, fixture.database.Pool)
	stamp := func(at time.Time) string { return at.UTC().Format(time.RFC3339Nano) }
	report, body := apitest.GetRelatedChecks(t, fixture.handler, url.Values{
		"project": {"XSWEEP"}, "from": {stamp(from)}, "to": {stamp(to)},
	})
	if report.OtherProjectOffers != 1 {
		t.Fatalf("other_project_offers = %d, want 1 for the window holding the row: %s", report.OtherProjectOffers, body)
	}
	t.Logf("measured: the stored row is\n\t%s\nand after the sweep\n\t%s\nthe report of XSWEEP over [%s, %s) reads %s",
		offer, swept[0], stamp(from), stamp(to), body)
}

func TestSuggestionOfferBecomesActedOnWhenTheSourceCitesTheOfferedAsk(t *testing.T) {
	t.Parallel()
	fixture := seedCrossProjectOffers(t, "XCITE", "XCITEO", 1)

	offer := offerToANewAsk(t, fixture)
	testwait.Until(t, fmt.Sprintf("the database's clock to pass the offer row's created_at %s (its clock)", offer.CreatedAt), func() (time.Time, bool) {
		var now time.Time
		if err := fixture.database.Pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&now); err != nil {
			t.Fatalf("read the database's clock: %v", err)
		}
		return now, now.After(offer.CreatedAt)
	})

	citation := "dispatch://" + fixture.owner + "/ask/" + fixture.offered[0]
	postOutcomeMessage(t, fixture.handler, fixture.host, "alice", "XCITEO settled this already: "+citation)

	if err := sweepSuggestionOutcomes(t, fixture.served); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	judged := readOfferRows(t, fixture.database, "id = $1", offer.ID)
	if len(judged) != 1 || judged[0].Outcome != "acted_on" || !judged[0].Swept {
		t.Fatalf("after the sweep the row is %v, want it acted_on and swept", judged)
	}
	t.Logf("measured: the message citing %s on %s made the row acted_on, %q:\n\t%s",
		citation, fixture.host, offerText(judged[0].OutcomeDetail), judged[0])
}

type seededOffer struct {
	role        string
	sourceKind  string
	issueKey    string
	artifactID  string
	askID       string
	rank        int
	suggestedID string
	at          time.Time
}

func seedWriteSuggestionOffers(t *testing.T, database *store.Store, offers []seededOffer) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), "delete from write_suggestions"); err != nil {
		t.Fatalf("clear write_suggestions: %v", err)
	}
	for _, offer := range offers {
		if _, err := database.Pool.Exec(context.Background(), `
			insert into write_suggestions
				(created_at, source_kind, source_issue_key, source_artifact_id, source_ask_id, actor_kind, actor_id,
				 role, rank, suggested_kind, suggested_id)
			values ($1, $2, $3, $4, $5, 'user', 'alice', $6, $7, 'ask', $8)
		`, offer.at, offer.sourceKind, searchkit.NullableText(offer.issueKey), searchkit.NullableText(offer.artifactID),
			searchkit.NullableText(offer.askID), offer.role, offer.rank, offer.suggestedID); err != nil {
			t.Fatalf("seed write_suggestions %+v: %v", offer, err)
		}
	}
}

type offerReportFixture struct {
	handler                         http.Handler
	database                        *store.Store
	issue, document, otherIssue     string
	issueAsk, documentAsk, otherAsk string
}

func seedOfferReportSources(t *testing.T, project, other string) offerReportFixture {
	t.Helper()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateSuggestionProject(t, handler, project)
	apitest.CreateSuggestionProject(t, handler, other)
	issue := apitest.CreateSearchIssue(t, handler, project, "Offer report fixture", "")
	otherIssue := apitest.CreateSearchIssue(t, handler, other, "Other offer report fixture", "")
	document := testserver.UploadProjectDocument(t, handler, project, "offers.md", "# Offers\n\nPlanning notes.\n")
	documentAsk := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+document+"/asks",
		map[string]any{"question": "Which store do we empty first?"}, "alice")
	if documentAsk.Code != http.StatusCreated {
		t.Fatalf("open the document ask: status=%d body=%s", documentAsk.Code, documentAsk.Body.String())
	}
	return offerReportFixture{
		handler: handler, database: database,
		issue: issue, document: document, otherIssue: otherIssue,
		issueAsk:    apitest.CreateSearchAsk(t, handler, issue, "Which cache do we drop first?", "Yes", "No"),
		documentAsk: apitest.DecodeBody[model.Ask](t, documentAsk).ID,
		otherAsk:    apitest.CreateSearchAsk(t, handler, otherIssue, "Which queue do we drain first?", "Yes", "No"),
	}
}

func reportOffers(fixture offerReportFixture, hour func(int) time.Time) []seededOffer {
	return []seededOffer{
		{"other_project", "ask", fixture.issue, "", fixture.issueAsk, 0, "offer-a", hour(1)},
		{"other_project", "ask", fixture.issue, "", fixture.issueAsk, 1, "offer-b", hour(1)},
		{"related", "ask", fixture.issue, "", fixture.issueAsk, 0, "related-a", hour(1)},
		{"other_project", "ask", "", fixture.document, fixture.documentAsk, 0, "offer-c", hour(2)},
		{"other_project", "ask", fixture.otherIssue, "", fixture.otherAsk, 0, "offer-d", hour(30)},
	}
}

func reportHours() (start time.Time, hour func(int) time.Time) {
	start = time.Date(2026, 2, 10, 0, 0, 0, 0, time.UTC)
	return start, func(n int) time.Time { return start.Add(time.Duration(n) * time.Hour) }
}

func reportStamp(at time.Time) string { return at.Format(time.RFC3339) }

func TestRelatedChecksReportCountsTheOffersInsideItsWindow(t *testing.T) {
	t.Parallel()
	fixture := seedOfferReportSources(t, "ROFF", "ROFFB")
	start, hour := reportHours()
	seedWriteSuggestionOffers(t, fixture.database, reportOffers(fixture, hour))

	for _, window := range []struct {
		name   string
		params url.Values
		offers int
	}{
		{"every project, every time: three writes offered one", url.Values{}, 3},
		{"the first day: the issue ask's two rows are one write, the document ask's is another",
			url.Values{"from": {reportStamp(start)}, "to": {reportStamp(hour(24))}}, 2},
		{"to is exclusive", url.Values{"from": {reportStamp(start)}, "to": {reportStamp(hour(2))}}, 1},
		{"from is inclusive", url.Values{"from": {reportStamp(hour(2))}, "to": {reportStamp(hour(3))}}, 1},
		{"from alone, past the first day", url.Values{"from": {reportStamp(hour(24))}}, 1},
		{"a window holding nothing", url.Values{"from": {reportStamp(hour(3))}, "to": {reportStamp(hour(24))}}, 0},
	} {
		report, body := apitest.GetRelatedChecks(t, fixture.handler, window.params)
		if report.OtherProjectOffers != window.offers {
			t.Errorf("%s (%v): other_project_offers = %d, want %d: %s",
				window.name, window.params, report.OtherProjectOffers, window.offers, body)
			continue
		}
		t.Logf("measured: %s (%v) counted %d write(s)", window.name, window.params, report.OtherProjectOffers)
	}
}

func TestRelatedChecksReportCountsTheOffersOfOneProject(t *testing.T) {
	t.Parallel()
	fixture := seedOfferReportSources(t, "RPROJ", "RPROJB")
	_, hour := reportHours()
	seedWriteSuggestionOffers(t, fixture.database, reportOffers(fixture, hour))

	for _, project := range []struct {
		key    string
		offers int
	}{{"RPROJ", 2}, {"RPROJB", 1}, {"NOPE", 0}} {
		report, body := apitest.GetRelatedChecks(t, fixture.handler, url.Values{"project": {project.key}})
		if report.OtherProjectOffers != project.offers {
			t.Errorf("project %s: other_project_offers = %d, want %d: %s", project.key, report.OtherProjectOffers, project.offers, body)
			continue
		}
		t.Logf("measured: project %s counted %d write(s)", project.key, report.OtherProjectOffers)
	}
	t.Logf("measured: of RPROJ's two writes one is sourced on the issue %s and one on the project document %s, "+
		"so the filter read the project through each owner in turn", fixture.issue, fixture.document)
}

func TestRelatedChecksReportCountsNoOfferUnderASourceKindThatHoldsNone(t *testing.T) {
	t.Parallel()
	fixture := seedOfferReportSources(t, "RKIND", "RKINDB")
	_, hour := reportHours()
	seedWriteSuggestionOffers(t, fixture.database, reportOffers(fixture, hour))

	for _, kind := range []struct {
		name   string
		offers int
	}{{"ask", 3}, {"issue", 0}, {"decision_block", 0}} {
		report, body := apitest.GetRelatedChecks(t, fixture.handler, url.Values{"source_kind": {kind.name}})
		if report.OtherProjectOffers != kind.offers {
			t.Errorf("source_kind %s: other_project_offers = %d, want %d: %s", kind.name, report.OtherProjectOffers, kind.offers, body)
			continue
		}
		t.Logf("measured: source_kind %s counted %d write(s)", kind.name, report.OtherProjectOffers)
	}
}
