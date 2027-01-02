//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheRefsFormsReconciliationOwesTheQueueRowsThisBuildsWritesLeave: the refs forms
// reconciliation, a loop the pre-window phase drains and feeds, owes the ask of each ask block a
// document's block index adds or drops, which this build's own triggers owe it (migration
// 20261224033131), and counts each of its queues' rows, a text two queues hold once in each, the
// one source rule's live and seed queues among them.
func TestTheRefsFormsReconciliationOwesTheQueueRowsThisBuildsWritesLeave(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	ctx := context.Background()
	if def := loopDef(t, "refs forms reconciliation"); !def.class.covered() || !def.class.drained() {
		t.Errorf("the refs forms reconciliation is classed %q, want a covered loop the pre-window phase drains: this build's writes fill its queues", def.class)
	}
	doc := c.documents(t, "FRM", 1)[0]
	var ask string
	if err := c.database.Pool.QueryRow(ctx, `insert into asks (author, question, artifact_id, block_artifact_id, block_id)
		values ('{"kind":"user","id":"alice"}'::jsonb, 'Which?', $1, $1, 'b-ask1') returning id::text`, doc).Scan(&ask); err != nil {
		t.Fatal(err)
	}
	settle := func() {
		t.Helper()
		c.exec(t, `delete from refs_forms_owed`)
		for _, queue := range []string{"refs_decisions_forms_owed", "refs_store_forms_owed", "refs_result_forms_owed", "refs_one_source_owed"} {
			c.exec(t, `delete from `+queue)
		}
	}
	owed := func(want int64, what string) {
		t.Helper()
		_, loops := c.run(t, backgroundPhaseEnd, "1")
		if got := loops["refs forms reconciliation"]; got.Owed != want || got.Unit != "queue rows" {
			t.Errorf("the refs forms reconciliation owes %d %s, want %d queue rows: %s", got.Owed, got.Unit, want, what)
		}
	}
	settle()
	c.exec(t, `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values ($1, 'b-ask1', 'node-ask1', 'ask', 'sha', 'Which?', 1, now())`, doc)
	owed(1, "the ask whose block the document's index added")
	settle()
	c.exec(t, `delete from document_blocks where artifact_id = $1`, doc)
	owed(1, "the ask whose block the document's index dropped")
	c.exec(t, `insert into refs_one_source_owed (kind, id) values ('ask', $1::uuid)`, ask)
	c.exec(t, `insert into refs_one_source_seed_owed (kind, id) values ('comment', gen_random_uuid()), ('artifact', gen_random_uuid())`)
	owed(4, "the ask once in each of two queues, and the seed's two texts")
}

