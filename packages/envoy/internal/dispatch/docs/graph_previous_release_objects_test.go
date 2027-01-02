package docs

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

const rollSession = "ses_rolled_conversation"

func TestARowThePreviousReleaseWritesDuringARollGetsItsNodeFromTheTick(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	facts.LetRowsDiffer(t, database.Pool)
	ctx := context.Background()
	appendIssueEvent(t, database)

	joined := awaitedBlockIndexTick(t, service)
	if joined.AnotherBuild || joined.ObjectNodes != 2 {
		t.Fatalf("the process's first tick wrote %d object node(s) and found another build %t, want the nodes of CORE-1 and CORE-2 and no other build",
			joined.ObjectNodes, joined.AnotherBuild)
	}
	requireProjectComplete(t, database, nil, "after the process's first tick")
	if alone := awaitedBlockIndexTick(t, service); alone.ObjectNodes != 0 {
		t.Fatalf("the second tick with this build serving alone wrote %d object node(s), want none", alone.ObjectNodes)
	}

	file, ask, message := writeRowsAsThePreviousRelease(t, database)
	missing := []string{"artifact " + refKeyOf(t, database, file) + ": missing", "ask " + ask + ": missing"}
	if alone := awaitedBlockIndexTick(t, service); alone.AnotherBuild || alone.ObjectNodes != 0 {
		t.Fatalf("a tick with this build serving alone wrote %d object node(s) and found another build %t, want none: the pass reads its tables whole only on a roll's tick",
			alone.ObjectNodes, alone.AnotherBuild)
	}
	requireProjectComplete(t, database, missing, "after a tick with this build serving alone")
	requireMovedComments(t, database, []string{message}, "after a tick with this build serving alone")

	registerProcess(t, database, "")
	registerProcess(t, database, previousReleaseCommit)
	roll := awaitedBlockIndexTick(t, service)
	if !roll.AnotherBuild || roll.ObjectNodes != 3 {
		t.Errorf("the tick with the release before serving wrote %d object node(s) and found another build %t, want the three nodes it left and another build",
			roll.ObjectNodes, roll.AnotherBuild)
	}
	requireProjectComplete(t, database, nil, "after the tick with the release before serving, with no second backfill")
	requireMovedComments(t, database, nil, "after the tick with the release before serving, with no second backfill")
	for _, want := range []struct {
		kind, id, project string
		parties           []string
	}{
		{graphstore.KindArtifact, file, "", []string{"session:" + rollSession}},
		{graphstore.KindAsk, ask, "CORE", nil},
		{graphstore.KindComment, message, "", []string{"person:alice", "session:" + rollSession}},
	} {
		id := want.id
		if want.kind == graphstore.KindArtifact {
			id = refKeyOf(t, database, file)
		}
		node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, want.kind, id)
		if err != nil || !held || node.State != graphstore.StateLive || node.Project != want.project ||
			!slices.Equal(slices.Sorted(slices.Values(node.Parties)), want.parties) {
			t.Errorf("the node of %s %s is %+v (held %t, %v), want it live in project %q between %v", want.kind, id, node, held, err, want.project, want.parties)
		}
	}
}

func TestARowThePreviousReleaseCreatesWhileItHoldsTheLeaseGetsItsNodeFromTheNextTick(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	facts.LetRowsDiffer(t, database.Pool)
	ctx := context.Background()
	appendIssueEvent(t, database)
	if joined := awaitedBlockIndexTick(t, service); joined.ObjectNodes != 2 {
		t.Fatalf("the process's first tick wrote %d object node(s), want the nodes of CORE-1 and CORE-2", joined.ObjectNodes)
	}
	if alone := awaitedBlockIndexTick(t, service); alone.AnotherBuild || alone.ObjectNodes != 0 {
		t.Fatalf("the second tick with this build serving alone wrote %d object node(s) and found another build %t, want neither",
			alone.ObjectNodes, alone.AnotherBuild)
	}
	requireProjectComplete(t, database, nil, "before the release before serves")

	registerProcess(t, database, "")
	previousLeaves := registerProcess(t, database, previousReleaseCommit)
	created := createRowsAsThePreviousRelease(t, database)
	previousLeaves()

	forced, err := database.Pool.Exec(ctx, `update block_index_event_cursors set another_build_seen = false`)
	if err != nil || forced.RowsAffected() == 0 {
		t.Fatalf("force another_build_seen false on every cursor row: %d row(s), %v; want this build's cursor row at least", forced.RowsAffected(), err)
	}
	tick := awaitedBlockIndexTick(t, service)
	if tick.AnotherBuild || tick.ObjectNodes != len(created) {
		t.Errorf("the first tick after the release before left wrote %d object node(s) and found another build %t, want the %d nodes it left and no other build",
			tick.ObjectNodes, tick.AnotherBuild, len(created))
	}
	requireProjectComplete(t, database, nil, "after the first tick once the release before, which held the lease while it served, left, with no second backfill")
	for _, want := range created {
		node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, want.kind, want.id)
		if err != nil || !held || node.State != graphstore.StateLive || node.Project != want.project ||
			!slices.Equal(slices.Sorted(slices.Values(node.Parties)), want.parties) {
			t.Errorf("the node of %s %s is %+v (held %t, %v), want it live in project %q between %v", want.kind, want.id, node, held, err, want.project, want.parties)
		}
	}
	if next := awaitedBlockIndexTick(t, service); next.ObjectNodes != 0 {
		t.Errorf("the tick after that wrote %d object node(s), want none: every event after its cursor names a row that holds its node", next.ObjectNodes)
	}
}

