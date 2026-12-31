//go:build testhooks

package roundtrips_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	v2AskRoute          = "/api/v2/asks/{id}"
	v2AskThreadsRoute   = "/api/v2/issues/{key}/ask-threads"
	oldestAsksForm      = "project=RINB&state=open&sort=created_at&include=thread"
	artifactAsksRoute   = "/api/v1/artifacts/{id}/asks"
	v2ArtifactAsksRoute = "/api/v2/artifacts/{id}/asks"
	myThreadsRoute      = "/api/v2/me/threads"
	openAsksRoute       = "/api/v1/asks/open"
	activityForm        = "thread=1&order=activity"
)

type roundTripRoute struct {
	method, pattern, query string
	stages                 []apitest.ReadStage
}

func (r roundTripRoute) label() string {
	if r.query == "" {
		return r.method + " " + r.pattern
	}
	return r.method + " " + r.pattern + "?" + r.query
}

func (r roundTripRoute) Target(c threadCorpus) string {
	id := c.ask
	switch r.pattern {
	case artifactAsksRoute, v2ArtifactAsksRoute:
		id = c.artifact
	case apitest.V1CommentRoute, apitest.V2CommentRoute:
		id = c.comment
	}
	target := strings.NewReplacer("{key}", c.issue, "{id}", id).Replace(r.pattern)
	if r.query != "" {
		target += "?" + r.query
	}
	return target
}

var (
	commentGuardStages = []apitest.ReadStage{{"server.ownerlessRefusal"}, {"server.answerMessageIDAsMissing"}}
)

var (
	approvalGateStage      = apitest.ReadStage{"inboxsql.GateReviews", "inboxsql.GateOpenAsks", "inboxsql.GateVersions"}
	readDocumentStage      = apitest.ReadStage{"artifactByIDStatement"}
	readCommentStage       = apitest.ReadStage{"commentRowQuery", "commentThreadRepliesQuery"}
	readCommentBlocksStage = apitest.ReadStage{"itemBlockRowsQueries(comment)", "refs.loadCommentNodes", "refs.BlockEmbeddingStatesQuery"}
	commentAbsenceStage    = apitest.ReadStage{"asof.CommentAnchorsOrphanedNotGivenStatement", "asof.CommentAnchorBlocksNotGivenStatement", "asof.CommentBodiesNotGivenStatement"}
)