// TestTheBlockIndexReconciliationOwesTheWindowsItsArmLists: the block index reconciliation, a loop
// the pre-window phase drains and feeds, owes the windows of each document and item its window arm
// lists, as the server lists them (refs.DocumentsOwedWindows, refs.ItemsOwedWindows): a document
// whose version write marked it, and a retired one; a marked document owed a block index that
// holds no block is no window the arm writes, and the index part owes it instead.
func TestTheBlockIndexReconciliationOwesTheWindowsItsArmLists(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	ctx := context.Background()
	if def := loopDef(t, "block index reconciliation"); !def.class.covered() || !def.class.drained() {
		t.Errorf("the block index reconciliation is classed %q, want a covered loop the pre-window phase drains: this build's writes owe it windows", def.class)
	}
	docs := c.documents(t, "BIX", 3)
	written, retired, unindexed := docs[0], docs[1], docs[2]
	c.exec(t, `insert into artifact_retirements (artifact_id) values ($1)`, retired)
	for _, table := range []string{"document_block_versions", "block_grammar_owed", "refs_grammar_owed"} {
		c.exec(t, `delete from `+table)
	}
	for _, table := range []string{"comment_block_state", "message_block_state", "ask_block_state"} {
		c.exec(t, `update `+table+` set owed_at = null, windows_owed_at = null`)
	}
	c.exec(t, `insert into document_block_versions (artifact_id, version, store_version, windows_owed_at)
		values ($1, 1, 1, now()), ($2, null, null, now()), ($3, null, null, now())`, written, retired, unindexed)
	documents, err := refs.DocumentsOwedWindows(ctx, c.database.Pool, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	listed := len(documents)
	for _, kind := range []refs.ItemKind{refs.ItemComment, refs.ItemMessage, refs.ItemAsk} {
		items, err := refs.ItemsOwedWindows(ctx, c.database.Pool, kind, "", 100)
		if err != nil {
			t.Fatal(err)
		}
		listed += len(items)
	}
	_, loops := c.run(t, backgroundPhaseEnd, "1")
	got := loops["block index reconciliation"]
	parts := map[string]int64{}
	for _, p := range got.Parts {
		parts[p.Name] = p.Owed
	}
	if listed != 2 || parts["windows"] != int64(listed) || parts["index"] != 1 || got.Owed != 3 {
		t.Errorf("the block index reconciliation owes %+v, and the server's window arm lists %d, want 2 windows, as many as it lists, and 1 document owed its index", got, listed)
	}
}

// TestTheBlockIndexReconciliationOwesTheEventsAfterTheLiveBuildsCursor: the block index
// reconciliation's events part is the events after the cursor of the build the live processes
// serve, which the server's tick reads (docs.Service.ReconcileBlockIndex): once the tick has written
// that cursor it owes none, and each event appended after it is one, as many as the ticks then read
// until the part reads 0 again. The cursor of a build no live process serves counts for nothing
// though it stands past those events; with no live process, the part counts from the furthest cursor
// of this build's marking rule, where a build with no cursor of its own starts.
func TestTheBlockIndexReconciliationOwesTheEventsAfterTheLiveBuildsCursor(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	ctx := context.Background()
	c.exec(t, `insert into server_processes (instance, commit, owner_lock_protocol) values (gen_random_uuid(), 'build-live', $1)`, store.OwnerLockProtocol)
	service := docs.New(docs.Deps{Store: c.database, Events: events.NewBroker(), BuildCommit: "build-live"})
	t.Cleanup(func() { _ = service.Shutdown(context.Background()) })
	owed := func() int64 {
		t.Helper()
		c.exec(t, `update server_processes set heartbeat_at = now()`)
		_, loops := c.run(t, backgroundPhaseEnd, "1")
		for _, p := range loops["block index reconciliation"].Parts {
			if p.Name == "events" {
				return p.Owed
			}
		}
		t.Fatalf("the block index reconciliation counts no events part: %+v", loops["block index reconciliation"])
		return 0
	}
	read := 0
	tickUntilRead := func(what string) int {
		t.Helper()
		read = 0
		return testwait.UntilPolling(t, testwait.Poll, what, func() (int, bool) {
			tick, err := service.ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil)
			if err != nil {
				t.Fatal(err)
			}
			read += tick.Events
			var left int64
			err = c.database.Pool.QueryRow(ctx, `select (select count(*) from events where id > c.event_id)
				from block_index_event_cursors c where c.build_commit = 'build-live'`).Scan(&left)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				t.Fatal(err)
			}
			return read, err == nil && left == 0
		})
	}
	appendEvents := func(n int) {
		t.Helper()
		c.exec(t, `insert into events (seq, type, actor, payload, notify)
			select g, 'loadtest.fixture', '{}'::jsonb, '{}'::jsonb, false from generate_series(1, $1::int) g`, n)
	}

	appendEvents(1)
	tickUntilRead("the tick to write the live build's cursor at the event log's head")
	if got := owed(); got != 0 {
		t.Errorf("with the live build's cursor at the event log's head the events part is %d, want 0", got)
	}
	appendEvents(7)
	c.exec(t, `insert into block_index_event_cursors (build_commit, event_id, marking_rule) select 'build-gone', max(id), $1 from events`, refs.BlockIndexMarkingRule)
	if got := owed(); got != 7 {
		t.Errorf("with 7 events past the live build's cursor, and a cursor no live process serves past them, the events part is %d, want 7", got)
	}
	if got := tickUntilRead("the ticks to read every event past the live build's cursor"); got != 7 {
		t.Errorf("the server's ticks read %d events past the live build's cursor, want the 7 the part counted", got)
	}
	if got := owed(); got != 0 {
		t.Errorf("once the ticks read them the events part is %d, want 0", got)
	}
	c.exec(t, `delete from server_processes`)
	c.exec(t, `update block_index_event_cursors set event_id = 0 where build_commit = 'build-gone'`)
	appendEvents(3)
	if got := owed(); got != 3 {
		t.Errorf("with no live process the events part is %d, want the 3 past the furthest cursor of this build's marking rule", got)
	}
}

