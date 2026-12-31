//go:build testhooks

package plain_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/benchtime"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

const adviceCountCaller = "session-caller"

var adviceCountActors = map[string]string{
	"caller": `{"kind":"session","id":"` + adviceCountCaller + `"}`,
	"other":  `{"kind":"session","id":"session-other"}`,
	"person": `{"kind":"user","id":"alice"}`,
	"system": `{"kind":"system","id":"dispatch"}`,
}

type adviceCountEvent struct{ actor, kind string }

func adviceCountRun(n int, actor, kind string) []adviceCountEvent {
	return slices.Repeat([]adviceCountEvent{{actor, kind}}, n)
}

func adviceCountWant(events []adviceCountEvent) int {
	count := 0
	for _, event := range events {
		switch {
		case event.actor == "person":
			count = 0
		case event.actor == "caller" && slices.Contains(core.SessionWriteTypesForTest, event.kind):
			count++
		}
	}
	return min(count, contracts.SessionWritesSinceHumanMax)
}

func adviceCountRows(key string, events []adviceCountEvent, start time.Time) [][]any {
	rows := make([][]any, 0, len(events))
	actorColumn := slices.Index(apitest.SeededEventColumns, "actor")
	for index, event := range events {
		at := start.Add(time.Duration(index) * time.Minute)
		row := apitest.SeededEvent(key, index+1, event.kind, `{"seeded":true}`, at)
		row[actorColumn] = adviceCountActors[event.actor]
		rows = append(rows, row)
	}
	return rows
}

type adviceCountShape struct {
	name   string
	events []adviceCountEvent
}

func adviceCountShapes() []adviceCountShape {
	cap := contracts.SessionWritesSinceHumanMax
	uncounted := slices.Concat(
		adviceCountRun(2, "caller", "artifact.version"),
		adviceCountRun(1, "caller", "issue.updated"),
		adviceCountRun(1, "caller", "comment.resolved"),
		adviceCountRun(3, "other", "comment.created"),
		adviceCountRun(1, "other", "ask.opened"),
		adviceCountRun(2, "system", "message.created"),
	)
	return []adviceCountShape{
		{"a person's event first", slices.Concat(
			adviceCountRun(1, "person", "comment.created"),
			adviceCountRun(2, "caller", "comment.created"), uncounted,
			adviceCountRun(2, "caller", "message.created"), adviceCountRun(1, "caller", "ask.opened"),
		)},
		{"a person's event last", slices.Concat(
			adviceCountRun(3, "caller", "comment.created"), uncounted, adviceCountRun(1, "person", "issue.updated"),
		)},
		{"a person's event between the session's writes", slices.Concat(
			adviceCountRun(3, "caller", "message.created"), adviceCountRun(1, "person", "artifact.version"),
			uncounted, adviceCountRun(4, "caller", "comment.created"),
		)},
		{"no person's event", slices.Concat(
			adviceCountRun(4, "caller", "comment.created"), uncounted, adviceCountRun(3, "caller", "ask.opened"),
		)},
		{"another session's writes and uncounted types alone", uncounted},
		{"a person's events alone", adviceCountRun(3, "person", "comment.created")},
		{"one write below the cap", adviceCountRun(cap-1, "caller", "comment.created")},
		{"the cap", slices.Concat(uncounted, adviceCountRun(cap, "caller", "message.created"))},
		{"past the cap", slices.Concat(adviceCountRun(cap+25, "caller", "comment.created"), uncounted)},
		{"past the cap before a person's event", slices.Concat(
			adviceCountRun(cap+10, "caller", "comment.created"), adviceCountRun(1, "person", "comment.created"),
			adviceCountRun(3, "caller", "ask.opened"),
		)},
		{"past the cap after a person's event", slices.Concat(
			adviceCountRun(2, "caller", "comment.created"), adviceCountRun(1, "person", "message.created"),
			adviceCountRun(cap+5, "caller", "ask.opened"),
		)},
	}
}

func adviceCountArguments(key string) []any { return []any{key, adviceCountCaller} }