var roundTripRoutes = []roundTripRoute{
<<<<<<< refs/keep/pr19050
	{http.MethodGet, apitest.SingleAskRoute, "", true, []apitest.ReadStage{slices.Concat(apitest.ReadStage{"asks.One", "store.LocalSettingSQL"}, apitest.AskDetailsStage, apitest.ReadStage{"store.LocalSettingSQL"}, apitest.AnsweredThreadStage), apitest.ReadReplySides}},
	{http.MethodGet, v2AskRoute, "", true, []apitest.ReadStage{slices.Concat(apitest.ReadStage{"asks.One"}, apitest.AskDetailsStage)}},
	{http.MethodGet, v2AskRoute, "include=thread", true, []apitest.ReadStage{slices.Concat(apitest.ReadStage{"asks.One"}, apitest.AskDetailsStage, apitest.AnsweredThreadStage), apitest.ReadReplySides}},
	{http.MethodGet, apitest.IssueAsksRoute, "", true, []apitest.ReadStage{{"asks.OfIssue"}, apitest.AskDetailsStage}},
	{http.MethodGet, apitest.IssueAsksRoute, "thread=1", true, []apitest.ReadStage{{"asks.OfIssue"}, slices.Concat(apitest.AskDetailsStage, apitest.AnsweredThreadStage), apitest.ReadReplySides}},
	{http.MethodGet, apitest.IssueAsksRoute, activityForm, true, []apitest.ReadStage{{"asks.ThreadPageStatements"}, slices.Concat(apitest.ReadStage{"asks.Picked"}, apitest.AskDetailsStage, apitest.AnsweredThreadStage), apitest.ReadReplySides}},
	{http.MethodGet, apitest.V2IssueAsksRoute, "", true, []apitest.ReadStage{{"asks.SnapshotTime", "issueHeldQuery", "asks.OfIssue count", "asks.OfIssue page"}, apitest.AskDetailsStage}},
	{http.MethodGet, apitest.V2IssueAsksRoute, "include=thread", true, []apitest.ReadStage{{"asks.SnapshotTime", "issueHeldQuery", "asks.OfIssue count", "asks.OfIssue page"}, slices.Concat(apitest.AskDetailsStage, apitest.AnsweredThreadStage), apitest.ReadReplySides}},
	{http.MethodGet, v2AskThreadsRoute, "include=thread", true, []apitest.ReadStage{{apitest.BeginSnapshot}, {"access.VisibleProjectsSQL"}, {"sightIssueStatement"}, {"asks.ThreadPageStatements"}, slices.Concat(apitest.ReadStage{"asks.Picked"}, apitest.AskDetailsStage, apitest.AnsweredThreadStage), apitest.ReadReplySides, {apitest.CommitRead}}},
	{http.MethodGet, artifactAsksRoute, "", false, []apitest.ReadStage{readDocumentStage, {"asks.OfDocument"}, apitest.AskDetailsStage}},
	{http.MethodGet, v2ArtifactAsksRoute, "", false, []apitest.ReadStage{slices.Concat(readDocumentStage, apitest.ReadStage{"asks.OfDocument count", "asks.OfDocument page"}), apitest.AskDetailsStage}},
	{http.MethodGet, v2ArtifactAsksRoute, "include=thread", false, []apitest.ReadStage{slices.Concat(readDocumentStage, apitest.ReadStage{"asks.OfDocument count", "asks.OfDocument page"}), slices.Concat(apitest.AskDetailsStage, apitest.AnsweredThreadStage), apitest.ReadReplySides}},
	{http.MethodGet, apitest.MyRepliesRoute, "", true, myRepliesStages(false, false)},
	{http.MethodGet, apitest.MyRepliesRoute, "limit=50", true, myRepliesStages(true, false)},
	{http.MethodGet, apitest.MyRepliesRoute, "kind=reply,agent&limit=50", true, myRepliesStages(true, true)},
	{http.MethodGet, apitest.MyRepliesRoute, "kind=reply,agent&limit=50&offset=10000", false, myRepliesStages(true, true)},
	{http.MethodGet, myThreadsRoute, "", true, myRepliesStages(true, false)},
	{http.MethodGet, myThreadsRoute, "kind=reply,agent", true, myRepliesStages(true, true)},
	{http.MethodGet, openAsksRoute, "project=RINB", true, []apitest.ReadStage{{"asks.ListOpen"}}},
	{http.MethodGet, openAsksRoute, "author_session=session-0123456789abcdef", true, []apitest.ReadStage{{"asks.ListOpen"}}},
	{http.MethodGet, apitest.V2AsksRoute, "project=RINB&state=open&include=thread", true, apitest.V2InboxStages("all")},
	{http.MethodGet, apitest.V2AsksRoute, "project=RINB&state=open&include=thread&waiting_on=me", true, apitest.V2InboxStages("me")},
	{http.MethodGet, apitest.V2AsksRoute, oldestAsksForm, true, apitest.V2InboxStages("all")},
	{http.MethodGet, apitest.InboxRoute, "", true, inboxStages()},
	{http.MethodGet, apitest.InboxRoute, "assignee=me", true, inboxStages()},
	{http.MethodGet, apitest.InboxRoute, "project=RINB", true, inboxStages()},
	{http.MethodGet, apitest.InboxRoute, "project=RDOC", true, inboxStages()},
	{http.MethodGet, apitest.V1CommentRoute, "", true, slices.Concat(commentGuardStages, []apitest.ReadStage{readCommentStage, apitest.ReadReplySides})},
	{http.MethodGet, apitest.V2CommentRoute, "", true, slices.Concat(commentGuardStages, []apitest.ReadStage{readCommentStage, apitest.ReadReplySides})},
	{http.MethodGet, apitest.V2CommentRoute, "include=blocks", true, slices.Concat(commentGuardStages, []apitest.ReadStage{{apitest.BeginSnapshot}, slices.Concat(readCommentStage, readCommentBlocksStage), apitest.ReadReplySides, {apitest.CommitRead}})},
=======
	{http.MethodGet, apitest.SingleAskRoute, "", []apitest.ReadStage{slices.Concat(apitest.ReadStage{"asks.One", "store.LocalSettingSQL"}, apitest.AskDetailsStage, apitest.ReadStage{"store.LocalSettingSQL"}, apitest.AnsweredThreadStage), apitest.ReadReplySides}},
	{http.MethodGet, v2AskRoute, "", []apitest.ReadStage{slices.Concat(apitest.ReadStage{"asks.One"}, apitest.AskDetailsStage)}},
	{http.MethodGet, v2AskRoute, "include=thread", []apitest.ReadStage{slices.Concat(apitest.ReadStage{"asks.One"}, apitest.AskDetailsStage, apitest.AnsweredThreadStage), apitest.ReadReplySides}},
	{http.MethodGet, apitest.IssueAsksRoute, "", []apitest.ReadStage{{"asks.OfIssue"}, apitest.AskDetailsStage}},
	{http.MethodGet, apitest.IssueAsksRoute, "thread=1", []apitest.ReadStage{{"asks.OfIssue"}, slices.Concat(apitest.AskDetailsStage, apitest.AnsweredThreadStage), apitest.ReadReplySides}},
	{http.MethodGet, apitest.IssueAsksRoute, activityForm, []apitest.ReadStage{{"asks.ThreadPageStatements"}, slices.Concat(apitest.ReadStage{"asks.Picked"}, apitest.AskDetailsStage, apitest.AnsweredThreadStage), apitest.ReadReplySides}},
	{http.MethodGet, apitest.V2IssueAsksRoute, "", []apitest.ReadStage{{"issueHeldQuery", "asks.OfIssue count", "asks.OfIssue page"}, apitest.AskDetailsStage}},
	{http.MethodGet, apitest.V2IssueAsksRoute, "include=thread", []apitest.ReadStage{{"issueHeldQuery", "asks.OfIssue count", "asks.OfIssue page"}, slices.Concat(apitest.AskDetailsStage, apitest.AnsweredThreadStage), apitest.ReadReplySides}},
	{http.MethodGet, v2AskThreadsRoute, "include=thread", []apitest.ReadStage{{apitest.BeginSnapshot}, {"access.VisibleProjectsSQL"}, {"sightIssueStatement"}, {"asks.ThreadPageStatements"}, slices.Concat(apitest.ReadStage{"asks.Picked"}, apitest.AskDetailsStage, apitest.AnsweredThreadStage), apitest.ReadReplySides, {apitest.CommitRead}}},
	{http.MethodGet, artifactAsksRoute, "", []apitest.ReadStage{readDocumentStage, {"asks.OfDocument"}, apitest.AskDetailsStage}},
	{http.MethodGet, v2ArtifactAsksRoute, "", []apitest.ReadStage{slices.Concat(readDocumentStage, apitest.ReadStage{"asks.OfDocument count", "asks.OfDocument page"}), apitest.AskDetailsStage}},
	{http.MethodGet, v2ArtifactAsksRoute, "include=thread", []apitest.ReadStage{slices.Concat(readDocumentStage, apitest.ReadStage{"asks.OfDocument count", "asks.OfDocument page"}), slices.Concat(apitest.AskDetailsStage, apitest.AnsweredThreadStage), apitest.ReadReplySides}},
	{http.MethodGet, apitest.MyRepliesRoute, "", myRepliesStages(false, false)},
	{http.MethodGet, apitest.MyRepliesRoute, "limit=50", myRepliesStages(true, false)},
	{http.MethodGet, apitest.MyRepliesRoute, "kind=reply,agent&limit=50", myRepliesStages(true, true)},
	{http.MethodGet, apitest.MyRepliesRoute, "kind=reply,agent&limit=50&offset=10000", myRepliesStages(true, true)},
	{http.MethodGet, myThreadsRoute, "", myRepliesStages(true, false)},
	{http.MethodGet, myThreadsRoute, "kind=reply,agent", myRepliesStages(true, true)},
	{http.MethodGet, openAsksRoute, "project=RINB", []apitest.ReadStage{{"asks.ListOpen"}}},
	{http.MethodGet, openAsksRoute, "author_session=session-0123456789abcdef", []apitest.ReadStage{{"asks.ListOpen"}}},
	{http.MethodGet, apitest.V2AsksRoute, "project=RINB&state=open&include=thread", apitest.V2InboxStages("all")},
	{http.MethodGet, apitest.V2AsksRoute, "project=RINB&state=open&include=thread&waiting_on=me", apitest.V2InboxStages("me")},
	{http.MethodGet, apitest.InboxRoute, "", inboxStages()},
	{http.MethodGet, apitest.InboxRoute, "assignee=me", inboxStages()},
	{http.MethodGet, apitest.InboxRoute, "project=RINB", inboxStages()},
	{http.MethodGet, apitest.InboxRoute, "project=RDOC", inboxStages()},
	{http.MethodGet, apitest.V1CommentRoute, "", slices.Concat(commentGuardStages, []apitest.ReadStage{readCommentStage, apitest.ReadReplySides})},
	{http.MethodGet, apitest.V2CommentRoute, "", slices.Concat(commentGuardStages, []apitest.ReadStage{readCommentStage, apitest.ReadReplySides})},
	{http.MethodGet, apitest.V2CommentRoute, "include=blocks", slices.Concat(commentGuardStages, []apitest.ReadStage{{apitest.BeginSnapshot}, slices.Concat(readCommentStage, readCommentBlocksStage), apitest.ReadReplySides, {apitest.CommitRead}})},
>>>>>>> origin/main
}

