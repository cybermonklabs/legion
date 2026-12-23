//go:build bazel

package main

import (
	"fmt"
	"maps"
	"testing"
)

// Give unqualified replay queries valid, empty tables, so a wrong schema returns no rows rather
// than a missing-table error.
const replayShadowTestSchema = `
create table %[1]s.loadtest_replay_ids (
  kind text not null, logged_id text not null, local_id text not null, primary key (kind, logged_id));
create table %[1]s.loadtest_replay_anchors (
  kind text not null, logged_id text not null, local_id text not null, logged_doc text not null,
  branch text not null, block_id text not null, span_start int not null, span_end int not null,
  quote_at int not null default -1, primary key (kind, logged_id));`

func TestReplaySeedReadsPublicUnderAShadowingUserSchema(t *testing.T) {
	pool, dsn := seedTestDB(t)
	shadowed, schema := shadowSeedTestDB(t, pool, dsn)
	seedTestExec(t, pool, fmt.Sprintf(replayShadowTestSchema, schema))
	seedTestExec(t, shadowed, replayIDsDDL)
	ctx := t.Context()

	var madeSchema bool
	if err := shadowed.QueryRow(ctx, `select exists (select 1 from pg_namespace where nspname = 'loadtest')`).Scan(&madeSchema); err != nil {
		t.Fatal(err)
	}
	if madeSchema {
		t.Fatal("the replay created a separate loadtest schema")
	}
	ids, err := loadIDStore(ctx, shadowed)
	if err != nil {
		t.Fatalf("load replay ids under the shadow: %v", err)
	}
	if n := ids.len(); n != 0 {
		t.Fatalf("a fresh replay map has %d rows, want none", n)
	}
	wantIDs := map[[2]string]string{
		{idArtifact, "d1"}: "local-d1", {idComment, "c1"}: "local-c1", {idAsk, "a1"}: "local-a1",
	}
	for key, local := range wantIDs {
		if err := ids.put(ctx, key[0], key[1], local); err != nil {
			t.Fatalf("write %v under the shadow: %v", key, err)
		}
	}
	seeder := &replaySeeder{pool: shadowed, rules: map[string]int{}}
	doc := &issueDoc{a: &replayArtifact{ID: "d1", Kind: "doc"}, local: "local-d1"}
	if err := seeder.recordAnchor(ctx, idComment, "c1", "local-c1", doc,
		anchorChoice{Branch: ruleInBlock, BlockID: "b1", Start: 11, End: 42}); err != nil {
		t.Fatalf("write comment anchor under the shadow: %v", err)
	}
	occurrence := 1
	if err := seeder.recordAnchor(ctx, idAsk, "a1", "local-a1", doc,
		anchorChoice{Branch: ruleLoggedQuote, BlockID: "b2", Start: 50, End: 90, Occurrence: &occurrence, QuoteAt: 61}); err != nil {
		t.Fatalf("write ask anchor under the shadow: %v", err)
	}

	var shadowIDs, publicIDs, shadowAnchors, publicAnchors int
	if err := shadowed.QueryRow(ctx, `select (select count(*) from loadtest_replay_ids), (select count(*) from public.loadtest_replay_ids),
		(select count(*) from loadtest_replay_anchors), (select count(*) from public.loadtest_replay_anchors)`).
		Scan(&shadowIDs, &publicIDs, &shadowAnchors, &publicAnchors); err != nil {
		t.Fatal(err)
	}
	if shadowIDs != 0 || publicIDs != 3 || shadowAnchors != 0 || publicAnchors != 2 {
		t.Fatalf("shadow/public replay ids = %d/%d, anchors = %d/%d; want 0/3 and 0/2",
			shadowIDs, publicIDs, shadowAnchors, publicAnchors)
	}
	got, err := readReplayIDs(ctx, shadowed)
	if err != nil {
		t.Fatalf("read replay ids under the shadow: %v", err)
	}
	if !maps.Equal(got, wantIDs) {
		t.Errorf("replay ids under the shadow = %v, want %v", got, wantIDs)
	}
	anchors, err := readReplayAnchors(ctx, shadowed)
	if err != nil {
		t.Fatalf("read replay anchors under the shadow: %v", err)
	}
	wantAnchors := map[[2]string]anchorRow{
		{idComment, "c1"}: {ruleInBlock, 11, 42, -1},
		{idAsk, "a1"}:     {ruleLoggedQuote, 50, 90, 61},
	}
	if !maps.Equal(anchors, wantAnchors) {
		t.Errorf("replay anchors under the shadow = %v, want %v", anchors, wantAnchors)
	}
	resumed, err := loadIDStore(ctx, shadowed)
	if err != nil {
		t.Fatalf("resume replay under the shadow: %v", err)
	}
	if local, ok := resumed.get(idComment, "c1"); !ok || local != "local-c1" {
		t.Errorf("the resumed replay mapped c1 to %q (found %t), want local-c1", local, ok)
	}

	// Give both schemas a valid tuple log. An unqualified read would return a
	// different answer, not a missing-table error.
	seedTestExec(t, pool, fmt.Sprintf(`
		create table public.asks (
			id text, state text, answer jsonb, node_kind text, block_artifact_id text, block_id text);
		create table public.graph_tuples (
			seq bigint, from_kind text, from_id text, kind text, to_kind text, to_id text, asserted boolean);
		create table %[1]s.asks (like public.asks);
		create table %[1]s.graph_tuples (like public.graph_tuples);
		insert into public.asks values ('ask-1', 'open', null, 'ask', 'doc-1', 'block-1');
		insert into public.graph_tuples values
			(1, 'ask', 'ask-1', 'answer_state', 'value', 'answered', true),
			(2, 'ask', 'ask-1', 'answer', 'value', 'public answer', true);
		insert into %[1]s.graph_tuples values
			(1, 'ask', 'ask-1', 'answer_state', 'value', 'answered', true),
			(2, 'ask', 'ask-1', 'answer', 'value', 'shadow answer', true);
	`, schema))
	conn, err := shadowed.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	served, err := servedAnswers(ctx, conn.Conn(), "doc-1")
	if err != nil {
		t.Fatalf("read served answers under the shadow: %v", err)
	}
	answer := served["block-1"]
	if len(served) != 1 || answer.state != "answered" || answer.text == nil {
		t.Fatalf("served answers under the shadow = %v, want one answered block-1 with text", served)
	}
	if *answer.text != "public answer" {
		t.Errorf("served answer under the shadow = %q, want public answer", *answer.text)
	}
}