func TestTheReadinessRepairOwesAnOpenPullRequestOneReadHoweverManyDeliveriesMarkIt(t *testing.T) {
	t.Parallel()
	const loop, repo = "merge window GitHub readiness repair", "acme/app"
	if def := loopDef(t, loop); def.class != classOut || def.drain != nil {
		t.Errorf("the readiness repair is classed %q with drain %+v, want %q with none: what it owes is no multiple of the load", def.class, def.drain, classOut)
	}
	c := openBackgroundCopy(t)
	c.exec(t, `insert into pull_request_heads (repo, number, head_sha, base_ref, state, checked_at, attribution_rule, read_inputs_digest)
		select $1, g, repeat(g::text, 40), case when g = 3 then 'release' else 'main' end, case when g = 4 then 'closed' else 'open' end, now(), $2, ''
		from generate_series(1, 5) g`, repo, delivery.AttributionRuleVersion)
	c.exec(t, `insert into pull_request_window_facts (repo, number, head_sha, github_readiness_invalidated_at, github_readiness_fence, github_readiness)
		select $1, g, repeat(g::text, 40), case g when 1 then now() - interval '2 minutes' when 4 then now() end, case when g = 2 then '{"retry": true}'::jsonb end,
			jsonb_build_object('head', repeat(g::text, 40), 'base', repeat('a', 40), 'base_ref', case when g = 3 then 'release' else 'main' end,
				'read_at', now() - interval '1 minute')
		from generate_series(1, 4) g`, repo)
	owes := func(want int64, what string) {
		t.Helper()
		_, loops := c.run(t, backgroundPhaseEnd, "1")
		if got := loops[loop]; got.Owed != want || got.Unit != "pull requests" || got.Class != classOut.String() {
			t.Errorf("the readiness repair is %+v, want it to owe %d pull requests, %s: %s", got, want, classOut, what)
		}
	}
	owes(1, "#2, whose last read left it to retry; #1 was read after its mark, #3 was never marked and #4 is closed")

	github := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(github.Close)
	_, pem := githubtest.Key(t)
	app, err := githubapp.New(&auth.AppConfig{ID: 4242, ClientID: "Iv1.background", PEM: pem}, github.URL)
	if err != nil {
		t.Fatal(err)
	}
	callers, err := c.database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := delivery.ReserveIntakeLeases(callers)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stop, err := delivery.StartIntakes(ctx, delivery.IntakeDeps{
		Connect: func(name string) (*bus.Client, error) {
			return bus.Connect([]string{c.natsURL}, bus.WithName(name))
		},
		Pool:        c.database.Pool,
		Leases:      leases,
		GitHub:      app,
		Broker:      events.NewBroker(),
		Attributor:  delivery.NewAttributor(),
		WindowRepos: []string{repo},
	}, delivery.WithShortTestHolds(true))
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		stop()
	})
	awaitDeliveryIntakeIdle(t, c, 0)
	var seq int64
	take := func(event, action string, number int, base bool) {
		t.Helper()
		seq++
		draw := webhookDraw{event: event, action: action, base: base, at: time.Now(), run: 1, seq: seq,
			head: prHead{Repo: repo, Number: number, SHA: strings.Repeat(strconv.Itoa(number), 40), State: "open"}}
		sent, err := json.Marshal(webhookBodies[event](draw))
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.Unmarshal(sent, &body); err != nil {
			t.Fatal(err)
		}
		published := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: event, Delivery: draw.guid(), Body: body, EventID: draw.guid(), TraceID: draw.guid()}, "@legion")
		if len(published) != 1 {
			t.Fatalf("the listener publishes %d envelopes of the sender's %s, want 1", len(published), event)
		}
		data, err := json.Marshal(published[0])
		if err != nil {
			t.Fatal(err)
		}
		ack, err := c.js.Publish(published[0].Topic, data)
		if err != nil {
			t.Fatal(err)
		}
		awaitDeliveryIntakeIdle(t, c, ack.Sequence)
	}
	take("pull_request", "synchronize", 5, false)
	owes(2, "the sender's pull_request delivery marked #5, which held no facts, once")
	take("pull_request", "synchronize", 5, false)
	take("pull_request", "edited", 5, false)
	owes(2, "two more deliveries of #5 owe it no second read")
	take("push", "", 1, false)
	owes(2, "a push to #1's own branch marks none")
	take("push", "", 1, true)
	owes(3, "a push to main marked #1 and #2, both read on main, #4, which is closed, and not #3, read on release")
	take("push", "", 1, true)
	owes(3, "a second push to main owes none a second read")
}

