//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type resolvedEventSeed struct {
	testserver.IssueNames
	r, c, g, m1, m1c, o, b, m0, m0c string
}

func seedResolvedEvents(t *testing.T, handler http.Handler, project, other string) resolvedEventSeed {
	t.Helper()
	apitest.CreateTestProject(t, handler, project, other)
	seed := resolvedEventSeed{IssueNames: testserver.IssueNames{}}
	file := func(name, in, parent string, priority *int) string {
		t.Helper()
		return testserver.FileNamed(t, handler, seed.IssueNames, name, in, parent, priority)
	}
	seed.r = file("R", project, "", new(2))
	seed.c = file("C", project, seed.r, nil)
	seed.g = file("G", project, seed.c, nil)
	seed.m1 = file("M1", project, seed.r, new(1))
	seed.m1c = file("M1c", project, seed.m1, nil)
	seed.o = file("O", other, seed.r, nil)
	seed.b = file("B", project, "", new(1))
	seed.m0 = file("M0", project, seed.b, new(0))
	seed.m0c = file("M0c", project, seed.m0, nil)
	return seed
}

// TestAWriteAppendsAQuietEventOnEachIssueWhoseResolvedPriorityItChanged (E1): on the event seed,
// with an issue Y (none) whose child Yc has none beside it, a person at a browser writes in turn:
// R's priority from 2 to 0; an own priority of 0 on C, then a clear of it; a move of Y under R; a
// clear of M0's own priority; a PATCH that sets no parent on Y; and B's status change to done with
// unlink_children. After each, the issues other than the written ones that gained an issue.updated
// naming only resolved_priority and priority_from are exactly, with its changed: C, G and O, 0 from
// R, [resolved_priority]; G, 0 from C, [priority_from]; G, 0 from R, [priority_from]; and, naming
// both fields, Yc, 0 from R; M0c, 1 from B; Yc, none; M0c, none. M1 and M1c gain none. A
// rule that appends an event only where resolved_priority moves fails the two rows of G; a detach
// that skips the walk under the issue it writes fails the last two. Each such event has the
// actor and the created_at of the written issue's own event, and carries the issue whole, and the
// written issue's own event carries both fields and names each that moved.
func TestAWriteAppendsAQuietEventOnEachIssueWhoseResolvedPriorityItChanged(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	seed := seedResolvedEvents(t, handler, "ACME", "OTHER")
	y := testserver.FileNamed(t, handler, seed.IssueNames, "Y", "ACME", "", nil)
	yc := testserver.FileNamed(t, handler, seed.IssueNames, "Yc", "ACME", y, nil)
	patch := func(key string, body map[string]any) func(*testing.T) *httptest.ResponseRecorder {
		return func(t *testing.T) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, body, "alice")
		}
	}
	resolvedOnly, fromOnly := []string{"resolved_priority"}, []string{"priority_from"}
	for _, step := range []struct {
		name    string
		send    func(*testing.T) *httptest.ResponseRecorder
		written []apitest.WrittenWant
		quiet   []apitest.ResolvedEventWant
	}{
		{
			name:    "R's priority from 2 to 0",
			send:    patch(seed.r, map[string]any{"priority": 0}),
			written: []apitest.WrittenWant{{Key: seed.r, Resolved: new(0), Moved: resolvedOnly}},
			quiet: []apitest.ResolvedEventWant{
				{Key: seed.c, Resolved: new(0), From: seed.r, Changed: resolvedOnly, Under: seed.r},
				{Key: seed.g, Resolved: new(0), From: seed.r, Changed: resolvedOnly, Under: seed.r},
				{Key: seed.o, Resolved: new(0), From: seed.r, Changed: resolvedOnly, Under: seed.r},
			},
		},
		{
			name:    "an own priority of 0 set on C",
			send:    patch(seed.c, map[string]any{"priority": 0}),
			written: []apitest.WrittenWant{{Key: seed.c, Resolved: new(0), Moved: fromOnly}},
			quiet:   []apitest.ResolvedEventWant{{Key: seed.g, Resolved: new(0), From: seed.c, Changed: fromOnly, Under: seed.c}},
		},
		{
			name:    "a clear of C's own priority",
			send:    patch(seed.c, map[string]any{"priority": nil}),
			written: []apitest.WrittenWant{{Key: seed.c, Resolved: new(0), From: seed.r, Moved: fromOnly}},
			quiet:   []apitest.ResolvedEventWant{{Key: seed.g, Resolved: new(0), From: seed.r, Changed: fromOnly, Under: seed.c}},
		},
		{
			name:    "a move of Y, whose child Yc has none, under R",
			send:    patch(y, map[string]any{"parent": seed.r}),
			written: []apitest.WrittenWant{{Key: y, Resolved: new(0), From: seed.r, Moved: apitest.ResolvedFields}},
			quiet:   []apitest.ResolvedEventWant{{Key: yc, Resolved: new(0), From: seed.r, Changed: apitest.ResolvedFields, Under: y}},
		},
		{
			name:    "a clear of M0's own priority",
			send:    patch(seed.m0, map[string]any{"priority": nil}),
			written: []apitest.WrittenWant{{Key: seed.m0, Resolved: new(1), From: seed.b, Moved: apitest.ResolvedFields}},
			quiet:   []apitest.ResolvedEventWant{{Key: seed.m0c, Resolved: new(1), From: seed.b, Changed: apitest.ResolvedFields, Under: seed.m0}},
		},
		{
			name:    "a PATCH that sets no parent on Y",
			send:    patch(y, map[string]any{"parent": nil}),
			written: []apitest.WrittenWant{{Key: y, Moved: apitest.ResolvedFields}},
			quiet:   []apitest.ResolvedEventWant{{Key: yc, Changed: apitest.ResolvedFields, Under: y}},
		},
		{
			name: "B's status change to done with unlink_children",
			send: func(t *testing.T) *httptest.ResponseRecorder {
				t.Helper()
				return apitest.DispatchRequest(t, handler, http.MethodPost, apitest.LegionStatusChangePath(seed.b), map[string]any{
					"status": "done", "unlink_children": true,
				}, "alice")
			},
			written: []apitest.WrittenWant{{Key: seed.b, Resolved: new(1)}, {Key: seed.m0, Moved: apitest.ResolvedFields}},
			quiet:   []apitest.ResolvedEventWant{{Key: seed.m0c, Changed: apitest.ResolvedFields, Under: seed.m0}},
		},
	} {
		t.Run(step.name, func(t *testing.T) {
			head := apitest.EventHead(t, database)
			apitest.RequireTaken(t, step.name, step.send(t), http.StatusOK)
			seed.RequireResolvedEvents(t, handler, database, head, step.written, step.quiet)
		})
	}
}

