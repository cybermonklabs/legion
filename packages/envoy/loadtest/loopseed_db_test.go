//go:build bazel

package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The columns loop-seed-check reads from Dispatch's markdown-schema tables.
const loopDispatchTestSchema = `
create table public.issues (key text primary key);
create table public.artifacts (id uuid primary key);
create table public.artifact_versions (
  artifact_id uuid not null references public.artifacts(id), number integer not null,
  markdown text not null, primary key(artifact_id, number));
create table public.comments (
  id uuid primary key, body text not null, anchor jsonb, reply_to uuid references public.comments(id));`

func storeLoopDispatchWrites(t *testing.T, pool *pgxpool.Pool, writes []seedDispatchWrite) {
	t.Helper()
	for _, write := range writes {
		switch write.kind {
		case "issue":
			seedTestExec(t, pool, `insert into public.issues (key) values ($1)`, write.id)
		case "part", "page", "index":
			seedTestExec(t, pool, `insert into public.artifacts (id) values ($1)`, write.id)
			seedTestExec(t, pool, `insert into public.artifact_versions (artifact_id, number, markdown) values ($1, 1, $2)`,
				write.id, write.body.Content)
		case "thread":
			seedTestExec(t, pool, `insert into public.comments (id, body, anchor) values ($1, $2, jsonb_build_object('artifact_id', $3::text))`,
				write.id, write.body.Body, write.body.Anchor.Artifact)
		case "reply":
			seedTestExec(t, pool, `insert into public.comments (id, body, reply_to) values ($1, $2, $3)`,
				write.id, write.body.Body, write.body.ReplyTo)
		}
	}
}

// Three proposals and parts; alpha supplies eight comment rows and beta two. Their text budgets
// are 24,000 and 9,000 bytes. Alpha's three review pages sum to 6,111 bytes and share one index.
var wantLoopSeedReadback = loopFound{
	Issues: 3, CommentRows: 10, ThreadBytes: 33_000, Parts: 3, ReviewPages: 3, ReviewPageBytes: 6111, ReviewIndexes: 1,
}

func readLoopSeedDB(t *testing.T, pool *pgxpool.Pool, planID string) loopFound {
	t.Helper()
	form, err := versionForm(t.Context(), pool)
	if err != nil {
		t.Fatalf("read version storage form: %v", err)
	}
	found, err := readLoopFound(t.Context(), pool, form, planID)
	if err != nil {
		t.Fatalf("read the written loop seed: %v", err)
	}
	return found
}

func TestLoopSeedCheckLive(t *testing.T) {
	pool, _ := seedTestDB(t)
	seedTestExec(t, pool, loopDispatchTestSchema)
	plan := loopSeedDBPlan()
	s := newSeedDispatch(t, false)
	writeLoopSeedDB(t, pool, plan, s)
	writes := s.writes()
	storeLoopDispatchWrites(t, pool, writes)

	found := readLoopSeedDB(t, pool, loopSeedTestID)
	if found != wantLoopSeedReadback {
		t.Fatalf("seed readback = %+v, want %+v", found, wantLoopSeedReadback)
	}
	var report strings.Builder
	if failed := printLoopCheck(&report, loopCheckLines(plan, found), 0); failed != 0 {
		t.Fatalf("the complete seed failed %d checks:\n%s", failed, &report)
	}
	if got := readLoopSeedDB(t, pool, loopSeedTestSHA+".12"); got != (loopFound{}) {
		t.Errorf("an unwritten plan found %+v in another plan's seed", got)
	}

	byPath := loopSeedWritesByPath(t, writes)
	page := byPath["page.0000.0000"].id
	root := byPath["thread.0000.000.000000"].id
	// An unmapped reply puts the part over its margin limit without entering the seed's comment totals.
	seedTestExec(t, pool, `insert into public.artifact_versions (artifact_id, number, markdown) values ($1, 2, repeat('x', $2))`,
		page, loopMarkdownCap+1)
	seedTestExec(t, pool, `insert into public.comments (id, body, reply_to) values (gen_random_uuid(), repeat('y', $2), $1)`,
		root, loopMarginCap+1)
	past := readLoopSeedDB(t, pool, loopSeedTestID)
	wantPast := wantLoopSeedReadback
	wantPast.ReviewPageBytes = int64(loopMarkdownCap) + 1 + 2037 + 2074
	wantPast.OverCap = 2
	if past != wantPast {
		t.Fatalf("seed readback after overruns = %+v, want %+v", past, wantPast)
	}
	lines := loopCheckLines(plan, past)
	var failures []string
	for _, line := range lines {
		if !line.ok() {
			failures = append(failures, line.Name)
		}
	}
	if want := []string{"review-page bytes", "documents past a cap"}; !slices.Equal(failures, want) {
		t.Errorf("failed checks = %v, want %v", failures, want)
	}
	report.Reset()
	if failed := printLoopCheck(&report, lines, 0); failed != 2 {
		t.Errorf("the over-cap seed failed %d checks, want 2:\n%s", failed, &report)
	}

	// Giving the over-size page an over-size margin as well must not count it twice.
	seedTestExec(t, pool, `insert into public.comments (id, body, anchor) values
		(gen_random_uuid(), repeat('y', $2), jsonb_build_object('artifact_id', $1::text))`, page, loopMarginCap+1)
	if got := readLoopSeedDB(t, pool, loopSeedTestID).OverCap; got != 2 {
		t.Errorf("documents past a cap = %d when one exceeds both caps, want 2", got)
	}
}

