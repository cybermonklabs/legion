package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Scoped request nodes precede person/session runs in these writes. The item index emits
// ask/<uuid>#..., comment/<uuid>#... and message/<uuid>#... addresses, and the interval hook
// considers only ask_block/comment_block/message_block, all byte-less than person. Document
// blocks instead have kind block and a document ref_key address. AuthorFacts adds only unscoped
// person/session nodes; the trigger below checks those actual inputs, including the separately
// stored browser author whose owner-role selection cannot come from an alias tuple. The later
// writers are limited members; removing that author's shared grant hides its existing tie and
// makes the typed pass recover the recorded author. MarkActorNode imposes none of these conditions.
//
// The serving object backfill has a different split: it byte-sorts its owned write buffer
// across causes before grouping them. Only artifacts can have several create-event causes
// there; issues, asks and messages carry NoEvent. Artifact keys cannot own item-block addresses,
// so those multi-cause runs add no dependent interval keys. Its read cursor still follows its
// source index's collation; neither that cursor nor per-role sorting proves expanded lock order.
func TestTypedAuthorsTakeOneNodeLockOrderAcrossRequestAndOwnerRoles(t *testing.T) {
	t.Parallel()
	for _, mode := range []struct {
		name  string
		bound int
	}{{"block_index", 100}, {"deferred_typed_index", 1}} {
		for _, first := range []int{0, 1} {
			t.Run(fmt.Sprintf("%s/first_%s", mode.name, []string{typedAuthorAfter, typedAuthorByteLower}[first]), func(t *testing.T) {
				t.Parallel()
				runTypedAuthorLockPair(t, mode.bound, first)
			})
		}
	}
}

type typedAuthorWriter struct {
	login, issue string
	authors      [3]typedAuthorRetained
	document     model.Artifact
	handler      http.Handler
	pid          uint32
	request      *http.Request
	done         chan *httptest.ResponseRecorder
	gate         *lockstep.Hold
}

type typedAuthorRetained struct {
	block, session, owner string
}