func issueLogHolds(t *testing.T, handler http.Handler, key string, id int64) bool {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, fmt.Sprintf("/api/v1/issues/%s/events?ids=%d", key, id), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/issues/%s/events?ids=%d: status=%d body=%s", key, id, response.Code, response.Body.String())
	}
	type logged struct {
		ID int64 `json:"id"`
	}
	return slices.ContainsFunc(apitest.DecodeBody[[]logged](t, response), func(event logged) bool { return event.ID == id })
}

// TestAResolvedPriorityEventWakesNoSession (E2): C's route names a session and another session
// claims C. Of the events of a person's write of R's priority from 2 to 0, each issue.updated it
// appends on C, G and O, naming only the resolved fields, is stored with notify false although a
// person wrote it; the outbox publishes it to neither the session that holds C's route nor C's
// claimant, and hands every envelope of it with quiet true; and C's, G's and O's event logs and
// the event feed carry it. A Quiet that answers false for such an event fails each of those but
// the logs. R's own issue.updated is not quiet.
func TestAResolvedPriorityEventWakesNoSession(t *testing.T) {
	t.Parallel()
	published := &apitest.RecordingOutboxPublisher{}
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{OutboxPublisher: published, Relay: true}, nil)
	seed := seedResolvedEvents(t, rig.Handler, "ACME", "OTHER")
	const routed, claimant = "ses-route-of-c", "ses-claimant-of-c"
	apitest.RequireTaken(t, "route C to a session", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+seed.c, map[string]any{
		"route": "session:" + routed,
	}, "alice"), http.StatusOK)
	apitest.RequireTaken(t, "a session's claim of C", apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+seed.c+"/claim", map[string]any{
		"actor": apitest.ClaimActorBody(claimant, "Implementer"),
	}), http.StatusOK)
	head := apitest.EventHead(t, rig.Database)
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	testserver.SubscribeEvents(t, client, "feed", &head)
	apitest.RequireTaken(t, "a person's write of R's priority to 0", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+seed.r, map[string]any{
		"priority": 0,
	}, "alice"), http.StatusOK)

	var own *apitest.ResolvedLogEvent
	quiet := map[string]apitest.ResolvedLogEvent{}
	for _, event := range apitest.ResolvedLogEventsAfter(t, rig.Database, head) {
		switch {
		case event.Key == seed.r:
			own = &event
		case event.Kind == "issue.updated" && apitest.NamesOnlyResolvedFields(event.Payload.Changed):
			quiet[event.Key] = event
		}
	}
	if own == nil {
		t.Fatalf("a person's write of R's priority to 0 appended no event on %s", seed.Name(seed.r))
	}

	testwait.UntilPolling(t, 10*time.Millisecond, "the outbox to publish every event of the write (the count still unpublished)", func() (int64, bool) {
		unpublished := apitest.CountRows(t, rig.Database, `select count(*) from events where id > $1 and published_at is null`, head)
		return unpublished, unpublished == 0
	})
	ownQuiet := published.QuietOf(t, own.Id)
	if len(ownQuiet) == 0 {
		t.Errorf("the outbox handed on no envelope of %s's own %s", seed.Name(seed.r), own.Kind)
	}
	for topic, isQuiet := range ownQuiet {
		if isQuiet {
			t.Errorf("%s's own %s, a person's write of its own priority, was handed on %s with quiet true, want false", seed.Name(seed.r), own.Kind, topic)
		}
	}

	carried := map[int64]bool{}
	var last int64
	for _, event := range quiet {
		last = max(last, event.Id)
	}
	if last > 0 {
		for range access.MaxLiveReplayForTest {
			_, event := testserver.NextEvent(t, client, "feed")
			carried[event.ID] = true
			if event.ID >= last {
				break
			}
		}
	}

	for _, key := range []string{seed.c, seed.g, seed.o} {
		event, appended := quiet[key]
		if !appended {
			t.Errorf("a person's write of R's priority to 0 appended no issue.updated naming only resolved_priority and priority_from on %s, which it moved from 2 to 0", seed.Name(key))
			continue
		}
		what := fmt.Sprintf("%s's issue.updated of R's write", seed.Name(key))
		if event.Notify {
			t.Errorf("%s is stored with notify true: a person wrote it, and it wakes nobody all the same", what)
		}
		destinations := apitest.PublishedDestinations(t, rig.Database, event.Id)
		for _, session := range []string{routed, claimant} {
			if slices.Contains(destinations, contracts.LegacyAgentSubject(session)) {
				t.Errorf("%s was published to %s's own topic (%v), the session that holds C's route or its claim, want neither", what, session, destinations)
			}
		}
		envelopes := published.QuietOf(t, event.Id)
		if len(envelopes) == 0 {
			t.Errorf("the outbox handed on no envelope of %s", what)
		}
		for topic, isQuiet := range envelopes {
			if !isQuiet {
				t.Errorf("%s was handed on %s with quiet false, want quiet true", what, topic)
			}
		}
		if !issueLogHolds(t, rig.Handler, key, event.Id) {
			t.Errorf("GET /api/v1/issues/%s/events does not carry %s (event %d)", key, what, event.Id)
		}
		if !carried[event.Id] {
			t.Errorf("the event feed does not carry %s (event %d)", what, event.Id)
		}
	}
}