func TestLoopSeedReadsPublicUnderAShadowingUserSchema(t *testing.T) {
	pool, dsn := seedTestDB(t)
	seedTestExec(t, pool, loopDispatchTestSchema)
	shadowed, schema := shadowSeedTestDB(t, pool, dsn)
	for _, table := range []string{"issues", "artifacts", "artifact_versions", "comments"} {
		seedTestExec(t, pool, fmt.Sprintf("create table %s.%s (like public.%s)", schema, table, table))
	}
	seedTestExec(t, pool, `create table `+schema+`.loadtest_loop_ids (
	  plan text not null, kind text not null, path text not null, local_id text not null, primary key (plan, path))`)

	plan := loopSeedDBPlan()
	s := newSeedDispatch(t, false)
	writeLoopSeedDB(t, shadowed, plan, s)
	writes := s.writes()
	storeLoopDispatchWrites(t, shadowed, writes)

	var shadowIssues, publicIssues, shadowMap, publicMap int
	if err := shadowed.QueryRow(t.Context(), `select (select count(*) from issues), (select count(*) from public.issues),
		(select count(*) from loadtest_loop_ids), (select count(*) from public.loadtest_loop_ids)`).
		Scan(&shadowIssues, &publicIssues, &shadowMap, &publicMap); err != nil {
		t.Fatal(err)
	}
	if shadowIssues != 0 || publicIssues != 3 || shadowMap != 0 || publicMap != 25 {
		t.Fatalf("shadow/public issues = %d/%d, map rows = %d/%d; want 0/3 and 0/25",
			shadowIssues, publicIssues, shadowMap, publicMap)
	}
	found := readLoopSeedDB(t, shadowed, loopSeedTestID)
	if found != wantLoopSeedReadback {
		t.Fatalf("readback under user schema = %+v, want %+v", found, wantLoopSeedReadback)
	}
	var report strings.Builder
	if failed := printLoopCheck(&report, loopCheckLines(plan, found), 0); failed != 0 {
		t.Errorf("the seed failed %d checks under the user schema:\n%s", failed, &report)
	}
	seed := exportLoopSeedDB(t, shadowed, plan, 128)
	if seed.Project != "LOOP" || len(seed.Proposals) != 3 || seed.Missing != (loopSeedMissing{}) {
		t.Fatalf("export under user schema: project %q, %d proposals, missing %+v", seed.Project, len(seed.Proposals), seed.Missing)
	}
	byPath := loopSeedWritesByPath(t, writes)
	for i, sp := range seed.Proposals {
		if want := byPath[fmt.Sprintf("issue.%04d", i)].id; sp.Key == "" || sp.Key != want {
			t.Errorf("proposal %d exports issue %q under user schema, want %q", i, sp.Key, want)
		}
	}
}

func exportLoopSeedDB(t *testing.T, pool *pgxpool.Pool, plan *loopPlan, cap int) *loopSeed {
	t.Helper()
	ids, err := readLoopIDs(t.Context(), pool, loopSeedTestID)
	if err != nil {
		t.Fatalf("read the seed map for export: %v", err)
	}
	seed, err := buildLoopSeed(loopSeedTestFile, plan, ids, cap)
	if err != nil {
		t.Fatalf("export the written loop seed: %v", err)
	}
	return seed
}