func (r roundTripRoute) missingRootStages() []apitest.ReadStage {
	if r.pattern == apitest.V1CommentRoute || r.pattern == apitest.V2CommentRoute {
		return r.stages[:len(commentGuardStages)+1]
	}
	return r.stages[:1]
}

func myRepliesStages(count, agent bool) []apitest.ReadStage {
	page := apitest.ReadStage{apitest.ClockRead}
	if count {
		page = append(page, "myRepliesCountQuery")
	}
	page = append(page, "myRepliesPageQuery")
	if agent {
		page = append(page, "myAgentPageQuery")
	}
	return []apitest.ReadStage{{apitest.BeginSnapshot}, {"access.VisibleProjectsSQL"}, page, {"inboxsql.MyReplyAnswers", "resolveSessionTitlesQuery"}, {apitest.CommitRead}}
}

func inboxStages() []apitest.ReadStage {
	return []apitest.ReadStage{{apitest.BeginSnapshot}, {"asks.Waiting"}, slices.Concat(apitest.AskDetailsStage, apitest.AskThreadStage, approvalGateStage), apitest.ReadReplySides, {apitest.CommitRead}}
}

<<<<<<< refs/keep/pr19050
func TestEachAskThreadAndInboxReadHasARoundTripRow(t *testing.T) {
	t.Parallel()
	want := map[string][]string{
		apitest.SingleAskRoute: {""}, v2AskRoute: {"", "include=thread"},
		apitest.IssueAsksRoute: {"", "thread=1", activityForm}, apitest.V2IssueAsksRoute: {"", "include=thread"}, v2AskThreadsRoute: {"include=thread"},
		apitest.MyRepliesRoute: {"", "limit=50", "kind=reply,agent&limit=50"}, myThreadsRoute: {"", "kind=reply,agent"},
		openAsksRoute:       {"project=RINB", "author_session=session-0123456789abcdef"},
		apitest.V2AsksRoute: {"project=RINB&state=open&include=thread", "project=RINB&state=open&include=thread&waiting_on=me", oldestAsksForm},
		apitest.InboxRoute:  {"", "assignee=me", "project=RINB", "project=RDOC"}, apitest.V1CommentRoute: {""}, apitest.V2CommentRoute: {"", "include=blocks"},
	}
	declared := map[string]bool{}
	for _, route := range api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}})) {
		declared[route.Method+" "+route.Pattern] = true
	}
	seen := map[string]bool{}
	for _, row := range roundTripRoutes {
		if !declared[row.method+" "+row.pattern] {
			t.Errorf("no route declares %s %s", row.method, row.pattern)
		}
		query, err := url.ParseQuery(row.query)
		if err != nil {
			t.Errorf("%s: %v", row.label(), err)
		}
		key := row.method + " " + row.pattern + "?" + query.Encode()
		if seen[key] {
			t.Errorf("duplicate round-trip row: %s", row.label())
		}
		seen[key] = true
		if row.gates != (row.method == http.MethodGet && slices.Contains(want[row.pattern], row.query)) {
			t.Errorf("%s: gates fixed round trips = %t, disagrees with the required route list", row.label(), row.gates)
		}
	}
	for pattern, forms := range want {
		for _, form := range forms {
			query, _ := url.ParseQuery(form)
			if !seen[http.MethodGet+" "+pattern+"?"+query.Encode()] {
				t.Errorf("no round-trip row for GET %s?%s", pattern, form)
			}
		}
	}
}