var issueEventsWithTheIssue = []string{"issue.closed", "issue.created", "issue.updated"}

// TestEveryIssueEventThatCarriesTheIssueCarriesTheResolvedPriority (E3): issue.created,
// issue.updated and issue.closed, each made by a person's write of an issue with no priority of
// its own under a parent at P1 and read from the issue's event log, carry resolved_priority 1 and
// priority_from the parent, so a payload that leaves either out, or carries it null, fails.
func TestEveryIssueEventThatCarriesTheIssueCarriesTheResolvedPriority(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateTestProject(t, handler, "ACME")
	names := testserver.IssueNames{}
	parent := testserver.FileNamed(t, handler, names, "the parent at P1", "ACME", "", new(1))
	child := testserver.FileNamed(t, handler, names, "its child, with no priority of its own", "ACME", parent, nil)
	apitest.RequireTaken(t, "a person's retitle of the child", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{
		"title": "The child, retitled",
	}, "alice"), http.StatusOK)
	apitest.RequireTaken(t, "a person's close of the child", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{
		"status": "done",
	}, "alice"), http.StatusOK)
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+child+"/events", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/issues/%s/events: status=%d body=%s", child, response.Code, response.Body.String())
	}
	logged := map[string]json.RawMessage{}
	for _, event := range apitest.DecodeBody[[]struct {
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}](t, response) {
		logged[event.Type] = event.Payload
	}

	for _, eventType := range issueEventsWithTheIssue {
		raw, appended := logged[eventType]
		if !appended {
			t.Errorf("GET /api/v1/issues/%s/events holds no %s, which the writes of %s append", child, eventType, names.Name(child))
			continue
		}
		var carried apitest.ResolvedEventPayload
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &carried); err != nil {
			t.Fatalf("decode the %s of %s: %v", eventType, names.Name(child), err)
		}
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatalf("decode the %s of %s: %v", eventType, names.Name(child), err)
		}
		for _, field := range apitest.ResolvedFields {
			if _, present := fields[field]; !present {
				t.Errorf("the %s of %s leaves out %s, which an issue event's issue always carries, null included", eventType, names.Name(child), field)
			}
		}
		names.RequireResolvedAs(t, "the "+eventType+" in the event log", apitest.ResolvedWant{Key: child, Resolved: new(1), From: parent},
			carried.Priority, carried.ResolvedPriority, carried.PriorityFrom)
	}
}