func TestSessionWritesSinceHumanAnswersEveryShapeUpToItsCap(t *testing.T) {
	t.Parallel()
	_, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()
	base := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	shapes := adviceCountShapes()
	const project = "ACOUNT"
	var issues, rows [][]any
	keys := make([]string, 0, len(shapes))
	for index, shape := range shapes {
		key := apitest.SeededIssueKey(project, index+1)
		keys = append(keys, key)
		issueRows := adviceCountRows(key, shape.events, base.Add(time.Duration(index)*24*time.Hour))
		issues = append(issues, apitest.SeededIssueRow{
			Key: key, Project: project, Number: index + 1, Title: shape.name, Status: "in_progress",
			Rank: apitest.SeededRank(index + 1), At: base, LastSeq: len(issueRows),
		}.Values())
		rows = append(rows, issueRows...)
	}
	elsewhere := apitest.SeededIssueKey(project, len(shapes)+1)
	issues = append(issues, apitest.SeededIssueRow{
		Key: elsewhere, Project: project, Number: len(shapes) + 1, Title: "A person's comment elsewhere", Status: "todo",
		Rank: apitest.SeededRank(len(shapes) + 1), At: base, LastSeq: 1,
	}.Values())
	rows = append(rows, adviceCountRows(elsewhere, adviceCountRun(1, "person", "comment.created"), base.Add(365*24*time.Hour))...)
	apitest.CopySeededRows(t, database, "projects", apitest.SeededProjectColumns, [][]any{apitest.SeededProject(project, len(issues), base)})
	apitest.CopySeededRows(t, database, "issues", apitest.SeededIssueColumns, issues)
	apitest.CopySeededRows(t, database, "events", apitest.SeededEventColumns, rows)

	for index, shape := range shapes {
		var got int
		if err := database.Pool.QueryRow(ctx, core.SessionWritesSinceHumanQueryForTest, adviceCountArguments(keys[index])...).Scan(&got); err != nil {
			t.Fatalf("the count on %s (%s): %v", keys[index], shape.name, err)
		}
		if want := adviceCountWant(shape.events); got != want {
			t.Errorf("the count answers %d on %s (%s), want %d", got, keys[index], shape.name, want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestWriteAdviceCountsSessionWritesUpToTheCap(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held(), Settle: apitest.PastTheRun})
	apitest.CreateAdviceProject(t, handler, "ACAP")
	spec := "# Cap\n"
	issue := testserver.CreateAdviceIssue(t, handler, "ACAP", "Writes up to the cap", &spec)
	post := func(body string) int {
		t.Helper()
		response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
			"body": body, "actor": apitest.AdviceSessionActor(adviceCountCaller),
		})
		return testserver.AdviceFromResponse(t, response.Code, response.Body.String()).SessionWritesSinceHuman
	}

	cap := contracts.SessionWritesSinceHumanMax
	seedAdviceHistory(t, database, issue.Key, adviceCountCaller, cap-2)
	if got := post("one below the cap"); got != cap-1 {
		t.Fatalf("the write after %d of the session's writes hears %d, want %d", cap-2, got, cap-1)
	}
	if got := post("at the cap"); got != cap {
		t.Fatalf("the write after %d of the session's writes hears %d, want the cap, %d", cap-1, got, cap)
	}
	if got := post("past the cap"); got != cap {
		t.Fatalf("the write after %d of the session's writes hears %d, want the cap, %d", cap, got, cap)
	}
}

func requireAdviceCountThroughItsIndexes(t testing.TB, plan json.RawMessage, subject string) {
	t.Helper()
	var read float64
	var reads []string
	for _, scan := range explaintest.ScanReads(t, plan) {
		if scan.Relation != "events" {
			continue
		}
		read += scan.RowsRead
		reads = append(reads, scan.String())
	}
	t.Logf("%s reads:\n  %s", subject, strings.Join(reads, "\n  "))
	if len(reads) == 0 {
		t.Errorf("%s reads no event, so its plan shows nothing of how it reads them:\n%s", subject, plan)
	} else if limit := float64(contracts.SessionWritesSinceHumanMax + 1); read > limit {
		t.Errorf("%s reads %.0f rows of events, want at most %.0f, the cap and the person's last event:\n%s", subject, read, limit, plan)
	}
}

func TestSessionWritesSinceHumanReadsThroughItsIndexes(t *testing.T) {
	t.Parallel()
	_, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()
	base := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	const project = "ACOST"
	var issues, rows [][]any
	addIssue := func(title string, events []adviceCountEvent) string {
		number := len(issues) + 1
		key := apitest.SeededIssueKey(project, number)
		issueRows := adviceCountRows(key, events, base.Add(time.Duration(number)*24*time.Hour))
		issues = append(issues, apitest.SeededIssueRow{
			Key: key, Project: project, Number: number, Title: title, Status: "in_progress",
			Rank: apitest.SeededRank(number), At: base, LastSeq: len(issueRows),
		}.Values())
		rows = append(rows, issueRows...)
		return key
	}
	busy := func(writes int) []adviceCountEvent {
		var events []adviceCountEvent
		for index := range writes {
			events = append(events, adviceCountEvent{"caller", core.SessionWriteTypesForTest[index%len(core.SessionWriteTypesForTest)]},
				adviceCountEvent{"other", "comment.created"}, adviceCountEvent{"caller", "artifact.version"})
		}
		return events
	}
	agentOnly := addIssue("Agent-only", busy(1000))
	personFirst := addIssue("A person's event first", slices.Concat(busy(1), adviceCountRun(1, "person", "comment.created"), busy(1000)))
	for index := range 30 {
		addIssue(fmt.Sprintf("Bystander %d", index), slices.Concat(
			adviceCountRun(40, "person", "comment.created"), busy(40), adviceCountRun(20, "person", "issue.updated")))
	}
	apitest.CopySeededRows(t, database, "projects", apitest.SeededProjectColumns, [][]any{apitest.SeededProject(project, len(issues), base)})
	apitest.CopySeededRows(t, database, "issues", apitest.SeededIssueColumns, issues)
	apitest.CopySeededRows(t, database, "events", apitest.SeededEventColumns, rows)
	apitest.SettleSpeedCorpus(t, database)

	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer connection.Release()
	for issueNumber, issue := range []string{agentOnly, personFirst} {
		arguments := adviceCountArguments(issue)
		parameters, literals := benchtime.PreparedArguments(t, "the count", arguments...)
		withSeqScansOff := []string{"set local enable_seqscan = off"}
		plans := []struct {
			name string
			plan json.RawMessage
		}{
			{"the generic plan", explaintest.AnalyzedGenericPlan(t, ctx, connection,
				fmt.Sprintf("advice_count_%d", issueNumber), core.SessionWritesSinceHumanQueryForTest, parameters, literals, withSeqScansOff...)},
			{"the plan for its values", explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, core.SessionWritesSinceHumanQueryForTest, withSeqScansOff, arguments...)},
			{"the plan for its values with the default settings", explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, core.SessionWritesSinceHumanQueryForTest, nil, arguments...)},
		}
		for _, plan := range plans {
			subject := fmt.Sprintf("the count on %s under %s", issue, plan.name)
			requireAdviceCountThroughItsIndexes(t, plan.plan, subject)
		}
	}
}