=======
>>>>>>> origin/main
type readExchange struct {
	connection             int
	kind                   string
	ran, prepared, refused []string
	closes                 int
}

func (x readExchange) String() string {
	return fmt.Sprintf("%d:%s ran=%v prepared=%v refused=%v closes=%d", x.connection, x.kind, x.ran, x.prepared, x.refused, x.closes)
}

type readMeasurement struct {
	exchanges                               []readExchange
	stages                                  []apitest.ReadStage
	stageConnections                        []int
	executing, preparing, describing, other int
	statements                              int
	documents, documentPreparing            int
}

type readCounts struct {
	exchanges  [4]int
	statements int
}

func (c readCounts) roundTrips() int {
	return c.exchanges[0] + c.exchanges[1] + c.exchanges[2] + c.exchanges[3]
}

func (m readMeasurement) Counts() readCounts {
	return readCounts{[4]int{m.executing, m.preparing, m.describing, m.other}, m.statements}
}

func measureRead(t *testing.T, names map[string]string, descriptions map[string]bool, read apitest.SentRead) readMeasurement {
	t.Helper()
	var result readMeasurement
	for _, trip := range read.Documents {
		switch {
		case len(trip.Statements) == 1 && (trip.Statements[0].SQL == storetest.PoolPing || trip.Statements[0].ConnectHook()):
		case len(trip.Statements) != 0:
			result.documents++
		case len(trip.Prepared) != 0:
			result.documentPreparing++
		}
	}
	name := func(sql string) string {
		if known := names[sql]; known != "" {
			return known
		}
		compact := strings.Join(strings.Fields(sql), " ")
		compact = compact[:min(len(compact), 160)]
		t.Errorf("unnamed SQL: %q", compact)
		return "unknown(" + compact + ")"
	}
	for _, trip := range read.Trips {
		x := readExchange{connection: trip.Connection, kind: string(trip.Kind), closes: trip.Closes}
		result.statements += len(trip.Statements)
		var stage apitest.ReadStage
		for _, statement := range trip.Statements {
			label := name(statement.SQL)
			stage = append(stage, label)
			if statement.Failed {
				if label != "routeRosterQuery" || statement.Code != pgerrcode.UndefinedTable {
					t.Errorf("%s failed with SQLSTATE %s", label, statement.Code)
				}
				label += "!" + statement.Code
			}
			x.ran = append(x.ran, label)
		}
		described := len(trip.Prepared) > 0
		for _, sql := range trip.Prepared {
			described = described && descriptions[sql]
			x.prepared = append(x.prepared, name(sql))
		}
		for _, refusal := range trip.Refused {
			label := name(refusal.SQL)
			x.refused = append(x.refused, label+"!"+string(refusal.Phase)+":"+refusal.Code)
			if label != "routeRosterQuery" || refusal.Code != pgerrcode.UndefinedTable {
				t.Errorf("unexpected statement refusal: %s", x.refused[len(x.refused)-1])
			}
			stage = append(stage, label)
		}
		switch {
		case len(trip.Statements) != 0:
			x.kind = "execute/" + x.kind
			result.executing++
		case described:
			x.kind = "describe/" + x.kind
			result.describing++
		case len(trip.Prepared) != 0:
			x.kind = "prepare/" + x.kind
			result.preparing++
		default:
			result.other++
		}
		if len(stage) > 0 {
			result.stages = append(result.stages, stage)
			result.stageConnections = append(result.stageConnections, trip.Connection)
		}
		result.exchanges = append(result.exchanges, x)
	}
	return result
}

