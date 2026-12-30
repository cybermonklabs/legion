//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestZZProbeEveryReadOfAPlanTasksText(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	hidden, seen := newDependencyPlanIssue(t, tour, "work"), newDependencyPlanIssue(t, tour, "work")
	waiter := newDependencyPlanIssue(t, tour, "join")
	h, v := hidden.need("work"), seen.need("work")
	wantStatus(t, "select", tour.serve(waiter.selection(t, uuid.NewString(), 2, graphTask("join", h, v))), http.StatusOK)
	task := func(id, body string) string {
		return ":::plan_task{#" + id + " needs=\"" + h + " " + v + "\" role=\"implementer\"}\n" + body + "\n:::\n"
	}
	plan := func(word string) string {
		return strings.Join([]string{
			task("join", "Join both inputs "+word+"."),
			task("deadbeef01", "Take the first zebra."), task("deadbeef02", "Take the second zebra."),
			"> " + strings.ReplaceAll(strings.TrimSpace(task("quoted", "Quote both giraffes.")), "\n", "\n> ") + "\n",
			"::::callout{#around kind=\"note\" title=\"Around\"}\nRead this first.\n\n" + task("nested", "Nest both lions.") + "::::\n",
			"::::decision{#choice}\nKeep the order of the walruses.\n\n" + task("decided", "Decide both walruses.") + "::::\n",
			task("citing", "Cites dispatch://"+seen.issue.Key+" in its words about otters."),
		}, "\n")
	}
	doc := createIssueDocument(t, tour.handler, waiter.issue.Key, "plan.md", plan("early"))
	settleServed(t, tour.served)
	if again := createIssueDocument(t, tour.handler, waiter.issue.Key, "plan.md", plan("late")); again.ID != doc.ID {
		t.Fatalf("plan.md is %s, then %s", doc.ID, again.ID)
	}
	settleServed(t, tour.served)
	issue := tourIssue{Key: waiter.issue.Key, Document: doc.ID}
	block := func(id string) string { return "dispatch://" + waiter.issue.Key + "/artifact/plan-md#b-" + id }
	comment := createReferenceAPIComment(t, tour.handler, waiter.issue.Key, "See "+block("join")+" and "+block("quoted")+".")
	createReferenceAPIComment(t, tour.handler, seen.issue.Key, "From elsewhere, see "+block("join")+".")
	anchored := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/artifacts/"+doc.ID+"/comments", map[string]any{
		"body": "On the join.", "anchor": map[string]any{"artifact": "plan-md", "quote": "Join both inputs late"},
	}, "alice")
	t.Logf("PROBE anchored comment: %d %.900s", anchored.Code, anchored.Body.String())
	ask := createReferenceAPIAsk(t, tour.handler, waiter.issue.Key, "Is "+block("join")+" right?")
	documentAsk := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/artifacts/"+doc.ID+"/asks", map[string]any{
		"question": "Which way?", "anchor": map[string]any{"artifact": "plan-md", "quote": "Quote both giraffes"},
	}, "alice")
	t.Logf("PROBE anchored ask: %d %.900s", documentAsk.Code, documentAsk.Body.String())
	message := tour.targetedMessage(t, issue)
	for _, id := range []string{"join", "quoted", "around"} {
		stated := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+waiter.issue.Key+"/nodes/"+
			url.PathEscape(qmArtifactRefKey(t, tour.database, doc.ID)+"#"+id)+"/state", map[string]any{"state": "proposed"}, "alice")
		t.Logf("PROBE propose %s: %d %.300s", id, stated.Code, stated.Body.String())
	}
	settleServed(t, tour.served)
	awaitBackgroundWrites(t, tour.served)
	makeDependencyNoticeProjectPrivate(t, tour, legionProjectOf(hidden.issue.Key))
	of := projectFixture{key: legionProjectOf(waiter.issue.Key), issue: waiter.issue.Key, document: doc.ID,
		ask: ask.ID, comment: comment.ID, message: message, result: "x"}
	f := &sightFixture{rig: sightTourRig(tour), seen: of, walkValues: map[string]string{}, seenValues: map[string]string{}}
	markers := []string{hidden.issue.Key}
	try := func(name string, call sightCall, trees string) {
		get := func(login string) *httptest.ResponseRecorder {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			request := newDispatchRequest(t, http.MethodGet, call.target, nil, login).WithContext(ctx)
			request.Header.Set(displayTreesHeader, trees)
			response := httptest.NewRecorder()
			tour.handler.ServeHTTP(response, request)
			return response
		}
		alice, bob := get("alice"), get("bob")
		aliceFields, bobFields := leakedFields(alice.Body.String(), markers, call), leakedFields(bob.Body.String(), markers, call)
		if len(aliceFields)+len(bobFields) == 0 && alice.Code == bob.Code {
			return
		}
		verdict := "clean"
		if len(bobFields) > 0 {
			verdict = "LEAK"
		}
		if bob.Code >= 500 {
			verdict = "FAILS"
		}
		t.Logf("PROBE %s trees=%s %s %s: alice %d %v; bob %d %v", verdict, trees, name, call.target, alice.Code, aliceFields, bob.Code, bobFields)
	}
	walked := 0
	for _, route := range tour.served.routes() {
		if route.Method != http.MethodGet || strings.Contains(route.Pattern, "~test") || strings.Contains(route.Pattern, "/_test") {
			continue
		}
		walked++
		for _, call := range f.calls(route, of) {
			for _, trees := range []string{"0", "1"} {
				try(route.Pattern, call, trees)
			}
		}
	}
	t.Logf("PROBE walked %d reads", walked)
	q := url.QueryEscape
	refKey := qmArtifactRefKey(t, tour.database, doc.ID)
	var paths []string
	for _, id := range []string{"join", "quoted", "around", "nested", "choice", "decided", "citing", "deadbeef", "deadbeef0"} {
		for _, version := range []string{"/api/v1", "/api/v2"} {
			paths = append(paths, version+"/references?to="+q(block(id)), version+"/references?from="+q(block(id)),
				version+"/references?to="+q(block(id)+"@v1"), version+"/reference-targets?ref="+q(block(id)),
				version+"/reference-targets?ref="+q(block(id)+"@v1"))
		}
		paths = append(paths, "/api/v1/references?view=node&to="+q(block(id)), "/api/v1/references?view=node&to="+q(block(id)+"@v1"),
			"/api/v2/issues/"+of.issue+"/tree?branch="+q(refKey+"#"+id))
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, to := range []string{v, "dispatch://" + seen.issue.Key, "dispatch://" + of.issue, "dispatch://" + of.issue + "/artifact/plan-md", "dispatch://" + seen.issue.Key + "/spec"} {
			paths = append(paths, version+"/references?to="+q(to), version+"/references?from="+q(to))
		}
		for _, text := range []string{"inputs", "zebra", "giraffes", "lions", "walruses", "otters", "implementer", "both inputs late"} {
			paths = append(paths, version+"/search?q="+q(text), version+"/search-results?q="+q(text), version+"/search/results?q="+q(text),
				version+"/projects/"+of.key+"/related?title="+q(text)+"&text="+q("Join both inputs and quote both giraffes"),
				version+"/projects/"+of.key+"/related?title="+q("Take the zebra")+"&text="+q(text))
		}
		for _, number := range []string{"1", "2"} {
			paths = append(paths, version+"/artifacts/"+of.document+"/versions/"+number, version+"/artifacts/"+of.document+"/versions/"+number+"?blocks=true",
				version+"/artifacts/"+of.document+"/versions/"+number+"?blocks=true&task-identities=true",
				version+"/artifacts/"+of.document+"/versions/"+number+"?download=true")
		}
		paths = append(paths, version+"/artifacts/"+of.document+"/text?blocks=true", version+"/artifacts/"+of.document+"/changes?version_from=1&version_to=2",
			version+"/artifacts/"+of.document+"/blocks", version+"/artifacts/"+of.document+"/blocks/join", version+"/artifacts/"+of.document+"/blocks/quoted",
			version+"/artifacts/"+of.document+"/blocks/join/history", version+"/issues/"+of.issue+"/proposed", version+"/issues/"+of.issue+"/decisions",
			version+"/issues/"+of.issue+"/context", version+"/issues/"+of.issue+"/events?limit=200", version+"/events?limit=200",
			version+"/asks/"+of.ask, version+"/asks?source="+q("artifact:"+of.document))
	}
	served := map[string]bool{}
	for _, path := range paths {
		for _, trees := range []string{"0", "1"} {
			try("custom", sightCall{target: path}, trees)
		}
		served[path] = true
	}
	var columns []struct {
		Table, Column string
		Rows          int
	}
	rows, err := tour.database.Pool.Query(t.Context(), `select c.table_name, c.column_name from information_schema.columns c
		join information_schema.tables b on b.table_schema=c.table_schema and b.table_name=c.table_name and b.table_type='BASE TABLE'
		where c.table_schema='public' and c.data_type in ('text','jsonb','json','character varying','ARRAY') order by 1,2`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var table, column string
		if err := rows.Scan(&table, &column); err != nil {
			t.Fatal(err)
		}
		columns = append(columns, struct {
			Table, Column string
			Rows          int
		}{Table: table, Column: column})
	}
	rows.Close()
	for _, column := range columns {
		if err := tour.database.Pool.QueryRow(t.Context(), `select count(*) from "`+column.Table+`" where "`+column.Column+`"::text like '%plan_task{%' || $1 || '%'`,
			h).Scan(&column.Rows); err != nil {
			t.Logf("PROBE count %s.%s: %v", column.Table, column.Column, err)
			continue
		}
		if column.Rows > 0 {
			encoded, _ := json.Marshal(column)
			t.Logf("PROBE stored plan task text: %s", encoded)
		}
	}
}