func TestLoopSeedExportFromAWrittenSeed(t *testing.T) {
	pool, _ := seedTestDB(t)
	plan := loopSeedDBPlan()
	s := newSeedDispatch(t, false)
	writeLoopSeedDB(t, pool, plan, s)
	byPath := loopSeedWritesByPath(t, s.writes())
	seed := exportLoopSeedDB(t, pool, plan, 128)
	if seed.Project != "LOOP" || seed.PlanID != loopSeedTestID || seed.Seed != 11 ||
		seed.Plan != "fixture.plan.json" || seed.Source != "fixture.tsv" || seed.SourceSHA256 != loopSeedTestSHA {
		t.Fatalf("export identity: project %q, plan %q (%q), seed %d, source %q (%q)",
			seed.Project, seed.Plan, seed.PlanID, seed.Seed, seed.Source, seed.SourceSHA256)
	}
	if want := []string{"alpha", "beta", "gamma"}; !slices.Equal(seed.SearchTerms, want) {
		t.Errorf("search terms = %v, want %v", seed.SearchTerms, want)
	}
	if want := []string{"live", "met", "rejected", "parked", "withdrawn", "other"}; !slices.Equal(seed.StatusTerms, want) {
		t.Errorf("status terms = %v, want %v", seed.StatusTerms, want)
	}
	if len(seed.Proposals) != 3 || seed.Missing != (loopSeedMissing{}) {
		t.Fatalf("exported %d proposals, missing %+v; want three complete proposals", len(seed.Proposals), seed.Missing)
	}
	for i, sp := range seed.Proposals {
		issue := byPath[fmt.Sprintf("issue.%04d", i)].id
		part := byPath[fmt.Sprintf("part.%04d.000", i)]
		want := []loopSeedPart{{Index: 0, ArtifactID: part.id, Slug: "part-001.md"}}
		if sp.Key == "" || sp.Key != issue || part.id == "" || !slices.Equal(sp.Parts, want) || sp.LastPart != 0 {
			t.Errorf("proposal %d: issue %q, parts %+v, last %d; want issue %q, parts %+v, last 0",
				i, sp.Key, sp.Parts, sp.LastPart, issue, want)
		}
	}

	alpha := &seed.Proposals[0]
	const firstSpare = "REQ-0000-spare-00 is a free line for a requirement written during the run."
	if len(alpha.SpareQuotes) != 64 || alpha.SpareQuotes[0] != firstSpare ||
		!slices.Contains(strings.Split(byPath["part.0000.000"].body.Content, "\n"), firstSpare) {
		t.Errorf("alpha's 64 spare quotes must begin with a line of the part it wrote, %q", firstSpare)
	}
	if len(alpha.ReviewPages) != 3 || alpha.ReviewIndex == "" || alpha.ReviewIndex != byPath["index.0000"].id {
		t.Fatalf("alpha exports %d pages and index %q, want three pages and index %q",
			len(alpha.ReviewPages), alpha.ReviewIndex, byPath["index.0000"].id)
	}
	for i, size := range []int64{2000, 2037, 2074} {
		page := alpha.ReviewPages[i]
		write := byPath[fmt.Sprintf("page.0000.%04d", i)]
		if page.ArtifactID == "" || page.ArtifactID != write.id || page.Index != i || page.Bytes != size || int64(len(write.body.Content)) != size {
			t.Errorf("page %d exported %+v and wrote %q with %d bytes; want its own id and %d bytes",
				i, page, write.id, len(write.body.Content), size)
		}
	}

	// Read which roots Dispatch was actually asked to resolve, not the planner's status inventory.
	open, resolved := []string{}, []string{}
	for i := range 4 {
		root := byPath[fmt.Sprintf("thread.0000.000.%06d", i)].id
		if root == "" {
			t.Fatalf("no id issued for alpha's thread %d", i)
		}
		if resolve, ok := byPath[fmt.Sprintf("resolve.0000.000.%06d", i)]; ok {
			if resolve.id != root {
				t.Errorf("resolve for thread %d targeted %q, want %q", i, resolve.id, root)
			}
			resolved = append(resolved, root)
		} else {
			open = append(open, root)
		}
	}
	if len(open) != 2 || len(resolved) != 2 || !slices.Equal(alpha.OpenThreads, open) || !slices.Equal(alpha.ResolvedThreads, resolved) {
		t.Fatalf("alpha exported open %v and resolved %v; want the two open %v and two resolved %v from Dispatch",
			alpha.OpenThreads, alpha.ResolvedThreads, open, resolved)
	}
	capped := exportLoopSeedDB(t, pool, plan, 1)
	if len(capped.Proposals) != 3 || len(capped.Proposals[2].Parts) != 1 {
		t.Fatal("capping threads must keep gamma's part even though gamma has no threads")
	}
	one := &capped.Proposals[0]
	if len(one.OpenThreads) != 1 || len(one.ResolvedThreads) != 1 ||
		!slices.Contains(open, one.OpenThreads[0]) || !slices.Contains(resolved, one.ResolvedThreads[0]) {
		t.Errorf("sample of one = open %v, resolved %v; want one id from each group", one.OpenThreads, one.ResolvedThreads)
	}
}