func runTypedAuthorLockPair(t *testing.T, bound, first int) {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	database := storetest.Open(t)
	var locale, provider string
	if err := database.Pool.QueryRow(ctx, `select datcollate, datlocprovider::text from pg_database where datname = current_database()`).Scan(&locale, &provider); err != nil {
		t.Fatal(err)
	}
	t.Logf("node-order database: default collation=%s provider=%s", locale, provider)
	var icu bool
	if err := database.Pool.QueryRow(ctx, `select exists (select 1 from pg_collation where collprovider = 'i')`).Scan(&icu); err != nil {
		t.Fatal(err)
	}
	if !icu {
		t.Skip("the mixed-run collation witness requires PostgreSQL built with ICU")
	}
	if _, err := database.Pool.Exec(ctx, `create collation node_order_icu (provider = icu, locale = 'en-US-u-ka-shifted')`); err != nil {
		t.Fatal(err)
	}
	var byteOrder, linguisticOrder, lastInBoth bool
	if err := database.Pool.QueryRow(ctx, `
		select $1::text collate "C" < $2::text collate "C",
		       $2::text collate node_order_icu < $1::text collate node_order_icu,
		       $2::text collate "C" < $3::text collate "C"
		       and $1::text collate node_order_icu < $3::text collate node_order_icu`,
		typedAuthorByteLower, typedAuthorByteUpper, typedAuthorAfter).Scan(&byteOrder, &linguisticOrder, &lastInBoth); err != nil {
		t.Fatal(err)
	}
	if !byteOrder || !linguisticOrder || !lastInBoth {
		t.Fatalf("the canonical person keys order X before Y under C = %t, Y before X under ICU = %t, and Z last in both = %t, want all true",
			byteOrder, linguisticOrder, lastInBoth)
	}
	trace := &refusedStatements{}
	rig := newBrokerTokenRigOn(t, testServerOptions{
		store: database, tracer: trace, documentClock: clocktest.Held(), deferBlockIndexBlocks: bound,
		admins: []string{"alice"},
	})
	seedPeople(t, rig.database, typedAuthorByteLower, typedAuthorByteUpper, typedAuthorAfter, typedAuthorStoredPerson)
	created(t, "create the writers' public project", dispatchRequest(t, rig.handler, http.MethodPost,
		"/api/v1/projects", map[string]any{"key": "LOCK", "name": "Lock order"}, "alice"))
	for _, login := range []string{typedAuthorByteLower, typedAuthorAfter, typedAuthorStoredPerson} {
		listed := dispatchRequest(t, rig.handler, http.MethodPut, "/api/v1/projects/LOCK/access/people/"+login, nil, "alice")
		if listed.Code != http.StatusOK {
			t.Fatalf("grant LOCK to %s: %d %s", login, listed.Code, listed.Body)
		}
	}
	writers := [2]typedAuthorWriter{
		{login: typedAuthorAfter, authors: [3]typedAuthorRetained{
			{block: "d0", session: "ses_lock_x_for_z", owner: typedAuthorByteLower},
			{block: "d2", session: "ses_lock_y_for_z", owner: typedAuthorByteUpper},
			{block: "d3", owner: typedAuthorStoredPerson},
		}},
		{login: typedAuthorByteLower, authors: [3]typedAuthorRetained{
			{block: "d0", session: "ses_lock_y_for_x", owner: typedAuthorByteUpper},
			{block: "d2", session: "ses_lock_z_for_x", owner: typedAuthorAfter},
			{block: "d3", owner: typedAuthorStoredPerson},
		}},
	}
	const introduced = ":::decision{#d0}\nKeep the durable store.\n:::\n"
	const firstRetained = introduced + "\n:::decision{#d2}\nKeep the second retained choice.\n:::\n"
	const retained = firstRetained + "\n:::decision{#d3}\nKeep the person's recorded choice.\n:::\n"
	const added = "\n:::decision{#d1}\nIndex the new choice.\n:::\n"
	for index := range writers {
		writer := &writers[index]
		issue := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "LOCK", "title": writer.login + "'s issue", "spec": "Independent owner.\n",
		}, writer.login)
		writer.issue = decodeBody[tourIssue](t, created(t, "create "+writer.login+"'s issue", issue)).Key
		for authorIndex, author := range writer.authors {
			body := map[string]any{"name": "choices.md", "content": []string{introduced, firstRetained, retained}[authorIndex]}
			if authorIndex > 0 {
				body["precondition"] = uploadBase(t, rig.handler, writer.document.ID)
			}
			var initial *httptest.ResponseRecorder
			if author.session == "" {
				initial = dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+writer.issue+"/artifacts", body, author.owner)
			} else {
				caller := newBrokerCaller(t)
				token := "the-retained-author-of-" + writer.login + "-" + author.block
				answer := personScopedTokenAnswer(caller.jkt)
				answer.Session, answer.Person = author.session, author.owner
				rig.broker.Says(token, answer)
				initial = rig.serve(caller.presenting(t, http.MethodPost, "/api/v1/issues/"+writer.issue+"/artifacts", token, body))
			}
			writer.document = decodeBody[artifactUploadResponse](t, created(t, "upload the retained decision", initial)).Artifact
			var recorded model.Actor
			if err := rig.database.Pool.QueryRow(ctx, `select actor from doc_ask_block_authors
				where artifact_id = $1 and block_id = $2`, writer.document.ID, author.block).Scan(&recorded); err != nil {
				t.Fatalf("read the retained decision's author: %v", err)
			}
			if author.session == "" {
				if recorded.Kind != "user" || recorded.ID != author.owner {
					t.Fatalf("retained author = %+v, want stored person %s", recorded, author.owner)
				}
			} else if recorded.Kind != "session" || recorded.ID != author.session || recorded.Owner == nil ||
				*recorded.Owner != author.owner || recorded.Act == nil || recorded.Act.Session != author.session {
				t.Fatalf("retained author = %+v, want credential-proved session %s of %s", recorded, author.session, author.owner)
			}
		}
		writer.handler, writer.pid = oneConnectionHandler(t, rig.deps)
		writer.request = newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+writer.issue+"/artifacts", map[string]any{
			"name": "choices.md", "content": retained + added,
			"precondition": uploadBase(t, rig.handler, writer.document.ID),
		}, writer.login).WithContext(ctx)
		writer.done = make(chan *httptest.ResponseRecorder, 1)
	}
	created(t, "create a private project", dispatchRequest(t, rig.handler, http.MethodPost,
		"/api/v1/projects", map[string]any{"key": "HUSH", "name": "Private"}, "alice"))
	makeRLSPrivate(t, rig.database, rig.deps.Events, "HUSH")
	// Until the session-project backfill is complete, no other viewer sees a session in a
	// deployment that holds a private project, even one that also wrote on a public project.
	if _, err := rig.database.Pool.Exec(ctx, `delete from session_projects_filled`); err != nil {
		t.Fatal(err)
	}
	for _, login := range []string{typedAuthorByteLower, typedAuthorAfter, typedAuthorStoredPerson} {
		limited := dispatchRequest(t, rig.handler, http.MethodPut, "/api/v1/members/"+login,
			map[string]any{"member_kind": "limited"}, "alice")
		if limited.Code != http.StatusOK {
			t.Fatalf("make %s a limited member: %d %s", login, limited.Code, limited.Body)
		}
	}
	for index := range writers {
		requireTypedAuthorPersonVisibility(t, ctx, rig, &writers[index], 1)
	}
	removed := dispatchRequest(t, rig.handler, http.MethodDelete,
		"/api/v1/projects/LOCK/access/people/"+typedAuthorStoredPerson, nil, "alice")
	if removed.Code != http.StatusOK {
		t.Fatalf("remove the retained person's shared grant: %d %s", removed.Code, removed.Body)
	}
	for index := range writers {
		requireTypedAuthorPersonVisibility(t, ctx, rig, &writers[index], 0)
	}
	for index := range writers {
		writer := &writers[index]
		viewed := store.WithViewer(ctx, personViewer(t, rig.database, writer.login))
		for _, author := range writer.authors {
			if author.session == "" {
				continue
			}
			var seen bool
			if err := rig.deps.Store.Pool.QueryRow(viewed, `select dispatch_session_visible($1)`, author.session).Scan(&seen); err != nil || seen {
				t.Fatalf("%s sees retained session %s = %t (%v), want false", writer.login, author.session, seen, err)
			}
		}
	}

	installTypedAuthorNodeGate(t, rig.database, writers[0].pid, writers[1].pid)
	for index := range writers {
		writer := &writers[index]
		writer.gate = &lockstep.Hold{Name: writer.login + " before its second person node"}
		lockstep.Begin(t, rig.database, writer.gate)
		if _, err := writer.gate.Tx.Exec(ctx, `select pg_advisory_xact_lock($1::integer, $2::integer)`, typedAuthorGateClass, int32(writer.pid)); err != nil {
			t.Fatal(err)
		}
	}
	start := func(writer *typedAuthorWriter) {
		go func() {
			response := httptest.NewRecorder()
			writer.handler.ServeHTTP(response, writer.request)
			writer.done <- response
		}()
	}
	one, two := &writers[first], &writers[1-first]
	before := trace.count()
	start(one)
	if response, early := storetest.WaitForQueuedBehind(t, one.gate.Tx, one.pid, one.done); early {
		t.Fatalf("first upload answered before holding a person node: %d %s; %s", response.Code, response.Body.String(), trace.since(before))
	}
	people := [3]string{typedAuthorByteLower, typedAuthorByteUpper, typedAuthorAfter}
	probes := [3]typedAuthorNodeProbe{
		startTypedAuthorNodeProbe(t, ctx, rig.database, people[0]),
		startTypedAuthorNodeProbe(t, ctx, rig.database, people[1]),
		startTypedAuthorNodeProbe(t, ctx, rig.database, people[2]),
	}
	held := testwait.Until(t, "the first upload to hold one real person row before the second upload starts", func() (int, bool) {
		for index := range probes {
			if typedAuthorBlockedBy(t, ctx, rig.database, probes[index].pid, one.pid) {
				return index, true
			}
		}
		return -1, false
	})
	t.Logf("first writer %s backend %d holds person:%s; probe backend %d waits on it in pg_locks",
		one.login, one.pid, people[held], probes[held].pid)
	for index, probe := range probes {
		if index == held {
			probe.stop(t)
		} else {
			probe.finish(t)
		}
	}
	start(two)
	opposite := testwait.Until(t, "the second upload to serialize behind the first, or hold the opposite person before its gate", func() (bool, bool) {
		select {
		case response := <-two.done:
			t.Fatalf("second upload answered before the lock schedule: %d %s; %s", response.Code, response.Body.String(), trace.since(before))
		default:
		}
		if typedAuthorBlockedBy(t, ctx, rig.database, two.pid, one.pid) {
			return false, true
		}
		queued, err := storetest.QueuedBehind(ctx, two.gate.Tx, two.pid)
		if err != nil {
			t.Fatal(err)
		}
		return true, queued
	})
	if opposite {
		var others []string
		var oppositeProbes []typedAuthorNodeProbe
		for index, person := range people {
			if index != held {
				others = append(others, person)
				oppositeProbes = append(oppositeProbes, startTypedAuthorNodeProbe(t, ctx, rig.database, person))
			}
		}
		oppositeHeld := testwait.Until(t, "the opposite person row to be held by the second upload before either gate is released", func() (int, bool) {
			for index, probe := range oppositeProbes {
				if typedAuthorBlockedBy(t, ctx, rig.database, probe.pid, two.pid) {
					return index, true
				}
			}
			return -1, false
		})
		t.Logf("opposite-held evidence: second writer %s backend %d holds person:%s; probe backend %d waits on it in pg_locks",
			two.login, two.pid, others[oppositeHeld], oppositeProbes[oppositeHeld].pid)
		for index, probe := range oppositeProbes {
			if index == oppositeHeld {
				probe.stop(t)
			} else {
				probe.finish(t)
			}
		}
		one.gate.Release()
		testwait.Until(t, "the first upload to wait on the opposite row the second upload holds", func() (bool, bool) {
			blocked := typedAuthorBlockedBy(t, ctx, rig.database, one.pid, two.pid)
			return blocked, blocked
		})
		two.gate.Release()
	} else {
		if held != 0 {
			t.Errorf("first node = person:%s, want person:%s in byte order", people[held], typedAuthorByteLower)
		}
		one.gate.Release()
		two.gate.Release()
	}
	for index := range writers {
		writer := &writers[index]
		response := testwait.Receive(t, writer.login+"'s upload to finish", writer.done)
		if response.Code != http.StatusCreated {
			t.Errorf("%s's upload = %d %s; refused statements:\n%s", writer.login, response.Code, response.Body.String(), trace.since(before))
		}
	}
	if opposite {
		refused := trace.since(before)
		if !strings.Contains(refused, "SQLSTATE 40P01") && !strings.Contains(refused, "SQLSTATE 55P03") {
			t.Errorf("opposite-held schedule produced neither a deadlock nor a lock timeout: %s", refused)
		}
		t.Fatalf("the uploads took opposite person rows before their gates; refused statements:\n%s", refused)
	}
	for index := range writers {
		requireTypedAuthorRolesAndFacts(t, ctx, rig, &writers[index], bound)
	}
	storetest.RequireNoMarkedCause(t, rig.database, "both typed-author uploads")
}