func requireReadStages(t *testing.T, read readMeasurement, want []apitest.ReadStage) {
	t.Helper()
	if !slices.EqualFunc(read.stages, want, apitest.SameReadStage) {
		t.Errorf("stage statements = %v, want %v; exchanges: %v", read.stages, want, read.exchanges)
	}
	requirePreparationPrecedesExecution(t, read)
}

func requirePreparationPrecedesExecution(t *testing.T, read readMeasurement) {
	t.Helper()
	for index, x := range read.exchanges {
		switch {
		case strings.HasPrefix(x.kind, "execute/"):
			continue
		case strings.HasPrefix(x.kind, "prepare/"), strings.HasPrefix(x.kind, "describe/"):
			if index+1 < len(read.exchanges) {
				next := read.exchanges[index+1]
				if next.connection == x.connection && strings.HasPrefix(next.kind, "execute/") &&
					slices.IndexFunc(x.prepared, func(sql string) bool {
						return !slices.ContainsFunc(next.ran, func(ran string) bool { return strings.SplitN(ran, "!", 2)[0] == sql })
					}) == -1 {
					continue
				}
			}
		}
		t.Errorf("exchange %d has no executing exchange for its stage on the same connection: %v", index+1, read.exchanges)
	}
}

// refusesACut reports a read of /api/v2, which declares no as_of: it refuses a cut as it refuses any
// query key it does not declare, before it reads a row.
func (r roundTripRoute) refusesACut() bool { return strings.HasPrefix(r.pattern, "/api/v2/") }