func TestLoopSeedExportCountsWhatItCouldNotFill(t *testing.T) {
	pool, _ := seedTestDB(t)
	plan := loopSeedDBPlan()
	writeLoopSeedDB(t, pool, plan, newSeedDispatch(t, true))
	seed := exportLoopSeedDB(t, pool, plan, 128)
	if len(seed.Proposals) != 3 || len(seed.Proposals[0].ReviewPages) != 0 || seed.Proposals[0].ReviewIndex != "" {
		t.Fatalf("export must keep all three proposals and no refused review records: %+v", seed.Proposals)
	}
	want := loopSeedMissing{ReviewPages: 3, ReviewIndexes: 1, ProposalsWithoutReviewPage: 1, ProposalsWithoutReviewIndex: 1}
	if seed.Missing != want {
		t.Errorf("missing records = %+v, want %+v", seed.Missing, want)
	}
	if got := seed.Missing.summary(); !strings.Contains(got, "3 review pages") {
		t.Errorf("the missing report does not name the three pages: %q", got)
	}
	seed.prepare()
	mix, err := parseEventMix("verdict=1")
	if err != nil {
		t.Fatal(err)
	}
	if err := checkSeedMix(seed, mix, "loopseed.seed.json"); err == nil || !strings.Contains(err.Error(), "a review page") {
		t.Errorf("verdict mix refusal = %v, want a refusal naming the missing review page", err)
	}
}

type loopSeedPersistedID struct{ kind, id string }

func assertLoopSeedDBMap(t *testing.T, pool *pgxpool.Pool, writes map[string]seedDispatchWrite) {
	t.Helper()
	want := make(map[string]loopSeedPersistedID, len(writes))
	for path, write := range writes {
		if write.id == "" {
			t.Fatalf("Dispatch did not create %s", path)
		}
		want[path] = loopSeedPersistedID{write.kind, write.id}
	}
	rows, err := pool.Query(t.Context(), `select path, kind, local_id from public.loadtest_loop_ids where plan = $1`, loopSeedTestID)
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]loopSeedPersistedID, len(writes))
	var path string
	var entry loopSeedPersistedID
	if _, err := pgx.ForEachRow(rows, []any{&path, &entry.kind, &entry.id}, func() error {
		got[path] = entry
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got, want) {
		t.Errorf("persisted identity map = %v, want the issued identities %v", got, want)
	}
}

func TestLoopSeedWriteLiveResume(t *testing.T) {
	pool, dsn := seedTestDB(t)
	plan := loopSeedDBPlan()
	first := newSeedDispatch(t, false)
	ids := loopSeedDBStore(t, pool, loopSeedTestID)
	if len(ids.held()) != 0 {
		t.Fatal("a fresh database already holds seed identities")
	}
	w := loopSeedDBWriter(plan, first, ids)
	if err := w.run(t.Context(), 3); err != nil {
		t.Fatal(err)
	}
	writes := loopSeedWritesByPath(t, first.writes())
	wantKinds := map[string]int{"project": 1, "issue": 3, "part": 3, "thread": 6, "reply": 4, "resolve": 4, "page": 3, "index": 1}
	written := map[string]int{}
	for _, kind := range w.meta().Written {
		written[kind.Kind] = kind.Objects
	}
	if !maps.Equal(written, wantKinds) || len(writes) != 25 {
		t.Fatalf("first run wrote %v over %d requests, want %v over 25 requests", written, len(writes), wantKinds)
	}
	assertLoopSeedDBMap(t, pool, writes)

	otherPool := seedTestPool(t, dsn)
	second := newSeedDispatch(t, false)
	w2 := loopSeedDBWriter(plan, second, loopSeedDBStore(t, otherPool, loopSeedTestID))
	if err := w2.run(t.Context(), 3); err != nil {
		t.Fatal(err)
	}
	meta := w2.meta()
	if len(second.writes()) != 0 || len(meta.Written) != 0 || meta.ResumedObjects != 25 || !maps.Equal(meta.Resumed, wantKinds) {
		t.Errorf("resume sent %d requests, wrote %v, and resumed %d %v; want no writes and all 25 identities",
			len(second.writes()), meta.Written, meta.ResumedObjects, meta.Resumed)
	}
	assertLoopSeedDBMap(t, otherPool, writes)
	if n := len(loopSeedDBStore(t, otherPool, loopSeedTestSHA+".12").held()); n != 0 {
		t.Errorf("another plan resumed %d kinds from this seed", n)
	}
}

