package main

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// copyEventPayloadNumbersSQL is every number in every event's payload, with its event's id and
// type and its JSON path: each step .key, or [] for an array's element.
const copyEventPayloadNumbersSQL = `
	with recursive walk(id, type, path, value) as (
		select e.id, e.type, '', e.payload from events e
		union all
		select w.id, w.type, w.path || c.step, c.value
		from walk w cross join lateral (
			select '.' || k.key as step, k.value
			from jsonb_each(case when jsonb_typeof(w.value) = 'object' then w.value else '{}'::jsonb end) k
			union all
			select '[]', a.value
			from jsonb_array_elements(case when jsonb_typeof(w.value) = 'array' then w.value else '[]'::jsonb end) a
		) c
	)
	select id, type, path, (value #>> '{}')::numeric as v from walk where jsonb_typeof(value) = 'number'`

// eventPayloadIDPath is one place, in the payloads of one event type, that holds event ids.
type eventPayloadIDPath struct{ Type, Path string }

func (p eventPayloadIDPath) String() string { return p.Type + " payload" + p.Path }

// eventPayloadIDPaths are the places in events' payloads that hold event ids on database: each
// path, by event type, whose every number stands above copyEventIDFloor and is the id of an
// event.
func eventPayloadIDPaths(t *testing.T, ctx context.Context, database *store.Store) []eventPayloadIDPath {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select n.type, n.path
		from (`+copyEventPayloadNumbersSQL+`) n
		left join events x on x.id = n.v
		group by 1, 2
		having count(*) = count(x.id) and min(n.v) > $1
		order by 1, 2`, copyEventIDFloor)
	if err != nil {
		t.Fatalf("read the numbers of events' payloads: %v", err)
	}
	defer rows.Close()
	var paths []eventPayloadIDPath
	for rows.Next() {
		var p eventPayloadIDPath
		if err := rows.Scan(&p.Type, &p.Path); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return paths
}

// appendLatePublication appends, through the server's broker, the references.published event a
// late block index appends for the event-id fixture's project document: the payload names the
// document's version and the event that recorded it.
func appendLatePublication(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	var document string
	var recorded *int64
	if err := database.Pool.QueryRow(ctx, `
		select a.id::text, (select min(e.id) from events e where e.artifact_id = a.id)
		from artifacts a where a.project_key = 'EVA' and a.issue_key is null and a.name = 'charter.md'`).Scan(&document, &recorded); err != nil {
		t.Fatalf("read the fixture's project document: %v", err)
	}
	if recorded == nil {
		t.Fatalf("no event recorded the fixture's project document %s", document)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := events.NewBroker().Append(ctx, tx, model.Event{
		Type: "references.published", Actor: model.Actor{Kind: "system", ID: "block-index"},
		Payload: model.ReferencesPublishedEventPayload{ArtifactID: document, Version: 1, VersionEventID: recorded},
	}); err != nil {
		t.Fatalf("append the late publication: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// appendPayloadProbes appends, through the server's broker, one event on the event-id fixture's
// issue EVA-1 for each key, whose payload holds the id of the issue's first event under the key
// at the top, in a nested object as an array, and in an object of an array.
func appendPayloadProbes(t *testing.T, ctx context.Context, database *store.Store, keys []string) {
	t.Helper()
	var first int64
	if err := database.Pool.QueryRow(ctx, `select min(id) from events where issue_key = 'EVA-1'`).Scan(&first); err != nil {
		t.Fatalf("read EVA-1's first event: %v", err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	broker := events.NewBroker()
	issue := "EVA-1"
	for _, key := range keys {
		if _, err := broker.Append(ctx, tx, model.Event{
			IssueKey: &issue, Type: "loadtest.payload_probe", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: map[string]any{
				"probe": key, key: first, "nested": map[string]any{key: []int64{first}}, "list": []any{map[string]any{key: first}},
			},
		}); err != nil {
			t.Fatalf("append the probe of %s: %v", key, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestEachReplicaEventPayloadNamesItsOwnEvents writes the event-id fixture, a late index's
// publication of its project document, and a probe event on an issue for each key that the
// server's code writes and that may hold an event's id (derivedPayloadEventIDKeys), and copies at
// multiple 3. It fails naming:
//   - each derived key whose probes, in a replica, name an event of another issue than their own
//     at the top, nested or in an array: the copy's remap (loadtest_copy.evp) does not map it;
//   - each place in the payloads the server wrote that holds event ids (eventPayloadIDPaths) under
//     a key the code derivation does not hold;
//   - each such place where more values name a clone event than the clone held, or the replicas
//     add fewer than twice as many naming their own events;
//   - each publication that names a version event of another document than its own.
func TestEachReplicaEventPayloadNamesItsOwnEvents(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeEventIDFixture(t, ctx, database)
	appendLatePublication(t, ctx, database)
	keys := derivedPayloadEventIDKeys(t)
	appendPayloadProbes(t, ctx, database, keys)
	var cloneEvents int64
	if err := database.Pool.QueryRow(ctx, `select max(id) from events`).Scan(&cloneEvents); err != nil {
		t.Fatal(err)
	}
	paths := eventPayloadIDPaths(t, ctx, database)
	t.Logf("places in events' payloads holding event ids: %v", paths)
	published := false
	named := map[eventPayloadIDPath]int64{}
	for _, p := range paths {
		published = published || p.Type == "references.published"
		steps := strings.Split(strings.ReplaceAll(p.Path, "[]", ""), ".")
		if key := steps[len(steps)-1]; !slices.Contains(keys, key) {
			t.Errorf("%s holds event ids, and %s is no key the server's code writes that may hold one (derivedPayloadEventIDKeys)", p, key)
		}
		var n int64
		if err := database.Pool.QueryRow(ctx, `select count(*) from (`+copyEventPayloadNumbersSQL+`) n where n.type = $1 and n.path = $2`, p.Type, p.Path).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", p, err)
		}
		named[p] = n
	}
	if !published {
		t.Fatal("no place in the late publication's payload holds an event id, so the test reads none of it")
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 3, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	for _, key := range keys {
		var held, other int64
		if err := database.Pool.QueryRow(ctx, `
			select count(*), count(*) filter (where v.issue_key is distinct from e.issue_key)
			from events e
			cross join lateral (values (e.payload -> $1), (e.payload -> 'nested' -> $1 -> 0), (e.payload -> 'list' -> 0 -> $1)) p(value)
			left join events v on v.id = (p.value #>> '{}')::bigint
			where e.type = 'loadtest.payload_probe' and e.payload ->> 'probe' = $1`, key).Scan(&held, &other); err != nil {
			t.Fatalf("read the probes of %s: %v", key, err)
		}
		if held != 9 || other != 0 {
			t.Errorf("%s: %d of the %d event ids its probes hold name an event of another issue than their own, want 0 of 9 (the clone's probe and its two replicas', each at the top, nested and in an array): the copy does not map %s (copyPayloadEventIDKeys)", key, other, held, key)
		}
	}
	for _, p := range paths {
		var clone, replica, unknown int64
		if err := database.Pool.QueryRow(ctx, `
			select count(*) filter (where n.v <= $3), count(*) filter (where n.v > $3), count(*) filter (where x.id is null)
			from (`+copyEventPayloadNumbersSQL+`) n
			left join events x on x.id = n.v
			where n.type = $1 and n.path = $2`, p.Type, p.Path, cloneEvents).Scan(&clone, &replica, &unknown); err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		if clone > named[p] || replica < 2*clone || unknown != 0 {
			t.Errorf("%s: %d values name a clone event and %d a replica's, %d no event; want at most the clone's %d naming a clone event, at least twice as many naming the replicas' events, none naming no event", p, clone, replica, unknown, named[p])
		}
	}
	rows, err := database.Pool.Query(ctx, `
		select e.id, e.payload->>'artifact_id', coalesce(v.artifact_id::text, '')
		from events e
		left join events v on v.id = (e.payload->>'version_event_id')::bigint
		where e.type = 'references.published'
		order by e.id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	publications := 0
	for rows.Next() {
		var id int64
		var document, recorded string
		if err := rows.Scan(&id, &document, &recorded); err != nil {
			t.Fatal(err)
		}
		publications++
		if recorded != document {
			t.Errorf("publication %d of document %s names a version event of document %q, want one of its own", id, document, recorded)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if publications != 3 {
		t.Errorf("the copy holds %d late publications, want the clone's one and its two replicas", publications)
	}
}