func TestTheDeliveryReconcileIsCountedByPart(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	ctx := context.Background()
	c.exec(t, `insert into pull_request_heads (repo, number, head_sha, state, checked_at, attribution_rule, read_via, read_inputs_digest) values
		('acme/app', 1, repeat('1', 40), 'open', null, 0, null, null),
		('acme/app', 2, repeat('2', 40), 'merged', now(), 0, null, ''),
		('acme/app', 3, repeat('3', 40), 'open', now(), $1, null, ''),
		('acme/app', 4, repeat('4', 40), 'open', null, 0, 'acme/fork', null),
		('acme/app', 5, repeat('5', 40), 'closed', null, 0, null, null),
		('acme/app', 6, repeat('6', 40), 'merged', null, $1, 'acme/fork', null),
		('acme/app', 7, repeat('7', 40), 'open', now() - interval '2 hours', $1, 'acme/fork', ''),
		('acme/app', 8, repeat('8', 40), 'open', now() - interval '30 minutes', $1, 'acme/fork', ''),
		('acme/app', 9, repeat('9', 40), 'merged', now() - interval '2 hours', $1, 'acme/fork', ''),
		('acme/app', 10, repeat('a', 40), 'closed', null, $1, 'acme/fork', null)`, delivery.AttributionRuleVersion)
	c.exec(t, `insert into pull_request_heads (repo, number, head_sha, state, checked_at, attribution_rule, read_inputs_digest) values
		('acme/app', 11, repeat('b', 40), 'open', now(), $1, null)`, delivery.AttributionRuleVersion)
	c.exec(t, `insert into delivery_owed_envelopes (delivery_guid, subject, payload, kind, action) values ('guid-1', 'notifications.github.acme.app.pr', '{}', 'pr', 'opened')`)
	c.insertDeliveryPullRequests(t, 10, 1, "read")
	c.insertDeliveryPullRequests(t, 11, 1, "stale")
	c.insertDeliveryPullRequests(t, 12, 1, "unread")
	c.insertDeliveryPullRequests(t, 13, 1, "partial")
	c.insertDeliveryPullRequests(t, 14, 1, "unfetchable")
	c.insertDeliveryPullRequests(t, 15, 1, "backing off")
	stale, err := staleHeads(ctx, c.database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	inputs, err := delivery.ListUnreadAttributionPullRequests(ctx, c.database.Pool, 100)
	if err != nil {
		t.Fatal(err)
	}
	_, loops := c.run(t, backgroundPhaseEnd, "1")
	got := loops["delivery reconcile"]
	parts := map[string]int64{}
	for _, p := range got.Parts {
		parts[p.Name] = p.Owed
	}
	if got.Class != classReMark.String() || got.Owed != 10 || parts["unread heads"] != 1 || parts["heads below the rule"] != 2 || parts["due parent heads"] != 3 ||
		parts["owed deliveries"] != 1 || parts["stale attribution inputs"] != 3 ||
		int64(len(stale)) != parts["unread heads"]+parts["heads below the rule"] || int64(len(inputs))+1 != parts["stale attribution inputs"] {
		t.Errorf("the delivery reconcile is %+v; the server's pass lists %d stale heads and %d pull requests whose inputs it reads; want it re-marked, owing 1 unread head, "+
			"2 below the rule (#2's old rule and #11's missing inputs), 3 parent heads due a read (#4, #6 and #7), 1 delivery and 3 stale inputs: the heads as many as the pass lists, "+
			"and the inputs those it lists and the one backing off", got, len(stale), len(inputs))
	}
}

func (c backgroundCopy) insertDeliveryPullRequests(t *testing.T, first, n int, state string) {
	t.Helper()
	inputs := `'{}'::text[], '{}'::text[], '{}'::text[], '{}'::text[], '{}'::text[], 'acme/app', '{}'::text[]`
	if state == "unread" {
		inputs = `null, null, null, null, null, null, null`
	}
	stale, partial, unfetchable, retry := state != "read" && state != "unread", state == "partial", "null", "null"
	switch state {
	case "unfetchable":
		unfetchable = "now()"
	case "backing off":
		retry = "now() + interval '1 hour'"
	}
	c.exec(t, `insert into delivery_pull_requests (repo, number, title, url, author, merged_at,
		attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
		attribution_body_trailer_keys, attribution_head_repo, attribution_title_only_keys,
		attribution_inputs_stale, partial, unfetchable_at, attribution_retry_after)
		select 'acme/app', g, 'title ' || g, 'https://github.com/acme/app/pull/' || g, 'author', now(), `+inputs+`, $3, $4, `+unfetchable+`, `+retry+`
		from generate_series($1::int, $1::int + $2::int - 1) g`, first, n, stale, partial)
}

func TestTheDeliveryReconcileIsRaisedPartByPart(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	ctx := context.Background()
	c.exec(t, `delete from embeddings`)
	c.exec(t, `update suggestion_outcome_cursor set event_id = 0`)
	c.exec(t, `insert into pull_request_heads (repo, number, head_sha, state, checked_at, attribution_rule, read_inputs_digest)
		select 'acme/app', g, repeat('a', 40), case when g % 2 = 0 then 'open' else 'merged' end, now(), $1, '' from generate_series(1, 30) g`, delivery.AttributionRuleVersion)
	c.exec(t, `update pull_request_heads set checked_at = null where number = 1`)
	c.exec(t, `update pull_request_heads set attribution_rule = 0 where number = 2`)
	c.exec(t, `insert into pull_request_heads (repo, number, head_sha, state, checked_at, attribution_rule, read_via)
		select 'acme/app', g, repeat('b', 40), case when g % 2 = 0 then 'open' else 'merged' end, now(), $1, 'acme/fork' from generate_series(31, 40) g`,
		delivery.AttributionRuleVersion)
	c.exec(t, `update pull_request_heads set checked_at = null where number = 31`)
	c.exec(t, `insert into delivery_owed_envelopes (delivery_guid, subject, payload, kind, action) values ('guid-1', 'notifications.github.acme.app.pr', '{"kind":"pr"}', 'pr', 'closed')`)
	c.insertDeliveryPullRequests(t, 100, 1, "stale")
	c.insertDeliveryPullRequests(t, 101, 1, "partial")
	c.insertDeliveryPullRequests(t, 102, 1, "unfetchable")
	c.insertDeliveryPullRequests(t, 103, 2, "read")
	c.exec(t, `update delivery_pull_requests set partial = true where number = 103`)
	c.exec(t, `update delivery_pull_requests set unfetchable_at = now() where number = 104`)
	c.insertDeliveryPullRequests(t, 200, 10, "read")

	c.run(t, backgroundPhaseBefore, "3", "-copy", copyFile(t, 10))
	c.exec(t, `update pull_request_heads set checked_at = null where number in (3, 32)`)
	c.run(t, backgroundPhaseHeld, "3")
	_, start := c.run(t, backgroundPhaseStart, "3", "-before", c.file(backgroundPhaseBefore, "3"), "-held", c.file(backgroundPhaseHeld, "3"), "-phase-record", c.phaseRecord(t, 3))
	got := start["delivery reconcile"]
	parts := map[string]int64{}
	for _, p := range got.Parts {
		parts[p.Name] = p.Owed
	}
	want := map[string]int64{"unread heads": 3 * 2, "heads below the rule": 3 * 1, "due parent heads": 3 * 2, "owed deliveries": 3 * 1, "stale attribution inputs": 3 * 1}
	for part, n := range want {
		if parts[part] != n {
			t.Errorf("at multiple 3 the delivery reconcile's %s is %d, want 3 × max(B, R) of its own counts, %d (%s)", part, parts[part], n, got.How)
		}
	}
	heads, err := staleHeads(ctx, c.database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	inputs, err := delivery.ListUnreadAttributionPullRequests(ctx, c.database.Pool, 100)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(heads)) != want["unread heads"]+want["heads below the rule"] || int64(len(inputs)) != want["stale attribution inputs"] {
		t.Errorf("after the raise the server's pass lists %d stale heads and %d pull requests whose inputs it reads, want the %d and %d raised",
			len(heads), len(inputs), want["unread heads"]+want["heads below the rule"], want["stale attribution inputs"])
	}
	var parentsUnread int64
	if err := c.database.Pool.QueryRow(ctx, `select count(*) from pull_request_heads where read_via is not null and checked_at is null`).Scan(&parentsUnread); err != nil {
		t.Fatal(err)
	}
	if parentsUnread != want["due parent heads"] {
		t.Errorf("after the raise %d heads of a parent's pull request are unread, want the %d raised, each one a read had stamped within the hour", parentsUnread, want["due parent heads"])
	}
	var copies, ids int64
	if err := c.database.Pool.QueryRow(ctx, `select count(*), count(distinct delivery_guid) from delivery_owed_envelopes
		where subject = 'notifications.github.acme.app.pr' and payload = '{"kind":"pr"}' and next_attempt_at <= now()`).Scan(&copies, &ids); err != nil {
		t.Fatal(err)
	}
	if copies != want["owed deliveries"] || ids != copies {
		t.Errorf("the owed deliveries hold %d of the delivery under %d ids, want %d, each under its own id and due now", copies, ids, want["owed deliveries"])
	}

	short := openBackgroundCopy(t)
	short.exec(t, `delete from embeddings`)
	short.exec(t, `update suggestion_outcome_cursor set event_id = 0`)
	short.exec(t, `insert into pull_request_heads (repo, number, head_sha, state, checked_at, attribution_rule, read_inputs_digest)
		select 'acme/app', g, repeat('a', 40), 'open', now(), $1, '' from generate_series(1, 5) g`, delivery.AttributionRuleVersion)
	short.exec(t, `update pull_request_heads set checked_at = null where number = 1`)
	short.exec(t, `insert into delivery_owed_envelopes (delivery_guid, subject, payload, kind, action) values ('guid-1', 'notifications.github.acme.app.pr', '{}', 'pr', 'closed')`)
	short.run(t, backgroundPhaseBefore, "2", "-copy", copyFile(t, 10))
	short.exec(t, `delete from delivery_owed_envelopes`)
	short.run(t, backgroundPhaseHeld, "2")
	err = runBackground([]string{"-pg-file", short.pgFile, "-nats", short.natsURL, "-phase", backgroundPhaseStart, "-multiple", "2",
		"-before", short.file(backgroundPhaseBefore, "2"), "-held", short.file(backgroundPhaseHeld, "2"), "-phase-record", short.phaseRecord(t, 2),
		"-out", filepath.Join(short.dir, "start-2.json")})
	if err == nil || !strings.HasPrefix(err.Error(), "delivery reconcile: owed deliveries:") {
		t.Fatalf("a raise of the owed deliveries from B 1 and R 0 with no delivery to copy: %v, want a refusal naming the loop and its part", err)
	}
	var unread int64
	if err := short.database.Pool.QueryRow(ctx, `select count(*) from pull_request_heads where checked_at is null`).Scan(&unread); err != nil {
		t.Fatal(err)
	}
	if unread != 1 {
		t.Errorf("after the refused raise %d heads are unread, want the 1 the copy held: a raise that cannot finish marks nothing", unread)
	}
}

// staleHeads is the offer of a pass of the delivery reconcile that starts now.
func staleHeads(ctx context.Context, pool *store.Pool) ([]delivery.PullRequestHead, error) {
	now := time.Now()
	return delivery.StalePullRequestHeads(ctx, pool, delivery.PullRequestHeadBatch, now, now.Add(-delivery.ReconcileInterval/2))
}