// cutLoopSeedIDs stops the first run just after its first thread root commits, before its reply.
type cutLoopSeedIDs struct {
	loopIDMap
	cancel context.CancelFunc
}

func (s cutLoopSeedIDs) put(ctx context.Context, kind, path, local string) error {
	if err := s.loopIDMap.put(ctx, kind, path, local); err != nil {
		return err
	}
	if path == "thread.0000.000.000000" {
		s.cancel()
		return ctx.Err()
	}
	return nil
}

func TestLoopSeedWriteLiveResumesAPartWrittenProposal(t *testing.T) {
	pool, dsn := seedTestDB(t)
	plan := loopSeedDBPlan()
	// Every thread in this fixture resolves so the expected request keys need no status shuffle.
	plan.Proposals[0].LiveIDs, plan.Proposals[0].Met = 0, 4
	wantPaths := []string{
		"project", "issue.0000", "part.0000.000", "thread.0000.000.000000",
		"reply.0000.000.000000.001", "resolve.0000.000.000000",
		"thread.0000.000.000001", "reply.0000.000.000001.001", "resolve.0000.000.000001",
		"thread.0000.000.000002", "reply.0000.000.000002.001", "resolve.0000.000.000002",
		"thread.0000.000.000003", "reply.0000.000.000003.001", "resolve.0000.000.000003",
		"page.0000.0000", "page.0000.0001", "page.0000.0002", "index.0000",
		"issue.0001", "part.0001.000", "thread.0001.000.000000", "resolve.0001.000.000000",
		"thread.0001.000.000001", "resolve.0001.000.000001", "issue.0002", "part.0002.000",
	}
	const cut = 4
	s := newSeedDispatch(t, false)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ids := cutLoopSeedIDs{loopIDMap: loopSeedDBStore(t, pool, loopSeedTestID), cancel: cancel}
	if err := loopSeedDBWriter(plan, s, ids).run(ctx, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted run ended with %v, want cancellation", err)
	}
	first := loopSeedWritesByPath(t, s.writes())
	if len(first) != cut {
		t.Fatalf("interrupted run sent %d requests, want %d", len(first), cut)
	}
	for _, path := range wantPaths[:cut] {
		if _, ok := first[path]; !ok {
			t.Fatalf("interrupted run did not write %s", path)
		}
	}
	assertLoopSeedDBMap(t, pool, first)

	otherPool := seedTestPool(t, dsn)
	w := loopSeedDBWriter(plan, s, loopSeedDBStore(t, otherPool, loopSeedTestID))
	if err := w.run(t.Context(), 3); err != nil {
		t.Fatal(err)
	}
	all := loopSeedWritesByPath(t, s.writes()) // Also rejects duplicate writes across the two runs.
	if len(all) != len(wantPaths) {
		t.Errorf("the two runs sent %d distinct requests, want %d", len(all), len(wantPaths))
	}
	for _, path := range wantPaths {
		if _, ok := all[path]; !ok {
			t.Errorf("neither run wrote %s", path)
		}
	}
	wrote := 0
	meta := w.meta()
	for _, kind := range meta.Written {
		wrote += kind.Objects
	}
	if wrote != len(wantPaths)-cut || meta.ResumedObjects != cut {
		t.Errorf("resume wrote %d and resumed %d, want %d and %d", wrote, meta.ResumedObjects, len(wantPaths)-cut, cut)
	}
	if reply := all["reply.0000.000.000000.001"]; reply.body.ReplyTo != first["thread.0000.000.000000"].id {
		t.Errorf("first resumed reply targets %q, not the original thread", reply.body.ReplyTo)
	}
	assertLoopSeedDBMap(t, otherPool, all)
}
