package main

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestASeedsCopyReadsTheSeedsDocumentsAtTheDaysWeights: a copy of the seed holds none of the
// issues and projects the day's document reads named, which are production's. Its reads of an
// issue's document, of a version of one and of a project's document name documents of the seed,
// each answered 2xx, with each recorded issue's and project's weight on one issue or project of the
// seed. Taken for a copy of production, which holds none of the documents the day named, the same
// database refuses each of those reads by name.
func TestASeedsCopyReadsTheSeedsDocumentsAtTheDaysWeights(t *testing.T) {
	t.Parallel()
	database, handler, start, end := seedTestDatabase(t)
	ctx := context.Background()
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true,
		RecoveryPoint: start, WriteTargetsFrom: time.Unix(0, 0).UTC(), WriteTargetsTo: end.Add(time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	const (
		documents        = "GET /api/v1/issues/{key}/artifacts/{slug}"
		versions         = "GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}"
		projectDocuments = "GET /api/v1/projects/{key}/artifacts/{slug}"
	)
	issues := mixKeySpread{Hole: "key", Top: []mixKeyWeight{{Key: "KEPTA-1196", Weight: 0.6}, {Key: "KEPTF-938", Weight: 0.3}}, Distinct: 12, RestWeight: 0.1}
	projects := mixKeySpread{Hole: "key", Top: []mixKeyWeight{{Key: "KEPTA", Weight: 0.8}, {Key: "KEPTB", Weight: 0.2}}, Distinct: 2}
	slugs := spreadOf("slug", []string{"slug-29", "slug-2"})
	route := func(name string, keys ...mixKeySpread) mixRoute {
		method, pattern, _ := strings.Cut(name, " ")
		return readRoute(method, pattern, 2*mixRefuseAbove, keys...)
	}
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Routes: []mixRoute{
		route(documents, issues, slugs), route(versions, issues, slugs, spreadOf("number", []string{"1"})), route(projectDocuments, projects, slugs)}}
	s := planAsTheRunDoes(t, database, doc, *rec)
	asProduction := *rec
	asProduction.Source.Kind = copySourceDump
	_, production := prepareAsTheRunDoes(t, database, doc, asProduction)
	for _, name := range []string{documents, versions, projectDocuments} {
		if production == nil || !strings.Contains(production.Error(), "\n  "+name+" (") {
			t.Errorf("taken for a copy of production, which holds none of the day's documents, the seed's copy planned %s with %v; want it refused", name, production)
		}
	}
	spans := rec.projectSpans()
	d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
	r := rand.New(rand.NewPCG(5, 11))
	named := map[bool]map[string]int{false: {}, true: {}}
	for i := range 3000 {
		req, drawn := d.draw(r)
		if !drawn {
			t.Fatalf("the replay drew no document for %s", req.entry.Name)
		}
		owner := strings.Split(req.path, "/")[4]
		if req.entry.Name == projectDocuments {
			if spans[owner] == 0 {
				t.Fatalf("%s names %s, no project of the seed's copy", req.path, owner)
			}
			named[true][owner]++
		} else {
			key, number, err := splitIssueKey(owner)
			if err != nil || spans[key] == 0 {
				t.Fatalf("%s names %s, no issue of the seed's copy", req.path, owner)
			}
			named[false][key+"-"+strconv.Itoa((number-1)%spans[key]+1)]++
		}
		if i < 300 {
			if answer := sendAsTheReplay(t, ctx, handler, req); answer.Code/100 != 2 {
				t.Fatalf("%s %s as the replay sends it answered %d: %.300s", req.method, req.path, answer.Code, answer.Body.String())
			}
		}
	}
	for _, project := range []bool{false, true} {
		recorded := issues
		if project {
			recorded = projects
		}
		counts := slices.SortedFunc(maps.Values(named[project]), func(a, b int) int { return cmp.Compare(b, a) })
		total := 0
		for _, n := range counts {
			total += n
		}
		for i, kw := range recorded.Top {
			if i >= len(counts) {
				t.Fatalf("the reads named %d owners of the seed: %v", len(counts), named[project])
			}
			if share := float64(counts[i]) / float64(total); share < kw.Weight-0.04 || share > kw.Weight+0.04 {
				t.Errorf("the seed's owner read most but %d took %.3f of the reads, want the %.1f %s took on the day (%v)", i, share, kw.Weight, kw.Key, named[project])
			}
		}
	}
}