func requireTypedAuthorPersonVisibility(t *testing.T, ctx context.Context, rig *brokerTokenRig, writer *typedAuthorWriter, want int) {
	t.Helper()
	viewer := personViewer(t, rig.database, writer.login)
	if !viewer.Restricted || viewer.Open || !viewer.SeesProject("LOCK") {
		t.Fatalf("later writer %s resolves %+v, want a limited member of LOCK", writer.login, viewer)
	}
	viewed := store.WithViewer(ctx, viewer)
	var nodes, ties int
	if err := rig.deps.Store.Pool.QueryRow(viewed, `select count(*) from graph_nodes
		where kind = 'person' and id = $1`, typedAuthorStoredPerson).Scan(&nodes); err != nil || nodes != want {
		t.Fatalf("%s reads %d nodes of retained person %s (%v), want %d", writer.login, nodes, typedAuthorStoredPerson, err, want)
	}
	if err := rig.deps.Store.Pool.QueryRow(viewed, `select count(*) from graph_tuples
		where from_kind = 'block' and from_id = $1 and kind = 'decided_by'
		and to_kind = 'person' and to_id = $2 and asserted`,
		writer.document.RefKey+"#d3", typedAuthorStoredPerson).Scan(&ties); err != nil || ties != want {
		t.Fatalf("%s reads %d decided_by ties to retained person %s (%v), want %d", writer.login, ties, typedAuthorStoredPerson, err, want)
	}
	var retained bool
	if err := rig.database.Pool.QueryRow(ctx, `select state = 'live' and supertag = 'decision' from graph_nodes
		where kind = 'block' and id = $1`, writer.document.RefKey+"#d3").Scan(&retained); err != nil || !retained {
		t.Fatalf("the stored person's block is retained live under its decision type = %t (%v), want true", retained, err)
	}
}

