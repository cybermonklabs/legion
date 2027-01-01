package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func TestSeededPlainDocumentIDsNameReadableDocuments(t *testing.T) {
	t.Parallel()
	database, handler, _ := copyWithIssues(t, 2)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('ACME-1', 'ACME', 'upload-bin', 'upload.bin', 'file', '{"kind":"user","id":"alice"}'::jsonb)`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, mime, size, sha256)
		select id, 1, 'application/octet-stream', 4, 'population-upload' from artifacts where slug = 'upload-bin'`); err != nil {
		t.Fatal(err)
	}
	ids := mixKeySpread{Hole: "id", Top: []mixKeyWeight{{Key: "00000000-0000-4000-8000-000000000001", Weight: 0.7}}, Distinct: 3, RestWeight: 0.3}
	rooms := ids
	rooms.Hole = "room"
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Routes: []mixRoute{
		readRoute(http.MethodGet, "/api/v1/artifacts/{id}/text", 2*mixRefuseAbove, ids),
		readRoute(http.MethodGet, mixDocSocketRoute, 2*mixRefuseAbove, rooms),
	}, Sockets: []mixSocket{{Route: mixDocSocketRoute, MeanConcurrent: 2}}}
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true,
		RecoveryPoint: time.Now().UTC(), WriteTargetsFrom: time.Unix(0, 0).UTC(), WriteTargetsTo: time.Now().UTC().Add(time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	s := planAsTheRunDoes(t, database, doc, *rec)
	d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
	r := rand.New(rand.NewPCG(7159, 264))
	named := map[string]int{}
	sourceOf := map[string]string{}
	for _, source := range s.pools.ids[mixPlainIDTable("/api/v1/artifacts/{id}/text", "id").pool()] {
		sourceOf[source], sourceOf[copyReplicaID(source, 1)] = source, source
	}
	for i := range 2000 {
		req, held := d.draw(r)
		if !held {
			t.Fatal("the seeded document read has no eligible document")
		}
		id := strings.Split(req.path, "/")[4]
		source, ok := sourceOf[id]
		if !ok {
			t.Fatalf("the replay drew no source or replica document: %s", req.path)
		}
		named[source]++
		if i < 80 {
			if answer := sendAsTheReplay(t, ctx, handler, req); answer.Code/100 != 2 {
				t.Fatalf("%s answered %d: %s", req.path, answer.Code, answer.Body.String())
			}
		}
	}
	largest := 0
	for _, count := range named {
		largest = max(largest, count)
	}
	if share := float64(largest) / 2000; share < 0.66 || share > 0.74 {
		t.Errorf("the most-read seeded document took %.3f of reads, want the recorded top's 0.7", share)
	}
	for _, room := range s.docRooms(80) {
		req := mixRequest{method: http.MethodGet, path: "/api/v1/artifacts/" + room + "/text"}
		if answer := sendAsTheReplay(t, ctx, handler, req); answer.Code/100 != 2 {
			t.Fatalf("room %s names no readable document: %d %s", room, answer.Code, answer.Body.String())
		}
	}
	wrong := mixRequest{method: http.MethodGet, path: "/api/v1/artifacts/00000000-0000-4000-8000-000000000001/text"}
	if answer := sendAsTheReplay(t, ctx, handler, wrong); answer.Code != http.StatusNotFound {
		t.Fatalf("an absent production ID answered %d, want 404", answer.Code)
	}
}