func TestARowNoEventNamesGetsItsNodeOnceTheObjectPassIntervalPasses(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	facts.LetRowsDiffer(t, database.Pool)
	fake := clocktest.New(time.Now())
	service.now = fake.Now
	appendIssueEvent(t, database)
	if joined := awaitedBlockIndexTick(t, service); joined.ObjectNodes != 2 {
		t.Fatalf("the process's first tick wrote %d object node(s), want the nodes of CORE-1 and CORE-2", joined.ObjectNodes)
	}
	file, ask, message := writeRowsAsThePreviousRelease(t, database)
	missing := []string{"artifact " + refKeyOf(t, database, file) + ": missing", "ask " + ask + ": missing"}
	if alone := awaitedBlockIndexTick(t, service); alone.ObjectNodes != 0 {
		t.Fatalf("a tick within the interval wrote %d object node(s), want none", alone.ObjectNodes)
	}
	another := blockIndexProcess(t, database, "")
	another.now = fake.Now
	if started := awaitedBlockIndexTick(t, another); started.ObjectNodes != 0 {
		t.Fatalf("the first tick of a second process of the build wrote %d object node(s) within the interval, want none: one pass serves all processes of a build", started.ObjectNodes)
	}
	requireProjectComplete(t, database, missing, "within the interval of the build's last pass")
	requireMovedComments(t, database, []string{message}, "within the interval of the build's last pass")

	fake.Advance(objectPassInterval)
	if due := awaitedBlockIndexTick(t, service); due.AnotherBuild || due.ObjectNodes != 3 {
		t.Errorf("the tick once the interval passed wrote %d object node(s) and found another build %t, want the three rows' nodes and no other build",
			due.ObjectNodes, due.AnotherBuild)
	}
	requireProjectComplete(t, database, nil, "once the interval passed, with no second backfill")
	requireMovedComments(t, database, nil, "once the interval passed, with no second backfill")
	var later string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'rolled-later-png', 'rolled-later.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning ref_key
	`, rollSession).Scan(&later); err != nil {
		t.Fatalf("upload a second conversation file as the release before: %v", err)
	}
	if next := awaitedBlockIndexTick(t, service); next.ObjectNodes != 0 {
		t.Errorf("the tick after the interval's pass wrote %d object node(s), want none: the next pass is an interval away", next.ObjectNodes)
	}
	requireProjectComplete(t, database, []string{"artifact " + later + ": missing"}, "within the interval of the pass that wrote the three")
}

type createdRow struct {
	kind, id, project string
	parties           []string
}

func createRowsAsThePreviousRelease(t *testing.T, database *store.Store) []createdRow {
	t.Helper()
	ctx := context.Background()
	var spec, document, ask, message string
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('CORE-3', 'CORE', 3, 'Created during the roll', '{"kind":"user","id":"alice"}', 'W')
		`); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ('CORE-3', 'CORE', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
			returning ref_key
		`).Scan(&spec); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			insert into events (issue_key, seq, type, actor, payload, notify)
			values ('CORE-3', 1, 'issue.created', '{"kind":"user","id":"alice"}',
			        '{"key":"CORE-3","project":"CORE","title":"Created during the roll"}', false)
		`)
		return err
	}); err != nil {
		t.Fatalf("create issue CORE-3 and its spec as the release before: %v", err)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		var id string
		if err := tx.QueryRow(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ('CORE-1', 'CORE', 'rolled', 'rolled.md', 'doc', false, '{"kind":"user","id":"alice"}')
			returning id::text, ref_key
		`).Scan(&id, &document); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			insert into events (issue_key, seq, type, actor, payload, notify)
			select 'CORE-1', coalesce(max(seq), 0) + 1, 'artifact.created', '{"kind":"user","id":"alice"}',
			       jsonb_build_object('artifact', jsonb_build_object('id', $1::text, 'issue_key', 'CORE-1',
			           'project', 'CORE', 'slug', 'rolled', 'name', 'rolled.md', 'kind', 'doc')), false
			from events where issue_key = 'CORE-1'
		`, id)
		return err
	}); err != nil {
		t.Fatalf("upload a document of CORE-1 as the release before: %v", err)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			insert into asks (issue_key, author, question) values ('CORE-1', '{"kind":"user","id":"alice"}', 'Created during the roll?')
			returning id::text
		`).Scan(&ask); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			insert into events (issue_key, seq, type, actor, payload, notify)
			select 'CORE-1', coalesce(max(seq), 0) + 1, 'ask.opened', '{"kind":"user","id":"alice"}',
			       jsonb_build_object('id', $1::text, 'issue_key', 'CORE-1', 'question', 'Created during the roll?'), false
			from events where issue_key = 'CORE-1'
		`, ask)
		return err
	}); err != nil {
		t.Fatalf("open an ask on CORE-1 as the release before: %v", err)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			insert into messages (issue_key, author, body, target) values (null, '{"kind":"user","id":"alice"}', 'During the roll.', 'session:' || $1)
			returning id::text
		`, rollSession).Scan(&message); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			insert into events (seq, type, actor, payload, notify)
			values (0, 'message.created', '{"kind":"user","id":"alice"}',
			        jsonb_build_object('id', $1::text, 'body', 'During the roll.', 'target', 'session:' || $2::text), false)
		`, message, rollSession)
		return err
	}); err != nil {
		t.Fatalf("send a direct message as the release before: %v", err)
	}
	return []createdRow{
		{kind: graphstore.KindIssue, id: "CORE-3", project: "CORE"},
		{kind: graphstore.KindArtifact, id: spec, project: "CORE"},
		{kind: graphstore.KindArtifact, id: document, project: "CORE"},
		{kind: graphstore.KindAsk, id: ask, project: "CORE"},
		{kind: graphstore.KindComment, id: message, parties: []string{"person:alice", "session:" + rollSession}},
	}
}