const (
	typedAuthorGateClass    = 6168
	typedAuthorByteLower    = "ann-b@example.com"
	typedAuthorByteUpper    = "anna@example.com"
	typedAuthorAfter        = "zoe@example.com"
	typedAuthorStoredPerson = "annc@example.com"
)

func installTypedAuthorNodeGate(t *testing.T, database *store.Store, first, second uint32) {
	t.Helper()
	for _, sql := range []string{
		`create table typed_author_node_writes (pid integer, kind text, id text, writer name, scoped boolean)`,
		`grant insert on typed_author_node_writes to dispatch_app`,
		`create table typed_author_tuple_writes (
			pid integer, from_kind text, from_id text, kind text, to_kind text, to_id text,
			source_event bigint, writer name)`,
		`grant insert on typed_author_tuple_writes to dispatch_app`,
		fmt.Sprintf(`create function typed_author_node_gate() returns trigger language plpgsql as $$
		declare first_person text;
		begin
			if pg_backend_pid() not in (%d, %d) then return new; end if;
			insert into typed_author_node_writes values (pg_backend_pid(), new.kind, new.id, current_user,
				new.project_key is not null or new.parties is not null);
			if new.kind <> 'person' then return new; end if;
			first_person := nullif(current_setting('dispatch_test.first_person', true), '');
			if first_person is null then
				perform set_config('dispatch_test.first_person', new.id, true);
			elsif first_person <> new.id then
				perform pg_advisory_xact_lock_shared(%d, pg_backend_pid());
			end if;
			return new;
		end $$`, first, second, typedAuthorGateClass),
		`create trigger typed_author_node_gate before insert on graph_nodes
			for each row execute function typed_author_node_gate()`,
		fmt.Sprintf(`create function typed_author_tuple_role() returns trigger language plpgsql as $$
		begin
			if pg_backend_pid() in (%d, %d) then
				insert into typed_author_tuple_writes values (pg_backend_pid(), new.from_kind, new.from_id,
					new.kind, new.to_kind, new.to_id, new.source_event, current_user);
			end if;
			return new;
		end $$`, first, second),
		`create trigger typed_author_tuple_role before insert on graph_tuples
			for each row execute function typed_author_tuple_role()`,
	} {
		if _, err := database.Pool.Exec(t.Context(), sql); err != nil {
			t.Fatalf("install the person-node gate: %v", err)
		}
	}
}