func TestDumpDocumentReadsKeepOwnerAndSlugMarginals(t *testing.T) {
	t.Parallel()
	database, handler, keys := copyWithIssues(t, 4)
	ctx := context.Background()
	for _, key := range keys {
		for _, slug := range []string{"hot.md", "cold.md", "tail.md"} {
			copyTestPost(t, handler, "/api/v1/issues/"+key+"/artifacts", fmt.Sprintf(`{"name":%q,"content":"# Notes\n"}`, slug))
		}
	}
	owners := mixKeySpread{Hole: "key", Top: []mixKeyWeight{{Key: keys[0], Weight: 0.4}}, Distinct: 4, RestWeight: 0.6}
	slugs := mixKeySpread{Hole: "slug", Top: []mixKeyWeight{{Key: "hot-md", Weight: 0.6}, {Key: "cold-md", Weight: 0.3}}, Distinct: 3, RestWeight: 0.1}
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Routes: []mixRoute{
		readRoute(http.MethodGet, "/api/v1/issues/{key}/artifacts/{slug}", 2*mixRefuseAbove, owners, slugs)}}
	s := planAsTheRunDoes(t, database, doc, copyRecord{Multiple: 1, Source: copySource{Kind: copySourceDump},
		ProjectSpans: []copyProjectSpan{{Project: "ACME", Issues: 4}}})
	d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
	r := rand.New(rand.NewPCG(7159, 263))
	ownerCounts, slugCounts := map[string]int{}, map[string]int{}
	for i := range 20000 {
		req, held := d.draw(r)
		if !held {
			t.Fatal("the copied document read has no eligible document")
		}
		parts := strings.Split(req.path, "/")
		ownerCounts[parts[4]]++
		slugCounts[parts[6]]++
		if i < 60 {
			if answer := sendAsTheReplay(t, ctx, handler, req); answer.Code/100 != 2 {
				t.Fatalf("%s answered %d: %s", req.path, answer.Code, answer.Body.String())
			}
		}
	}
	for i, key := range keys {
		want := 0.2
		if i == 0 {
			want = 0.4
		}
		if share := float64(ownerCounts[key]) / 20000; share < want-0.025 || share > want+0.025 {
			t.Errorf("owner %s took %.3f, want %.1f: %v", key, share, want, ownerCounts)
		}
	}
	for slug, want := range map[string]float64{"hot-md": 0.6, "cold-md": 0.3} {
		if share := float64(slugCounts[slug]) / 20000; share < want-0.025 || share > want+0.025 {
			t.Errorf("slug %s took %.3f, want %.1f: %v", slug, share, want, slugCounts)
		}
	}
}

// TestDeployWritesNameEachDeployedPairByItsShare: the replay's deploys name the repositories and
// programs of the copy at the share each had of the deploys of the mix's day, and of the copy's last
// full day when the mix's day lies after its recovery point. Most of a day's deploys are of a pair
// that no open issue has a live check of, and such a deploy announces nothing.
func TestDeployWritesNameEachDeployedPairByItsShare(t *testing.T) {
	t.Parallel()
	database, handler, _ := copyWithIssues(t, 4)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`update issues set repo = case when key in ('ACME-1', 'ACME-2') then 'acme/worker' else 'acme/ignored' end`)
	for i, subject := range []string{"production", "graph", "code", "production"} {
		key := "ACME-" + strconv.Itoa(i+1)
		exec(`insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
			role, commit_sha, verdict, actor, check_subject, check_program)
			select $1, $1, id, 'live', 1, 'digest', 'tester', repeat('a',40), 'pass', '{"kind":"user","id":"alice"}'::jsonb, $2, 'worker'
			from artifacts where issue_key = $1 and name = 'spec.md'`, key, subject)
	}
	exec(`insert into check_result_retractions (result_id, reason, actor)
		select id, 'withdrawn', '{"kind":"user","id":"alice"}'::jsonb from check_results where issue_key = 'ACME-4'`)
	from := time.Now().UTC().Add(-time.Hour)
	unchecked, worker, renderer := [2]string{"acme/site", "web"}, [2]string{"acme/worker", "worker"}, [2]string{"acme/worker", "renderer"}
	shares := map[[2]string]float64{unchecked: 0.7, worker: 0.2, renderer: 0.1}
	deployed := slices.Concat(slices.Repeat([][2]string{unchecked}, 7), slices.Repeat([][2]string{worker}, 2), [][2]string{renderer})
	for i, pair := range deployed {
		exec(`insert into deploys (repo, program, commit_sha, deployed_at, source, recorded_by, fanned_out_at)
			values ($1, $2, $3, $4, 'route', '{"kind":"user","id":"alice"}'::jsonb, now())`,
			pair[0], pair[1], fmt.Sprintf("%040d", i), from.Add(time.Duration(i)*time.Minute))
	}
	exec(`update check_results set check_program = '' where issue_key = 'ACME-1'`)
	exec(`update check_results set check_program = 'renderer' where issue_key = 'ACME-2'`)
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Source: mixSource{From: from, To: time.Now().UTC()}, Routes: []mixRoute{
		readRoute(http.MethodPost, "/api/v1/deploys", 2*mixRefuseAbove)}}
	s := planAsTheRunDoes(t, database, doc, copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ACME", Issues: 4}}})
	recovery := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	later := doc
	later.Source = mixSource{From: recovery.Add(72 * time.Hour), To: recovery.Add(96 * time.Hour)}
	shift := from.Sub(recovery.Add(-24 * time.Hour))
	if of := planAsTheRunDoes(t, database, later, dumpCopyRecord(recovery, shift, 4)); !slices.Equal(of.pools.deployCum, s.pools.deployCum) {
		t.Errorf("a mix of a later day weighs the copy's repositories and programs %v, want %v, by the same deploys as its last full day's", of.pools.deployCum, s.pools.deployCum)
	}
	var marker int64
	d := newMixDrawer(s, s.sessionIDs(), 7159, func() int64 { marker++; return marker })
	r := rand.New(rand.NewPCG(7159, 262))
	named := func(req mixRequest) [2]string {
		body := req.body.(map[string]any)
		return [2]string{body["repo"].(string), body["program"].(string)}
	}
	drawn := map[[2]string]int{}
	for range 10000 {
		req, held := d.draw(r)
		if !held {
			t.Fatal("the deploy draw has no copied pair")
		}
		drawn[named(req)]++
	}
	for pair, want := range shares {
		if share := float64(drawn[pair]) / 10000; share < want-0.03 || share > want+0.03 {
			t.Errorf("%v took %.3f of deploys, want the day's %.1f: %v", pair, share, want, drawn)
		}
	}
	sentOf := map[[2]string]int{}
	sent := 0
	for range 100 {
		if sent >= 5 && len(sentOf) == len(shares) {
			break
		}
		req, held := d.draw(r)
		if !held {
			t.Fatal("the deploy write has no repository and program")
		}
		if answer := sendAsTheReplay(t, ctx, handler, req); answer.Code != http.StatusCreated {
			t.Fatalf("the replay deploy answered %d: %s", answer.Code, answer.Body.String())
		}
		sent++
		sentOf[named(req)]++
	}
	if _, err := delivery.FanOutDeploys(ctx, database.Pool, events.NewBroker()); err != nil {
		t.Fatal(err)
	}
	var stored, announced, ignored int
	if err := database.Pool.QueryRow(ctx, `select count(*) from deploys where fanned_out_at is not null`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx, `select count(distinct issue_key) filter (where issue_key in ('ACME-1','ACME-2')),
		count(*) filter (where issue_key in ('ACME-3','ACME-4')) from events where type = 'deploy.recorded'`).Scan(&announced, &ignored); err != nil {
		t.Fatal(err)
	}
	if stored != len(deployed)+sent || len(sentOf) != len(shares) || announced != 2 || ignored != 0 {
		t.Errorf("stored %d deploys after %d writes of %v, announced to %d live issues and %d ineligible issues; want %d, all three pairs, 2, 0",
			stored, sent, sentOf, announced, ignored, len(deployed)+sent)
	}
	exec(`delete from deploys`)
	if _, err := prepareAsTheRunDoes(t, database, doc, s.copy); err == nil || !strings.Contains(err.Error(), "POST /api/v1/deploys") {
		t.Errorf("with no deploy in the copy, the replay planned the deploy write: %v", err)
	}
}