func writeRowsAsThePreviousRelease(t *testing.T, database *store.Store) (file, ask, message string) {
	t.Helper()
	ctx := context.Background()
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'rolled-png', 'rolled.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text
	`, rollSession).Scan(&file); err != nil {
		t.Fatalf("upload the conversation's file as the release before: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `
		insert into asks (issue_key, author, question) values ('CORE-1', '{"kind":"user","id":"alice"}', 'Does the roll keep it?')
		returning id::text
	`).Scan(&ask); err != nil {
		t.Fatalf("open the ask as the release before: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `
		insert into messages (issue_key, author, body, target) values (null, '{"kind":"user","id":"alice"}', 'Directly.', 'session:' || $1)
		returning id::text
	`, rollSession).Scan(&message); err != nil {
		t.Fatalf("send the direct message as the release before: %v", err)
	}
	return file, ask, message
}

func refKeyOf(t *testing.T, database *store.Store, id string) string {
	t.Helper()
	var ref string
	if err := database.Pool.QueryRow(context.Background(), `select ref_key from artifacts where id = $1::uuid`, id).Scan(&ref); err != nil {
		t.Fatalf("read the address of artifact %s: %v", id, err)
	}
	return ref
}

func requireProjectComplete(t *testing.T, database *store.Store, want []string, when string) {
	t.Helper()
	incomplete, err := graphcensus.ProjectIncomplete(context.Background(), database.Pool, nil)
	if err != nil {
		t.Fatalf("take the project census %s: %v", when, err)
	}
	var named []string
	for _, line := range incomplete {
		for _, row := range want {
			if len(line) >= len(row) && line[:len(row)] == row {
				named = append(named, row)
			}
		}
	}
	if len(incomplete) != len(want) || len(named) != len(want) {
		t.Fatalf("the project census names %q %s, want exactly %q", incomplete, when, want)
	}
}

func requireMovedComments(t *testing.T, database *store.Store, want []string, when string) {
	t.Helper()
	ctx := context.Background()
	census, err := graphcensus.ProjectCensus(ctx, database.Pool)
	if err != nil {
		t.Fatalf("take the project census %s: %v", when, err)
	}
	for _, kind := range census {
		if kind.Kind == graphstore.KindComment && kind.Moved != int64(len(want)) {
			t.Fatalf("the project census counts %d moved comment(s) naming no node %s, want %d", kind.Moved, when, len(want))
		}
	}
	rows, err := database.Pool.Query(ctx, `select id::text from comments where moved and node_kind is null order by id`)
	if err != nil {
		t.Fatalf("read the moved comments naming no node %s: %v", when, err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scan the moved comments naming no node %s: %v", when, err)
	}
	expected := slices.Clone(want)
	slices.Sort(expected)
	if !slices.Equal(got, expected) {
		t.Fatalf("moved comments naming no node %s are %q, want %q", when, got, expected)
	}
}

func requireTheRollTicksObjectPassLockOrder(t *testing.T) {
	database, _ := blockIndexService(t)
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	now := time.Now()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, []graphstore.Node{
			graphstore.IssueNode("CORE-1", "CORE", alice, now), graphstore.IssueNode("CORE-2", "CORE", alice, now),
		}, nil)
	}); err != nil {
		t.Fatalf("write the issues' nodes: %v", err)
	}
	var document, ref string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('CORE-1', 'CORE', 'rolled', 'rolled.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text, ref_key
	`).Scan(&document, &ref); err != nil {
		t.Fatalf("upload the document as the release before: %v", err)
	}
	var created int64
	if err := database.Pool.QueryRow(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify)
		select 'CORE-1', coalesce(max(seq), 0) + 1, 'artifact.created', '{"kind":"user","id":"alice"}',
		       jsonb_build_object('artifact', jsonb_build_object('id', $1::text, 'issue_key', 'CORE-1')), false
		from events where issue_key = 'CORE-1'
		returning id
	`, document).Scan(&created); err != nil {
		t.Fatalf("append the upload's event as the release before: %v", err)
	}
	registerProcess(t, database, previousReleaseCommit)

	ticker := storetest.SingleConnection(t, database)
	service := blockIndexProcess(t, ticker, "")
	var pid uint32
	if err := ticker.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the tick's backend: %v", err)
	}
	awaited, cancelAwait := context.WithTimeout(ctx, time.Minute)
	defer cancelAwait()
	if _, err := service.blockIndexHorizon().Await(awaited); err != nil {
		t.Fatalf("await the event log's safe horizon: %v", err)
	}

	owner := lockstep.HoldOwner(t, database, &lockstep.Hold{
		Name: "issue CORE-1's owner lock", Step: lockstep.StepOwner, Taken: true,
		Statement: lockstep.OwnerLockStatement,
		Unlocked:  []string{"graph_nodes", "graph_tuples", "block_index_event_cursors", "document_block_versions"},
	}, store.IssueOwner("CORE-1"))
	node := lockstep.Hold{
		Name: ref + "'s node row", Step: lockstep.StepNode, Taken: true,
		Kind: graphstore.KindArtifact, ID: ref, Statement: "insert into graph_nodes (",
	}
	lockstep.Begin(t, database, &node)
	if err := graphstore.Write(ctx, node.Tx, []graphstore.Node{graphstore.ArtifactNode(ref, "CORE", "", alice, now)}, nil); err != nil {
		t.Fatalf("hold %s: %v", node.Name, err)
	}
	state := lockstep.Hold{Name: ref + "'s state tuple", Step: lockstep.StepTuple, Taken: true, Statement: "with written as ("}
	lockstep.Begin(t, database, &state)
	if err := graphstore.Write(ctx, state.Tx, nil, []graphstore.Tuple{{
		FromKind: graphstore.KindArtifact, FromID: ref, Attribute: graphstore.AttributeState,
		ToKind: graphstore.KindValue, ToID: graphstore.StateLive,
		At: now, Who: alice, SourceEvent: created, Asserted: true,
	}}); err != nil {
		t.Fatalf("hold %s: %v", state.Name, err)
	}
	project := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "project CORE's row", Step: lockstep.StepEvent},
		`select 1 from projects where key = $1 for update`, "CORE")

	running, stop := context.WithTimeout(ctx, 2*lockstep.Wait)
	defer stop()
	done := make(chan error, 1)
	var tick ObjectNodesTick
	go func() {
		var err error
		tick, err = service.ReconcileObjectNodes(running)
		done <- err
	}()
	lockstep.Follow(t, database, "the roll tick's object pass", pid, done, []*lockstep.Hold{owner, &node, &state, project})

	if tick.ObjectNodes != 1 {
		t.Errorf("the object pass wrote %d object node(s), want the document's node", tick.ObjectNodes)
	}
	held, found, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindArtifact, ref)
	if err != nil || !found || held.State != graphstore.StateLive || held.Project != "CORE" || held.SourceEvent != created {
		t.Errorf("the node of %s is %+v (held %t, %v), want it live in CORE under event %d: the run the test followed is not one that committed",
			ref, held, found, err, created)
	}
}