type typedAuthorNodeProbe struct {
	pid    uint32
	done   <-chan error
	cancel context.CancelFunc
}

func startTypedAuthorNodeProbe(t *testing.T, ctx context.Context, database *store.Store, login string) typedAuthorNodeProbe {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pid := conn.Conn().PgConn().PID()
	done := make(chan error, 1)
	go func() {
		err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			var held int
			return tx.QueryRow(ctx, `select 1 from graph_nodes where kind = 'person' and id = $1 for no key update`, login).Scan(&held)
		})
		done <- err
		// A completed probe keeps its backend until its result is read, or the other probe
		// could reuse its pid and make a wait on one person look like a wait on the other.
		<-ctx.Done()
		conn.Release()
	}()
	return typedAuthorNodeProbe{pid: pid, done: done, cancel: cancel}
}

func (probe typedAuthorNodeProbe) finish(t *testing.T) {
	t.Helper()
	defer probe.cancel()
	if err := testwait.Receive(t, fmt.Sprintf("person-node probe backend %d to finish", probe.pid), probe.done); err != nil {
		t.Fatalf("person-node probe: %v", err)
	}
}

func (probe typedAuthorNodeProbe) stop(t *testing.T) {
	t.Helper()
	probe.cancel()
	if err := testwait.Receive(t, fmt.Sprintf("held person-node probe backend %d to stop", probe.pid), probe.done); !errors.Is(err, context.Canceled) {
		t.Fatalf("stop the held person-node probe: %v, want context.Canceled", err)
	}
}