func (r roundTripRoute) atCut() (status int, code string, stages []apitest.ReadStage) {
	pastOnV2 := r.pattern == v2AskRoute || r.pattern == apitest.V2IssueAsksRoute || r.pattern == v2ArtifactAsksRoute || r.pattern == apitest.V2AsksRoute || r.pattern == apitest.V2CommentRoute
	switch {
<<<<<<< refs/keep/pr19050
	case r.pattern == apitest.V2CommentRoute && r.query == "include=blocks":
		stages = slices.Concat([]apitest.ReadStage{{apitest.ClockRead}}, apitest.SightGateStages)
		for _, stage := range commentGuardStages {
			stages = append(stages, apitest.ReadStage{apitest.BeginRead}, stage, apitest.ReadStage{apitest.RollbackRead})
		}
		return http.StatusBadRequest, "AS_OF_NOT_SERVED", stages
	case strings.HasPrefix(r.pattern, "/api/v2/") && !pastOnV2:
		return http.StatusBadRequest, "QUERY_KEY_UNKNOWN", nil
=======
>>>>>>> origin/main
	case r.pattern == apitest.MyRepliesRoute:
		return http.StatusBadRequest, "AS_OF_NOT_SERVED", nil
	case r.query == activityForm, r.pattern == apitest.V2AsksRoute && r.query != oldestAsksForm:
		return http.StatusBadRequest, "AS_OF_NOT_SERVED", slices.Concat([]apitest.ReadStage{{apitest.ClockRead}}, apitest.SightGateStages)
	}

	stages = make([]apitest.ReadStage, len(r.stages))
	for i, stage := range r.stages {
		for _, statement := range stage {
			switch statement {
			case "store.SaveStatementTimeout", "store.StatementTimeoutConfig", "refs.QueueAskBacklinkCounts",
				"store.RestoreStatementTimeout", "refs.AskPartRowsStatement", "asks.Rewordings", "store.LocalSettingSQL", "asks.SnapshotTime":
				continue
			case "inboxsql.GateOpenAsks":
				statement = "inboxsql.GateOpenAsksAtCut"
			}
			stages[i] = append(stages[i], statement)
		}
		if slices.Contains(stage, "scopedCommentSideTablesQuery") {
			stages[i] = append(stages[i], commentAbsenceStage...)
		}
	}
	askAbsences := apitest.ReadStage{"asof.AsksWordingUnknownStatement", "asof.AskAnchorBlocksNotGivenStatement"}
	switch r.pattern {
	case apitest.SingleAskRoute, v2AskRoute:
		stages[0] = append(stages[0], askAbsences...)
	case apitest.IssueAsksRoute, apitest.V2IssueAsksRoute, artifactAsksRoute, v2ArtifactAsksRoute, apitest.InboxRoute, apitest.V2AsksRoute:
		details := 1
		if r.pattern == artifactAsksRoute || r.pattern == apitest.InboxRoute || r.pattern == apitest.V2AsksRoute {
			details = 2
		}
		stages[details] = append(stages[details], askAbsences...)
	}
	return http.StatusOK, "", stages
}

func (r roundTripRoute) expected(when string) (stages []apitest.ReadStage, status int, code string) {
	if when == "cut" {
		status, code, stages = r.atCut()
		return stages, status, code
	}
	return slices.Concat(apitest.SightGateStages, r.stages), http.StatusOK, ""
}

func (r roundTripRoute) requireStages(t *testing.T, read readMeasurement, when string, status int, stages []apitest.ReadStage) {
	t.Helper()
	requireStagesBehind(t, read, when, status, apitest.SightGateStages, stages)
}

func requireStagesBehind(t *testing.T, read readMeasurement, when string, status int, gate, stages []apitest.ReadStage) {
	t.Helper()
	if when == "cut" && status == http.StatusOK {
		requireCutStages(t, read, gate, stages)
		return
	}
	requireReadStages(t, read, stages)
}

func requireCutStages(t *testing.T, read readMeasurement, gate, want []apitest.ReadStage) {
	t.Helper()
	requirePreparationPrecedesExecution(t, read)
	stages := read.stages
	if len(stages) == 0 || !apitest.SameReadStage(stages[0], apitest.ReadStage{apitest.ClockRead}) {
		t.Errorf("cut gate did not read the clock first: %v", read.exchanges)
		return
	}
	at := 1
	for _, stage := range gate {
		if at >= len(stages) || !apitest.SameReadStage(stages[at], stage) {
			t.Errorf("want the sight gate's stage %v at exchange %d: %v", stage, at+1, read.exchanges)
			return
		}
		at++
	}
	snapshot := -1
	for _, stage := range want {
		opens := apitest.SameReadStage(stage, apitest.ReadStage{apitest.BeginSnapshot})
		sent := []apitest.ReadStage{stage}
		if snapshot < 0 && !opens && !apitest.SameReadStage(stage, apitest.SeenAgentsStage) {
			sent = []apitest.ReadStage{{apitest.BeginRead}, stage, {apitest.RollbackRead}}
		}
		end := at + len(sent)
		if end > len(stages) || !slices.EqualFunc(stages[at:end], sent, apitest.SameReadStage) {
			t.Errorf("want %v in one read-only transaction at exchange %d: %v", sent, at+1, read.exchanges)
			return
		}
		first := at
		if snapshot >= 0 {
			first = snapshot
		}
		for index := at; index < end; index++ {
			if read.stageConnections[index] != read.stageConnections[first] {
				t.Errorf("cut stage moved connections before its transaction ended: %v", read.exchanges)
			}
		}
		if opens {
			snapshot = at
		} else if apitest.SameReadStage(stage, apitest.ReadStage{apitest.CommitRead}) {
			snapshot = -1
		}
		at = end
	}
	if at != len(stages) {
		t.Errorf("cut sent extra exchanges after its last stage: %v", read.exchanges)
	}
}