// TestAnOwnPriorityWriteNamesTheResolvedFieldsThatMoved (E4): on the event seed, a person's write
// of C's own priority from none, which inherits 2 from R, to 1 names changed [priority
// resolved_priority priority_from]; a write of M1's own priority from 1 to 3 names [priority
// resolved_priority], and not priority_from, which stays none; and a retitle of C names [title],
// neither resolved field.
func TestAnOwnPriorityWriteNamesTheResolvedFieldsThatMoved(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	seed := seedResolvedEvents(t, handler, "ACME", "OTHER")
	for _, write := range []struct {
		name string
		key  string
		body map[string]any
		want []string
	}{
		{"C's own priority from none, inheriting 2 from R, to 1", seed.c, map[string]any{"priority": 1}, []string{"priority", "resolved_priority", "priority_from"}},
		{"M1's own priority from 1 to 3", seed.m1, map[string]any{"priority": 3}, []string{"priority", "resolved_priority"}},
		{"a retitle of C", seed.c, map[string]any{"title": "C, retitled"}, []string{"title"}},
	} {
		apitest.RequireTaken(t, write.name, apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+write.key, write.body, "alice"), http.StatusOK)
		if changed := apitest.NewestEventPayload[apitest.IssueEventFields](t, database, "issue.updated", write.key).Changed; !slices.Equal(changed, write.want) {
			t.Errorf("%s: %s's issue.updated names changed %v, want %v", write.name, seed.Name(write.key), changed, write.want)
		}
	}
}