// TestVersionReadsNameVersionNumbersAtTheDaysWeights: a version read names a version of its
// document by the day's spread of version numbers over the versions that document holds, not
// evenly among them: of documents holding versions 1 to 3, read on the day at version 2 half the
// time and version 1 three tenths of it, half the reads name version 2 and three tenths version 1.
// The read of a document by its id and the read of an issue's document by its slug both do, and
// each answers 2xx.
func TestVersionReadsNameVersionNumbersAtTheDaysWeights(t *testing.T) {
	t.Parallel()
	database, handler, keys := copyWithIssues(t, 2)
	ctx := context.Background()
	for _, key := range keys {
		for n := range 3 {
			copyTestPost(t, handler, "/api/v1/issues/"+key+"/artifacts", fmt.Sprintf(`{"name":"notes.md","content":"# Notes\n\nVersion %d.\n"}`, n+1))
		}
	}
	rows, err := database.Pool.Query(ctx, `select a.id::text, a.slug from artifacts a where a.name = 'notes.md'
		and (select count(*) from artifact_versions v where v.artifact_id = a.id) = 3 order by a.issue_key`)
	if err != nil {
		t.Fatal(err)
	}
	notes := map[string]bool{}
	var ids []string
	var id, slug string
	if _, err := pgx.ForEachRow(rows, []any{&id, &slug}, func() error {
		ids = append(ids, id)
		notes[slug] = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(ids) != len(keys) || len(notes) != 1 {
		t.Fatalf("UNKNOWN: the copy holds documents %v of slugs %v of three versions, want one of each issue", ids, notes)
	}
	const (
		byID   = "GET /api/v1/artifacts/{id}/versions/{number}"
		bySlug = "GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}"
	)
	numbers := mixKeySpread{Hole: "number", Top: []mixKeyWeight{{Key: "2", Weight: 0.5}, {Key: "1", Weight: 0.3}, {Key: "3", Weight: 0.2}}, Distinct: 3}
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Routes: []mixRoute{
		readRoute(http.MethodGet, "/api/v1/artifacts/{id}/versions/{number}", 2*mixRefuseAbove, spreadOf("id", ids), numbers),
		readRoute(http.MethodGet, "/api/v1/issues/{key}/artifacts/{slug}/versions/{number}", 2*mixRefuseAbove, spreadOf("key", keys),
			spreadOf("slug", []string{"slug-2"}), numbers)}}
	s := planAsTheRunDoes(t, database, doc, copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ACME", Issues: len(keys)}}})
	d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
	r := rand.New(rand.NewPCG(7, 13))
	named := map[string]map[string]int{byID: {}, bySlug: {}}
	of := map[string]int{}
	for i := range 8000 {
		req, drawn := d.draw(r)
		if !drawn {
			t.Fatalf("the replay drew no version for %s", req.entry.Name)
		}
		segments := strings.Split(req.path, "/")
		name := req.entry.Name
		if name == bySlug && !notes[segments[6]] {
			continue
		}
		named[name][segments[len(segments)-1]]++
		of[name]++
		if i < 60 {
			if answer := sendAsTheReplay(t, ctx, handler, req); answer.Code/100 != 2 {
				t.Fatalf("%s %s as the replay sends it answered %d: %.300s", req.method, req.path, answer.Code, answer.Body.String())
			}
		}
	}
	for _, name := range []string{byID, bySlug} {
		if of[name] < 1000 {
			t.Fatalf("UNKNOWN: the replay sent %d reads of %s naming a document of three versions", of[name], name)
		}
		for _, kw := range numbers.Top {
			if share := float64(named[name][kw.Key]) / float64(of[name]); share < kw.Weight-0.04 || share > kw.Weight+0.04 {
				t.Errorf("%s named version %s in %.3f of %d reads of a document of versions 1 to 3, want the day's %.1f (%v)",
					name, kw.Key, share, of[name], kw.Weight, named[name])
			}
		}
	}
}

// TestVersionReadsAtMultipleTenNameAsManyDocumentsAsTheDay: at copy multiple 10 the version read
// draws its documents from as many documents of the copy's replica 0 as the day's reads named,
// 5,200 here, more than the 5,000 that 50,000 rows over ten replicas would hold, and names each
// of them in any of the ten replicas.
func TestVersionReadsAtMultipleTenNameAsManyDocumentsAsTheDay(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const sources, multiple = 5200, 10
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, q := range []string{
		`select set_config('statement_timeout', '0', true)`,
		`set local session_replication_role = replica`,
		`insert into people (email, member_kind) values ('alice', 'full') on conflict do nothing`,
		`insert into projects (key, name, next_number, default_assignee) values ('VER', 'Versions', 2, 'alice')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('VER-1', 'VER', 1, 'documents', 'triage', '{"kind":"user","id":"alice"}'::jsonb, 'm')`,
	} {
		if _, err := tx.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := tx.Query(ctx, `with source as (select gen_random_uuid() id, n from generate_series(1, $1::integer) n),
		replica as (select case when k = 0 then id else md5(id::text || ':' || k)::uuid end id, n, k from source cross join generate_series(0, $2::integer - 1) k)
		insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		select id, 'VER-1', 'VER', 'doc-' || n || '-' || k, 'doc.md', 'doc', '{"kind":"user","id":"alice"}'::jsonb from replica
		returning id::text, slug`, sources, multiple)
	if err != nil {
		t.Fatal(err)
	}
	type placed struct{ source, replica int }
	at := map[string]placed{}
	var top []string
	var id, slug string
	if _, err := pgx.ForEachRow(rows, []any{&id, &slug}, func() error {
		var p placed
		if _, err := fmt.Sscanf(slug, "doc-%d-%d", &p.source, &p.replica); err != nil {
			return err
		}
		at[id] = p
		if p.replica == 0 && p.source <= 20 {
			top = append(top, id)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, mime, size, named)
		select id, 1, '# Doc', 'text/markdown', 5, true from artifacts where project_key = 'VER'`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	spread := spreadOf("id", top)
	for i := range spread.Top {
		spread.Top[i].Weight = 0.5 / float64(len(top))
	}
	spread.Distinct, spread.RestWeight = sources, 0.5
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Routes: []mixRoute{
		readRoute(http.MethodGet, "/api/v1/artifacts/{id}/versions/{number}", 2*mixRefuseAbove, spread, spreadOf("number", []string{"1"}))}}
	s := planAsTheRunDoes(t, database, doc, copyRecord{Multiple: multiple, ProjectSpans: []copyProjectSpan{{Project: "VER", Issues: 1}}})
	d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
	r := rand.New(rand.NewPCG(3, 17))
	named, replicas := map[int]bool{}, map[int]bool{}
	for range 100000 {
		req, drawn := d.draw(r)
		if !drawn {
			t.Fatalf("the replay drew no version for %s", req.entry.Name)
		}
		segments := strings.Split(req.path, "/")
		p, ok := at[segments[4]]
		if !ok || segments[6] != "1" {
			t.Fatalf("%s names no version the copy holds", req.path)
		}
		named[p.source], replicas[p.replica] = true, true
	}
	if len(named) < sources*98/100 {
		t.Errorf("100,000 version reads named %d documents of replica 0, want nearly all %d the day's reads named", len(named), sources)
	}
	if len(replicas) != multiple {
		t.Errorf("the version reads named documents of %d replicas, want all %d", len(replicas), multiple)
	}
}

// TestAVersionReadOfAReplicaHoldingNoDocumentGoesOutOnNoItem: a version read pinned to one replica
// of the copy, as each copy of a phase arrival is, takes a document of that replica alone. On a
// copy at multiple 3 whose documents sit in replicas 0 and 1, the reads pinned to those replicas
// name version 1 of a document of their own replica, and the read pinned to replica 2, which holds
// none, goes out on no item: it names no empty id and no empty version number.
func TestAVersionReadOfAReplicaHoldingNoDocumentGoesOutOnNoItem(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, q := range []string{
		`set local session_replication_role = replica`,
		`insert into people (email, member_kind) values ('alice', 'full') on conflict do nothing`,
		`insert into projects (key, name, next_number, default_assignee) values ('VER', 'Versions', 2, 'alice')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('VER-1', 'VER', 1, 'documents', 'triage', '{"kind":"user","id":"alice"}'::jsonb, 'm')`,
		`with source as (select gen_random_uuid() id, n from generate_series(1, 3) n)
			insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			select case when k = 0 then id else md5(id::text || ':' || k)::uuid end, 'VER-1', 'VER', 'doc-' || n || '-' || k, 'doc.md', 'doc',
				'{"kind":"user","id":"alice"}'::jsonb
			from source cross join generate_series(0, 1) k`,
		`insert into artifact_versions (artifact_id, number, markdown, mime, size, named)
			select id, 1, '# Doc', 'text/markdown', 5, true from artifacts where project_key = 'VER'`,
	} {
		if _, err := tx.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := database.Pool.Query(ctx, `select id::text, slug from artifacts where project_key = 'VER'`)
	if err != nil {
		t.Fatal(err)
	}
	replicaOf := map[string]int{}
	var top []string
	var id, slug string
	if _, err := pgx.ForEachRow(rows, []any{&id, &slug}, func() error {
		var source, replica int
		if _, err := fmt.Sscanf(slug, "doc-%d-%d", &source, &replica); err != nil {
			return err
		}
		replicaOf[id] = replica
		if replica == 0 {
			top = append(top, id)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Routes: []mixRoute{
		readRoute(http.MethodGet, "/api/v1/artifacts/{id}/versions/{number}", 2*mixRefuseAbove, spreadOf("id", top), spreadOf("number", []string{"1"}))}}
	s := planAsTheRunDoes(t, database, doc, copyRecord{Multiple: 3, ProjectSpans: []copyProjectSpan{{Project: "VER", Issues: 1}}})
	d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
	s.opt.phaseCopies = 3
	for seed := range uint64(20) {
		reqs, held := d.drawCopies(seed)
		for k, req := range reqs {
			segments := strings.Split(req.path, "/")
			if k == 2 {
				if held[k] {
					t.Fatalf("the read pinned to replica 2, which holds no document, went out as %s %q", req.method, req.path)
				}
				continue
			}
			if replica, ok := replicaOf[segments[4]]; !held[k] || !ok || replica != k || segments[6] != "1" {
				t.Fatalf("the read pinned to replica %d went out (%t) as %q, want version 1 of a document of replica %d", k, held[k], req.path, k)
			}
		}
	}
}