func roundTripTable(t *testing.T, atCut bool) *strings.Builder {
	t.Helper()
	table := new(strings.Builder)
	when := "present"
	if atCut {
		when = "cut"
	}
	const heading = "| route and form | when | n | read | status | executing | prepare-only | describe | other | statements | exchanges | document store | document store, prepare-only |\n" +
		"| --- | --- | ---: | --- | --- | ---: | ---: | ---: | ---: | ---: | --- | ---: | ---: |\n"
	testcleanup.Add(t, func() {
		path := os.Getenv("ROUND_TRIP_REPORT")
		if path == "" {
			t.Logf("round trips at the %s:\n%s%s", when, heading, table.String())
			return
		}
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if err != nil {
			t.Errorf("open round-trip report: %v", err)
			return
		}
		info, statErr := file.Stat()
		var writeErr error
		if statErr == nil && info.Size() == 0 {
			_, writeErr = file.WriteString(heading)
		}
		if statErr == nil && writeErr == nil {
			_, writeErr = file.WriteString(table.String())
		}
		writeErr = errors.Join(statErr, writeErr)
		if err := errors.Join(writeErr, file.Close()); err != nil {
			t.Errorf("write round-trip report: %v", err)
		}
	})
	return table
}

func reportRead(table *strings.Builder, label string, n int, when, read string, status int, code string, m readMeasurement) {
	statusText := fmt.Sprint(status)
	if code != "" {
		statusText += " " + code
	}
	wire := make([]string, len(m.exchanges))
	for i, exchange := range m.exchanges {
		wire[i] = exchange.String()
	}
	fmt.Fprintf(table, "| %s | %s | %d | %s | %s | %d | %d | %d | %d | %d | %s | %d | %d |\n", label, when, n, read,
		statusText, m.executing, m.preparing, m.describing, m.other, m.statements, strings.ReplaceAll(strings.Join(wire, "; "), "|", "\\|"),
		m.documents, m.documentPreparing)
}

func runRoundTripRow(t *testing.T, rig testserver.ReadWireRig, table *strings.Builder, row roundTripRoute, target string, n int,
	when string, names map[string]string, descriptions map[string]bool, counts map[string]readCounts) {
	t.Helper()
	stages, status, code := row.expected(when)
	runRoundTripRead(t, rig, table, row, row.label(), apitest.SightGateStages, stages, status, code, target, n, when, names, descriptions, counts)
}

func runRoundTripRead(t *testing.T, rig testserver.ReadWireRig, table *strings.Builder, row roundTripRoute, label string,
	gate, stages []apitest.ReadStage, status int, code, target string, n int, when string, names map[string]string,
	descriptions map[string]bool, counts map[string]readCounts) {
	t.Helper()
	held := rig.Acquire(t)
	defer func() { held.Release() }()
	seen := map[int]bool{}
	for lap := range 2 {
		for lane := range 2 {
			pass := fmt.Sprintf("%d.%d", lap+1, lane+1)
			response, read := rig.Request(t, target, false)
			m := measureRead(t, names, descriptions, read)
			gotCode := reportReadResponse(t, table, label, n, when, pass, response, m, status, code)
			requireRoundTripListed(t, row, n, response)
			if len(read.Trips) != 0 {
				seen[read.Trips[0].Connection] = true
			}
			requireStagesBehind(t, m, when, status, gate, stages)
			if when == "present" && len(read.Unprepared) != 0 {
				t.Errorf("read %s ran texts that its connection had not prepared: %q", pass, read.Unprepared)
			}
			if rig.ReadsDocuments {
				if pass == "1.1" && m.documents == 0 {
					t.Error("the server's first read of the document sent nothing on the document store's pool")
				}
				compareRoundTripSizes(t, counts, fmt.Sprintf("%s (document store, read %s)", label, pass), n, readMeasurement{executing: m.documents})
			}
			if lap == 1 {
				compareRoundTripSizes(t, counts, fmt.Sprintf("%s (connection %d)", label, lane+1), n, m)
				requireDetailReadIDs(t, row, n, when, rig.AnchoredRoot, read.Trips, names)
				if m.preparing != 0 || m.describing != 0 {
					t.Errorf("warm read still prepared or described SQL: %v", m.exchanges)
				}
				if row.pattern == apitest.InboxRoute && row.query == "project=RINB" && gotCode == "" {
					requireInboxDeliveryIDs(t, read.Trips, names, 2*n)
				}
			}
			next := rig.Acquire(t)
			held.Release()
			held = next
		}
	}
	if len(seen) != 2 && (status == http.StatusOK || len(stages) != 0) {
		t.Errorf("read used %d request connections, want both", len(seen))
	}
}