func TestVersionRoutesKeepTheirRecordedAggregateTailWeight(t *testing.T) {
	t.Parallel()
	database, handler, keys := copyWithIssues(t, 1)
	ctx := context.Background()
	var id, slug string
	if err := database.Pool.QueryRow(ctx, `select id::text, slug from artifacts where issue_key = 'ACME-1' and name = 'spec.md'`).Scan(&id, &slug); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, mime, size, named)
		select $1::uuid, n, '# Spec', 'text/markdown', 6, true from generate_series(2,101) n`, id); err != nil {
		t.Fatal(err)
	}
	numbers := mixKeySpread{Hole: "number", Distinct: 21, RestWeight: 0.04}
	for n := 1; n <= 20; n++ {
		numbers.Top = append(numbers.Top, mixKeyWeight{Key: strconv.Itoa(n), Weight: 0.048})
	}
	for _, route := range []mixRoute{
		readRoute(http.MethodGet, "/api/v1/artifacts/{id}/versions/{number}", 2*mixRefuseAbove, spreadOf("id", []string{id}), numbers),
		readRoute(http.MethodGet, "/api/v1/issues/{key}/artifacts/{slug}/versions/{number}", 2*mixRefuseAbove,
			spreadOf("key", keys), spreadOf("slug", []string{slug}), numbers),
	} {
		t.Run(route.Route, func(t *testing.T) {
			doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Routes: []mixRoute{route}}
			s := planAsTheRunDoes(t, database, doc, copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ACME", Issues: 1}}})
			d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
			r := rand.New(rand.NewPCG(7159, 266))
			tail := 0
			for i := range 20000 {
				req, held := d.draw(r)
				if !held {
					t.Fatal("the replay drew no held version")
				}
				number := req.path[strings.LastIndex(req.path, "/")+1:]
				n, err := strconv.Atoi(number)
				if err != nil || n < 1 || n > 101 {
					t.Fatalf("the replay drew invalid version %q", req.path)
				}
				if n > 20 {
					tail++
				}
				if i < 40 {
					if answer := sendAsTheReplay(t, ctx, handler, req); answer.Code/100 != 2 {
						t.Fatalf("%s answered %d: %s", req.path, answer.Code, answer.Body.String())
					}
				}
			}
			if share := float64(tail) / 20000; share < 0.03 || share > 0.05 {
				t.Errorf("the version route's aggregate tail took %.4f, want 0.04", share)
			}
		})
	}
}

func TestDumpDocumentReadsUseEligibleTailWithoutRecordedTops(t *testing.T) {
	t.Parallel()
	database, handler, _ := copyWithIssues(t, 3)
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Routes: []mixRoute{
		readRoute(http.MethodGet, "/api/v1/issues/{key}/artifacts/{slug}", 2*mixRefuseAbove,
			mixKeySpread{Hole: "key", Distinct: 3, RestWeight: 1}, spreadOf("slug", []string{"spec-md"}))}}
	s := planAsTheRunDoes(t, database, doc, copyRecord{Multiple: 1, Source: copySource{Kind: copySourceDump},
		ProjectSpans: []copyProjectSpan{{Project: "ACME", Issues: 3}}})
	d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
	r := rand.New(rand.NewPCG(7159, 2630))
	named := map[string]bool{}
	for range 100 {
		req, held := d.draw(r)
		if !held {
			t.Fatal("the dump's eligible tail-only document population was refused")
		}
		named[strings.Split(req.path, "/")[4]] = true
		if answer := sendAsTheReplay(t, context.Background(), handler, req); answer.Code/100 != 2 {
			t.Fatalf("%s answered %d: %s", req.path, answer.Code, answer.Body.String())
		}
	}
	if len(named) != 3 {
		t.Errorf("tail-only reads named %d owners, want all 3: %v", len(named), named)
	}
}

// TestTheReplaysProjectDocumentReadsDrawDocumentsOfNoIssue: GET /api/v1/artifacts/{id}/asks and
// /comments read a project's documents, and the server refuses an issue's document 400
// ARTIFACT_LINKED. On a copy of three issues beside its project's documents, the replay draws each
// route's recorded top document at its weight and the rest of the route's spread from the
// documents of no issue alone, and every read is answered 2xx. The control is the plain artifacts
// pool, whose rest draws the issues' specs too.
func TestTheReplaysProjectDocumentReadsDrawDocumentsOfNoIssue(t *testing.T) {
	t.Parallel()
	database, handler, _ := copyWithIssues(t, 3)
	ctx := context.Background()
	copyTestPost(t, handler, "/api/v1/projects/ACME/artifacts", `{"name":"notes.md","content":"# Notes\n\nOne.\n"}`)
	var top string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where kind = 'doc' and issue_key is null order by created_at, id limit 1`).Scan(&top); err != nil {
		t.Fatalf("read a project document: %v", err)
	}
	ids := mixKeySpread{Hole: "id", Top: []mixKeyWeight{{Key: top, Weight: 0.6}}, Distinct: 6, RestWeight: 0.4}
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Routes: []mixRoute{
		readRoute(http.MethodGet, "/api/v1/artifacts/{id}/asks", 2*mixRefuseAbove, ids),
		readRoute(http.MethodGet, "/api/v1/artifacts/{id}/comments", 2*mixRefuseAbove, ids),
	}}
	s := planAsTheRunDoes(t, database, doc, copyRecord{Multiple: 1, Source: copySource{Kind: copySourceDump},
		ProjectSpans: []copyProjectSpan{{Project: "ACME", Issues: 3}}})
	d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
	r := rand.New(rand.NewPCG(7159, 265))
	const draws = 400
	named, refused := 0, 0
	var first string
	for range draws {
		req, held := d.draw(r)
		if !held {
			t.Fatal("a project document read has no eligible document")
		}
		if strings.Split(req.path, "/")[4] == top {
			named++
		}
		if answer := sendAsTheReplay(t, ctx, handler, req); answer.Code/100 != 2 {
			refused++
			if first == "" {
				first = fmt.Sprintf("%s answered %d %s", req.path, answer.Code, strings.TrimSpace(answer.Body.String()))
			}
		}
	}
	if refused > 0 {
		t.Errorf("%d of %d project document reads were refused, the first: %s", refused, draws, first)
	}
	if share := float64(named) / draws; share < 0.5 || share > 0.7 {
		t.Errorf("the recorded top document took %.3f of reads, want its weight 0.6", share)
	}
}