// TestAWriteOverALargeSubtreeAppendsOneEventEachInOneTransaction (E5): a root at P2 with 2,600
// issues under it, seeded together with their inherited priority, none with a priority of its own. A
// person's write of the root's priority to 0 answers 200, and each of the 2,600 issues has
// exactly one new issue.updated, stored with notify false, naming changed [resolved_priority] and
// carrying resolved_priority 0 from the root, each with the created_at of the root's own event.
// No time bound is asserted (docs/testing/a-test-in-internaldispatchapi-internaldispatchdocs-or-the-daemons-internalintake-runs-beside-the-others.md); the write's time is logged for the pull request.
func TestAWriteOverALargeSubtreeAppendsOneEventEachInOneTransaction(t *testing.T) {
	t.Parallel()
	const descendants = 2600
	ctx := context.Background()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "WIDE")
	root := apitest.CreatedIssue(t, "file the root at P2", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "WIDE", "title": "A root at P2 over a large tree", "priority": 2, "force": true,
	}, "alice"))
	if want := fmt.Sprintf("WIDE-%d", root.Number); root.Key != want {
		t.Fatalf("the root's key is %s, want %s: the statement below names each issue by its number", root.Key, want)
	}
	seedStarted := time.Now()
	seedIssuesWithBatchedProjections(t, database, "WIDE", `
		insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		select 'WIDE-' || ($1::int + i - 1), 'WIDE', $1::int + i - 1, 'Under the root ' || i,
		       'WIDE-' || ($1::int + i / 2 - 1), '{"kind":"user","id":"alice"}', lpad(($1::int + i - 1)::text, 8, '0')
		from generate_series(2, $2::int + 1) i
		order by i
	`, root.Number, descendants)
	t.Logf("seeded the %d descendants of %s in %s", descendants, root.Key, time.Since(seedStarted))
	var inherited int
	if err := database.Pool.QueryRow(ctx, `
		select count(*)
		from issues i join issue_resolved r on r.issue_key = i.key
		where i.project_key = 'WIDE' and i.priority is null and r.priority = 2 and r.priority_source = $1
	`, root.Key).Scan(&inherited); err != nil {
		t.Fatalf("read the seeded priority projection: %v", err)
	}
	if inherited != descendants {
		t.Fatalf("%d of %d seeded descendants inherit priority 2 from %s", inherited, descendants, root.Key)
	}

	head := apitest.EventHead(t, database)
	began := time.Now()
	written := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+root.Key, map[string]any{"priority": 0}, "alice")
	took := time.Since(began)
	apitest.RequireTaken(t, "a person's write of the root's priority to 0", written, http.StatusOK)
	t.Logf("a person's write of %s's priority from 2 to 0, over the %d issues under it, answered in %s", root.Key, descendants, took)

	var rootEvent time.Time
	if err := database.Pool.QueryRow(ctx, `
		select created_at from events where id > $1 and issue_key = $2 and type = 'issue.updated' order by id desc limit 1
	`, head, root.Key).Scan(&rootEvent); err != nil {
		t.Fatalf("read the created_at of %s's own issue.updated: %v", root.Key, err)
	}
	rows, err := database.Pool.Query(ctx, `
		select i.key, count(e.id),
		       count(e.id) filter (where not e.notify
		           and e.payload -> 'changed' = '["resolved_priority"]'::jsonb
		           and e.payload -> 'resolved_priority' = '0'::jsonb
		           and e.payload ->> 'priority_from' = $2
		           and e.created_at = $3)
		from issues i
		left join events e on e.issue_key = i.key and e.id > $1 and e.type = 'issue.updated'
		where i.project_key = 'WIDE' and i.key <> $2
		group by i.key, i.number
		order by i.number
	`, head, root.Key, rootEvent)
	if err != nil {
		t.Fatalf("read the events of the issues under %s: %v", root.Key, err)
	}
	defer rows.Close()
	var read int
	var missing, several, wrong []string
	for rows.Next() {
		var key string
		var events, quiet int
		if err := rows.Scan(&key, &events, &quiet); err != nil {
			t.Fatalf("read the events of an issue under %s: %v", root.Key, err)
		}
		read++
		switch {
		case events == 0:
			missing = append(missing, key)
		case events > 1:
			several = append(several, key)
		case quiet == 0:
			wrong = append(wrong, key)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the events of the issues under %s: %v", root.Key, err)
	}
	if read != descendants {
		t.Fatalf("project WIDE holds %d issues under %s, want the %d the statement made", read, root.Key, descendants)
	}
	first := func(keys []string) []string { return keys[:min(len(keys), 5)] }
	if len(missing) > 0 {
		t.Errorf("%d of the %d issues under %s gained no issue.updated from the write, %v first among them: each read 2 from %s and now reads 0",
			len(missing), descendants, root.Key, first(missing), root.Key)
	}
	if len(several) > 0 {
		t.Errorf("%d of the %d issues under %s gained more than one issue.updated from the one write, %v first among them",
			len(several), descendants, root.Key, first(several))
	}
	if len(wrong) > 0 {
		t.Errorf("%d of the %d issues under %s gained an issue.updated that is not the write's quiet event, %v first among them: want notify false, changed [resolved_priority], resolved_priority 0 from %s, and created_at %s, that of %s's own event",
			len(wrong), descendants, root.Key, first(wrong), root.Key, rootEvent.Format(time.RFC3339Nano), root.Key)
	}
}

type secondWrite struct {
	answer  *httptest.ResponseRecorder
	waiting bool
}

func (s secondWrite) String() string {
	if s.answer != nil {
		return fmt.Sprintf("answered %d", s.answer.Code)
	}
	return fmt.Sprintf("no answer, a lock waiter: %t", s.waiting)
}