func typedAuthorBlockedBy(t *testing.T, ctx context.Context, database *store.Store, waiter, holder uint32) bool {
	t.Helper()
	var blocked bool
	if err := database.Pool.QueryRow(ctx, `with recursive waiting(pid) as (
		select l.pid from pg_locks l join pg_stat_activity a using (pid)
		where not l.granted and a.datname = current_database()
		and $2::integer = any(pg_blocking_pids(l.pid))
		union
		select l.pid from pg_locks l join pg_stat_activity a using (pid)
		join waiting w on w.pid = any(pg_blocking_pids(l.pid))
		where not l.granted and a.datname = current_database()
	) select exists (select 1 from waiting where pid = $1)`, waiter, holder).Scan(&blocked); err != nil {
		t.Fatal(err)
	}
	return blocked
}

func requireTypedAuthorRolesAndFacts(t *testing.T, ctx context.Context, rig *brokerTokenRig, writer *typedAuthorWriter, bound int) {
	t.Helper()
	rows, err := rig.database.Pool.Query(ctx, `select kind, id, writer = 'dispatch_app', scoped
		from typed_author_node_writes where pid = $1`, writer.pid)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for rows.Next() {
		var kind, id string
		var request, scoped bool
		if err := rows.Scan(&kind, &id, &request, &scoped); err != nil {
			t.Fatal(err)
		}
		if (kind == "person" || kind == "session") && scoped {
			t.Errorf("%s's actual author producer gave %s:%s scope", writer.login, kind, id)
		}
		wantRequest := true
		for _, author := range writer.authors {
			if kind == "session" && id == author.session || kind == "person" && id == author.owner {
				wantRequest = false
			}
		}
		if request != wantRequest {
			t.Errorf("%s's node %s:%s ran as request = %t, want %t", writer.login, kind, id, request, wantRequest)
		}
		seen[kind+":"+id] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	expected := []string{"person:" + typedAuthorByteLower, "person:" + typedAuthorByteUpper, "person:" + typedAuthorAfter,
		"person:" + typedAuthorStoredPerson, "block:" + writer.document.RefKey + "#d1"}
	for _, author := range writer.authors {
		if author.session != "" {
			expected = append(expected, "session:"+author.session)
		}
	}
	for _, node := range expected {
		if !seen[node] {
			t.Errorf("%s's upload never attempted node %s", writer.login, node)
		}
	}
	var cause int64
	if err := rig.database.Pool.QueryRow(ctx, `select id from events
		where type = 'artifact.version' and payload->>'artifact_id' = $1
		and (payload->'version'->>'number')::int = 4`, writer.document.ID).Scan(&cause); err != nil {
		t.Fatalf("read the upload's version event: %v", err)
	}
	facts := []struct {
		fromKind, fromID, kind, toKind, toID string
		request                              bool
	}{
		{"block", writer.document.RefKey + "#d1", graphstore.TupleDecidedBy, "person", writer.login, false},
		{"block", writer.document.RefKey + "#d1", graphstore.AttributeState, "value", "live", true},
	}
	for _, author := range writer.authors {
		if author.session == "" {
			continue
		}
		facts = append(facts, struct {
			fromKind, fromID, kind, toKind, toID string
			request                              bool
		}{"session", author.session, graphstore.TupleAliasOf, "person", author.owner, false})
	}
	for _, fact := range facts {
		var count, rightRole int
		if err := rig.database.Pool.QueryRow(ctx, `select count(*),
			count(*) filter (where (writer = 'dispatch_app') = $8)
			from typed_author_tuple_writes
			where pid = $1 and from_kind = $2 and from_id = $3 and kind = $4
			and to_kind = $5 and to_id = $6 and source_event = $7`,
			writer.pid, fact.fromKind, fact.fromID, fact.kind, fact.toKind, fact.toID, cause, fact.request).Scan(&count, &rightRole); err != nil || count != 1 || rightRole != 1 {
			t.Errorf("%s's tuple %+v was attempted %d times, %d under its required role (%v), want 1 and 1",
				writer.login, fact, count, rightRole, err)
		}
		if err := rig.database.Pool.QueryRow(ctx, `select count(*) from graph_tuples
			where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $4 and to_id = $5
			and asserted and source_event = $6`, fact.fromKind, fact.fromID, fact.kind, fact.toKind, fact.toID, cause).Scan(&count); err != nil || count != 1 {
			t.Errorf("%s's committed fact %+v has %d assertions caused by event %d (%v), want 1", writer.login, fact, count, cause, err)
		}
	}
	viewed := store.WithViewer(ctx, personViewer(t, rig.database, writer.login))
	for _, author := range writer.authors {
		var retained int
		kind, id := "session", author.session
		if id == "" {
			kind, id = "person", author.owner
		}
		if err := rig.database.Pool.QueryRow(ctx, `select count(*) from graph_tuples
			where from_kind = 'block' and from_id = $1 and kind = 'decided_by'
			and to_kind = $2 and to_id = $3 and asserted and source_event > 0`,
			writer.document.RefKey+"#"+author.block, kind, id).Scan(&retained); err != nil || retained != 1 {
			t.Errorf("retained decision %s holds %d caused decided_by facts (%v), want its original one", author.block, retained, err)
		}
		if author.session == "" {
			continue
		}
		var hidden int
		if err := rig.deps.Store.Pool.QueryRow(viewed, `select count(*) from graph_nodes where kind = 'session' and id = $1`, author.session).Scan(&hidden); err != nil || hidden != 0 {
			t.Errorf("the edit exposed %d retained session nodes (%v), want none", hidden, err)
		}
	}
	requireTypedAuthorPersonVisibility(t, ctx, rig, writer, 0)
	indexed := blockIndexVersion(t, rig.database, writer.document.ID)
	if bound == 1 && indexed != nil || bound != 1 && (indexed == nil || *indexed != 4) {
		t.Errorf("block index at bound %d = %v, want version 4 only below the deferral bound", bound, indexed)
	}
}