func requireRoundTripListed(t *testing.T, row roundTripRoute, n int, response *httptest.ResponseRecorder) {
	t.Helper()
	if row.pattern != apitest.V2AsksRoute || response.Code != http.StatusOK {
		return
	}
	listed := apitest.DecodeBody[core.PageForTest[json.RawMessage]](t, response)
	if listed.Total != n || listed.Limit < 1 || len(listed.Items) != min(n, listed.Limit) || n > 1 && listed.Limit >= n {
		t.Errorf("%s listed %d of %d asks under the limit %d, want all %d eligible asks, as many of them as the limit holds, and a limit that cuts a list of more than one", row.label(), len(listed.Items), listed.Total, listed.Limit, n)
		return
	}
	t.Logf("%s listed %d of %d asks under the limit %d", row.label(), len(listed.Items), listed.Total, listed.Limit)
}

func reportReadResponse(t *testing.T, table *strings.Builder, label string, n int, when, pass string,
	response *httptest.ResponseRecorder, result readMeasurement, status int, code string) string {
	t.Helper()
	gotCode := ""
	if response.Code >= 400 {
		gotCode = apitest.GateRefusalOf(response).Code
	}
	reportRead(table, label, n, when, pass, response.Code, gotCode, result)
	if response.Code != status || (code != "" && code != gotCode) {
		body := response.Body.String()
		t.Errorf("answer = %d %s (%s), want %d %s; exchanges: %v", response.Code, gotCode, body[:min(len(body), 500)], status, code, result.exchanges)
	}
	return gotCode
}

func compareRoundTripSizes(t *testing.T, counts map[string]readCounts, label string, n int, m readMeasurement) {
	t.Helper()
	if n == 1 {
		counts[label] = m.Counts()
	} else if small, ok := counts[label]; !ok || small != m.Counts() {
		got := m.Counts()
		t.Errorf("%s: n=%d sent %d round trips and %d statements, want n=1: %d round trips and %d statements (recorded %t); exchanges: %v",
			label, n, got.roundTrips(), got.statements, small.roundTrips(), small.statements, ok, m.exchanges)
	}
}

func requireDetailReadIDs(t *testing.T, route roundTripRoute, n int, when string, anchoredRoot bool, trips []storetest.RoundTrip, names map[string]string) {
	t.Helper()
	wantIDs := map[string]bool{}
	switch {
	case when == "cut" && (route.pattern == apitest.SingleAskRoute || route.pattern == apitest.V1CommentRoute):
		for _, statement := range commentAbsenceStage {
			wantIDs[statement] = n > 1 && !anchoredRoot
		}
		if anchoredRoot {
			wantIDs["asof.CommentAnchorsOrphanedNotGivenStatement"] = route.pattern == apitest.V1CommentRoute
		}
	case when == "present" && (route.pattern == apitest.MyRepliesRoute || route.pattern == myThreadsRoute) &&
		strings.Contains(route.query, "kind=reply,agent") && !strings.Contains(route.query, "offset="):
		wantIDs["inboxsql.MyReplyAnswers"] = true
		wantIDs["resolveSessionTitlesQuery"] = n > 1
	default:
		return
	}
	for _, trip := range trips {
		for _, statement := range trip.Statements {
			name := names[statement.SQL]
			want, check := wantIDs[name]
			if !check {
				continue
			}
			ids, decoded := statement.Strings(0)
			hasIDs := len(ids) != 0
			if !decoded && name == "resolveSessionTitlesQuery" {
				value, nonnull := statement.Text(0)
				decoded = nonnull && strings.HasPrefix(value, "{")
				hasIDs = value != "{}"
			}
			if !decoded || hasIDs != want {
				t.Errorf("%s bound IDs: nonempty=%t, decoded=%t, want nonempty=%t", name, hasIDs, decoded, want)
			}
			if !want && statement.Rows != 0 {
				t.Errorf("%s returned %d rows for an empty ID list", name, statement.Rows)
			}
		}
	}
}

func requireInboxDeliveryIDs(t *testing.T, trips []storetest.RoundTrip, names map[string]string, want int) {
	t.Helper()
	count := 0
	for _, trip := range trips {
		for _, statement := range trip.Statements {
			if names[statement.SQL] != "scopedCommentSideTablesQuery" {
				continue
			}
			ids, ok := statement.Strings(0)
			if !ok || len(ids) != want {
				t.Errorf("Inbox deliveries bound %d reply IDs (decoded %t), want %d", len(ids), ok, want)
			}
			count++
		}
	}
	if count != 1 {
		t.Errorf("Inbox read sent %d deliveries statements, want 1", count)
	}
}