// TestTwoPriorityWritesOnOneTreeEndWithRightEvents (E6): a middle M, at its own P2, under a root
// R at P1, with a child Mc (none). A person's clear of M's own priority is held once it has read M
// under M's owner lock (server.afterIssueLoad), and a person's write of R's priority to 0 is sent
// beside it: it must not answer until the clear is released, since every write of a priority or a
// parent takes one lock (the plan's decision 9). The wait for it ends on the first of its answer,
// which fails the row, or a lock of the test's own database it waits on, which releases the clear;
// no clock bounds it. Once both answer, each of R, M and Mc reads as the two writes in that order
// leave it, R 0 its own and M and Mc 0 from R, and its newest event says the priority its read
// answers. Two writes that each read the tree as it was before the other leave Mc's newest event
// at 1 from R.
func TestTwoPriorityWritesOnOneTreeEndWithRightEvents(t *testing.T) {
	t.Parallel()
	release, let := apitest.HeldUntilReleased(t)
	var holding atomic.Pointer[string]
	reached := make(chan struct{})
	reach := sync.OnceFunc(func() { close(reached) })
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		AfterIssueLoad: func(ctx context.Context, key string) {
			held := holding.Load()
			if held == nil || *held != key || !holding.CompareAndSwap(held, nil) {
				return
			}
			reach()
			select {
			case <-release:
			case <-ctx.Done():
			}
		},
	})
	apitest.CreateTestProject(t, handler, "ACME")
	names := testserver.IssueNames{}
	r := testserver.FileNamed(t, handler, names, "R", "ACME", "", new(1))
	m := testserver.FileNamed(t, handler, names, "M", "ACME", r, new(2))
	mc := testserver.FileNamed(t, handler, names, "Mc", "ACME", m, nil)
	var running sync.WaitGroup
	testcleanup.Add(t, func() {
		let()
		running.Wait()
	})
	holding.Store(&m)
	cleared := make(chan *httptest.ResponseRecorder, 1)
	running.Go(func() {
		cleared <- apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+m, map[string]any{"priority": nil}, "alice")
	})
	testwait.Receive(t, "the clear of M's own priority to reach its hold, once it has read M under M's owner lock", reached)
	raised := make(chan *httptest.ResponseRecorder, 1)
	running.Go(func() {
		raised <- apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+r, map[string]any{"priority": 0}, "alice")
	})
	first := testwait.UntilPolling(t, 5*time.Millisecond, "the write of R's priority to 0 to wait on a lock of the test's database, or to answer (what was last read)", func() (secondWrite, bool) {
		select {
		case answer := <-raised:
			return secondWrite{answer: answer}, true
		default:
		}
		waiting := apitest.LockWaiters(t, database) > 0 || database.Pool.WritersInMemoryForTest() > 0
		return secondWrite{waiting: waiting}, waiting
	})
	if first.answer != nil {
		t.Errorf("the write of R's priority to 0 answered %d while the clear of M's own priority was held under M's owner lock: it did not wait for the clear, so each write read the tree as it stood before the other",
			first.answer.Code)
	}
	let()
	apitest.RequireTaken(t, "the clear of M's own priority", testwait.Receive(t, "the clear of M's own priority to answer once released", cleared), http.StatusOK)
	second := first.answer
	if second == nil {
		second = testwait.Receive(t, "the write of R's priority to 0 to answer once the clear is released", raised)
	}
	apitest.RequireTaken(t, "the write of R's priority to 0", second, http.StatusOK)

	newest := map[string]apitest.ResolvedLogEvent{}
	for _, event := range apitest.ResolvedLogEventsAfter(t, database, 0) {
		newest[event.Key] = event
	}
	for _, want := range []apitest.ResolvedWant{
		{Key: r, Own: new(0), Resolved: new(0)},
		{Key: m, Resolved: new(0), From: r},
		{Key: mc, Resolved: new(0), From: r},
	} {
		read := apitest.ReadIssue(t, handler, want.Key, "alice")
		names.RequireResolvedAs(t, "GET /api/v2/issues/{key} after both writes", want, read.Priority, read.ResolvedPriority, read.PriorityFrom)
		event := newest[want.Key]
		if apitest.PriorityName(event.Payload.ResolvedPriority) != apitest.PriorityName(read.ResolvedPriority) || core.DerefForTest(event.Payload.PriorityFrom) != core.DerefForTest(read.PriorityFrom) {
			t.Errorf("%s's newest event, its %s, says resolved_priority %s from %s, and its read answers %s from %s: a reader that follows its events holds a priority the tree no longer gives it",
				names.Name(want.Key), event.Kind, apitest.PriorityName(event.Payload.ResolvedPriority), names.KeyName(core.DerefForTest(event.Payload.PriorityFrom)),
				apitest.PriorityName(read.ResolvedPriority), names.KeyName(core.DerefForTest(read.PriorityFrom)))
		}
	}
}
