package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	classedSpecLength  = int64(35)
	classedNotesLength = int64(20)
)

var (
	classedSpecTexts  = []int{0, 3, 12, 60, 300, 900, 2500}
	classedNotesTexts = []int{0, 3, 12, 60, 300, 900}
	classedTitles     = []string{"Weigh the cargo", "Paint the bridge", "Count the lanterns", "Mend the harbour wall", "Sort the letters", "Tune the organ", "Plant the orchard"}
)

func classedCopy(t *testing.T) targetCopy {
	t.Helper()
	base := targetCopyFilled(t)
	return openTargetCopy(t, storetest.OpenFilled(t, storetest.Filled{Key: "loadtest-classed-copy", From: &base, Fill: func(ctx context.Context, database *store.Store) error {
		handler, stop := newStoppableEditTestServer(t, database, 0, docs.DefaultSettle)
		defer stop()
		writer := map[string]any{"kind": "session", "id": "ses-writer"}
		twice := func(path, name string) {
			for _, text := range []string{"# Notes\n\nOne lane.\n", "# Notes\n\nTwo lanes.\n"} {
				editTestOK(t, handler, http.MethodPost, path, "", map[string]any{"name": name, "content": text, "actor": writer})
			}
		}
		remarks := func(query string, args ...any) error {
			return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, query, args...)
				return err
			})
		}
		for i, texts := range classedSpecTexts {
			key := fmt.Sprintf("ED-%d", i+4)
			editTestOK(t, handler, http.MethodPost, "/api/v1/issues", "alice", map[string]any{"project": "ED", "title": classedTitles[i], "spec": "# Spec\n\nThe lane reads the queue.\n"})
			var spec string
			if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and is_primary`, key).Scan(&spec); err != nil {
				return err
			}
			editTestOK(t, handler, http.MethodPost, "/api/v1/artifacts/"+spec+"/edits", "alice", map[string]any{"ops": []map[string]any{{"op": "replace", "find": "reads", "with": "drains"}}})
			if err := remarks(`insert into comments (issue_key, author, body, created_at)
				select $1, '{"kind": "session", "id": "ses-writer"}', 'A remark.', now() - interval '1 hour' from generate_series(1, $2::int)`, key, texts); err != nil {
				return err
			}
		}
		for i, texts := range classedNotesTexts {
			name := fmt.Sprintf("notes-%d.md", i)
			twice("/api/v1/issues/ED-2/artifacts", name)
			if err := remarks(`insert into comments (artifact_id, author, body, created_at)
				select a.id, '{"kind": "session", "id": "ses-writer"}', 'A remark.', now() - interval '1 hour' from artifacts a, generate_series(1, $2::int) where a.name = $1`, name, texts); err != nil {
				return err
			}
		}
		twice("/api/v1/projects/ED/artifacts", "guide.md")
		for _, path := range []string{"/api/v1/issues/ED-2/artifacts", "/api/v1/projects/ED/artifacts"} {
			uploadDayFile(t, handler, path)
		}
		_, err := database.Pool.Exec(ctx, `update issues set closed_at = now() where key = 'ED-1'`)
		return err
	}}))
}

func specRow(hour, day, texts int64) editedDocument {
	return editedDocument{Kind: "doc", Spec: true, Open: true, Hour: hour, Day: day, Texts: texts, TextsDay: &texts, Length: new(classedSpecLength), LengthDay: new(classedSpecLength), ProjectRank: 1}
}

func otherRow(hour, first, texts int64, project bool) editedDocument {
	d := editedDocument{Kind: "doc", Open: true, Hour: hour, HourFirst: first, Day: hour, DayFirst: first, Texts: texts, ProjectDocument: project, Length: new(classedNotesLength), ProjectRank: 1}
	if project {
		d.ProjectRank = 0
	}
	return d
}

func withoutLengths(in *editDocumentsInput) *editDocumentsInput {
	for i := range in.File.Documents {
		d := &in.File.Documents[i]
		d.Length, d.LengthDay, d.ProjectRank = nil, nil, 0
	}
	return in
}

func classedProduction() *editDocumentsInput {
	return &editDocumentsInput{Name: "edit-documents-test.json", SHA256: "test", File: editDocumentsFile{Schema: editDocumentsSchema, Hour: time.Now().UTC().Truncate(time.Hour), Documents: []editedDocument{
		specRow(0, 3, 0), specRow(0, 2, 3), specRow(0, 5, 12), specRow(0, 10, 60), specRow(0, 33, 300), specRow(4, 43, 900), specRow(0, 4, 2500),
		otherRow(70, 10, 0, false), otherRow(4, 0, 3, false), otherRow(3, 0, 12, false), otherRow(5, 0, 60, false), otherRow(7, 0, 300, false), otherRow(1, 0, 900, false),
		otherRow(20, 0, 0, true),
		{Kind: "file", Open: true, Hour: 20, HourFirst: 5, Day: 20, DayFirst: 5},
	}}}
}

func (c targetCopy) following(t *testing.T, in *editDocumentsInput, rec copyRecord, phaseCopies int, routes ...mixRoute) (*mixRun, *mixDrawer) {
	t.Helper()
	day := mixSource{From: time.Now().Add(-24 * time.Hour), To: time.Now().Add(24 * time.Hour)}
	mr, d := c.drawerOn(t, mixDocument{Schema: mixSchema, Source: day, Routes: routes}, rec, func(o *mixReplayOptions) {
		o.editDocuments, o.phaseCopies = in, phaseCopies
	})
	d.ids = []string{"ses-run-1", "ses-run-2", "ses-run-3"}
	d.s.registered = len(d.ids)
	var marker int64
	d.marker = func() int64 { marker++; return marker }
	return mr, d
}

func classedRoutes() []mixRoute {
	routes := []mixRoute{targetRoute(mixDocumentEditRoute, accesslog.KindSharedToken, landing), targetRoute(mixIssueUploadRoute, accesslog.KindSharedToken, landing),
		targetRoute(mixProjectUploadRoute, accesslog.KindSharedToken, landing)}
	for i, hourly := range []float64{59, 60, 15} {
		routes[i].RequestsPerDay = 24 * hourly
	}
	return routes
}

func classedRecord(multiple int) copyRecord {
	return copyRecord{Multiple: multiple, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 10}},
		Census: copyCensus{Sizes: copySizes{Copy: copySizeDistributions{IssueBytes: copyDistribution{P50: 100, Max: 1000}}}}}
}

func writtenDocument(req mixRequest) string {
	switch write := req.body.(type) {
	case *mixEdit:
		return write.id
	case *mixNewVersion:
		return write.id
	}
	return ""
}

type drawnTexts struct {
	versions, texts float64
	classes         map[int]float64
}

func (c targetCopy) drawnTexts(t *testing.T, d *mixDrawer, draws int) (specs, others, all drawnTexts) {
	t.Helper()
	known := map[string]int{}
	for i, texts := range classedSpecTexts {
		known[c.value(t, `select id::text from artifacts where issue_key = $1 and is_primary`, fmt.Sprintf("ED-%d", i+4))] = texts
	}
	spec := func(id string) bool { _, ok := known[id]; return ok }
	notes := map[string]int{c.value(t, `select id::text from artifacts where name = 'guide.md'`): 0}
	for i, texts := range classedNotesTexts {
		notes[c.value(t, `select id::text from artifacts where name = $1`, fmt.Sprintf("notes-%d.md", i))] = texts
	}
	specs, others, all = drawnTexts{classes: map[int]float64{}}, drawnTexts{classes: map[int]float64{}}, drawnTexts{classes: map[int]float64{}}
	r := rand.New(rand.NewPCG(5, 8))
	for range draws {
		req, ok := d.draw(r)
		if !ok {
			t.Fatalf("a draw of %s named no document", req.entry.Name)
		}
		id := writtenDocument(req)
		if id == "" {
			continue
		}
		into, texts := &others, notes[id]
		if spec(id) {
			into, texts = &specs, known[id]
		} else if _, ok := notes[id]; !ok {
			t.Fatalf("a draw named document %s, which the seed gave no texts", id)
		}
		for _, count := range []*drawnTexts{into, &all} {
			count.versions++
			count.texts += float64(texts)
			count.classes[texts]++
		}
	}
	return specs, others, all
}

func (d drawnTexts) mean() float64 { return d.texts / max(d.versions, 1) }

func TestNewVersionsReadAsManyTextsAsProductions(t *testing.T) {
	t.Parallel()
	c := classedCopy(t)
	_, old := c.following(t, nil, classedRecord(1), 0, classedRoutes()...)
	const specMean, otherMean, allMean = 592.66, 33.48, 54.99
	if _, _, all := c.drawnTexts(t, old, 2000); within(all.mean(), allMean, 0.1*allMean) {
		t.Fatalf("without production's documents a new version reads %.1f texts, as production's %.1f: this seed cannot show the draw", all.mean(), allMean)
	}
	mr, d := c.following(t, classedProduction(), classedRecord(1), 0, classedRoutes()...)
	const draws = 6000
	specs, others, all := c.drawnTexts(t, d, draws)
	for _, kind := range []struct {
		name   string
		drawn  drawnTexts
		mean   float64
		shares map[int]float64
	}{
		{"specs", specs, specMean, map[int]float64{0: 0.03, 3: 0.02, 12: 0.05, 60: 0.10, 300: 0.33, 900: 0.43, 2500: 0.04}},
		{"other documents", others, otherMean, map[int]float64{0: 0.80, 3: 0.04, 12: 0.03, 60: 0.05, 300: 0.07, 900: 0.01}},
		{"all", all, allMean, nil},
	} {
		if !within(kind.drawn.mean(), kind.mean, 0.1*kind.mean) {
			t.Errorf("a new version of %s reads %.1f texts, want production's %.2f within 10%%", kind.name, kind.drawn.mean(), kind.mean)
		}
		for texts, share := range kind.shares {
			if got := kind.drawn.classes[texts] / kind.drawn.versions; !within(got, share, 0.02) {
				t.Errorf("%.3f of the new versions of %s are of the document with %d texts, want %.2f", got, kind.name, texts, share)
			}
		}
	}
	if got := specs.versions / all.versions; !within(got, 4.0/104, 0.01) {
		t.Errorf("%.3f of the new versions are of specs, want production's %.3f", got, 4.0/104)
	}
	if got := all.versions / draws; !within(got, 104.0/134, 0.03) {
		t.Errorf("%.3f of the requests write a later version of a document, want production's 104 of 134", got)
	}
	plan := d.s.editDocuments()
	if plan == nil || plan.Planned == nil || !within(plan.Planned.All.Versions, 104, 0.5) || !within(plan.Planned.All.MeanTexts, allMean, 0.5) {
		t.Errorf("the plan is %+v, want production's 104 later versions an hour with a mean of %.2f texts", plan, allMean)
	}
	t.Run("and their own texts are read once", func(t *testing.T) { readsTextsOnce(t, c, mr, d) })
}

func TestAnEditedDocumentKeepsItsShareOverTheReplicasOfACopy(t *testing.T) {
	t.Parallel()
	c, rec := multipliedTargetCopy(t, 2)
	in := &editDocumentsInput{File: editDocumentsFile{Schema: editDocumentsSchema, Hour: time.Now().UTC().Truncate(time.Hour), Documents: []editedDocument{specRow(5, 5, 4)}}}
	spec := c.value(t, `select id::text from artifacts where issue_key = 'ED-1' and is_primary`)
	length := int64(len(c.value(t, `select `+versions.TextOf("v")+` from artifact_versions v where v.artifact_id = $1::uuid order by v.number desc limit 1`, spec)))
	in.File.Documents[0].Length, in.File.Documents[0].LengthDay = &length, &length
	route := targetRoute(mixDocumentEditRoute, accesslog.KindSharedToken, landing)
	route.RequestsPerDay = 24 * 10
	drawn := func(d *mixDrawer) map[string]int {
		out := map[string]int{}
		r := rand.New(rand.NewPCG(5, 8))
		for range 900 {
			req, ok := d.draw(r)
			if !ok {
				t.Fatal("a draw named no document")
			}
			out[writtenDocument(req)]++
		}
		return out
	}
	_, d := c.following(t, in, rec, 0, route)
	if got := drawn(d); len(got) != 2 || !within(float64(got[spec]), 450, 75) {
		t.Errorf("900 edits of one document fell on %v, want each of its two replicas about 450 times", got)
	}
	_, pinned := c.following(t, in, rec, 2, route)
	copies, held := pinned.drawCopies(11)
	for k, req := range copies {
		if !held[k] || writtenDocument(req) != copyReplicaID(spec, k) {
			t.Errorf("copy %d of a phase's edit goes to %q, want replica %d of %s", k, writtenDocument(req), k, spec)
		}
	}
	c.exec(t, `update issues set closed_at = now() where key = (select issue_key from artifacts where id = $1::uuid)`, copyReplicaID(spec, 1))
	_, d = c.following(t, in, rec, 0, route)
	if got := drawn(d); got[spec] != 900 {
		t.Errorf("with one replica's issue closed the edits fell on %v, want the other alone", got)
	}
}

func TestTheEditedDocumentsAreThoseOfListsReadOneAfterTheOther(t *testing.T) {
	t.Parallel()
	ctx, c, routes := context.Background(), classedCopy(t), classedRoutes()
	beside := func(route mixRoute) {
		if !slices.ContainsFunc(routes, func(held mixRoute) bool { return held.Method == route.Method && held.Route == route.Route }) {
			route.RequestsPerDay = 1
			routes = append(routes, route)
		}
	}
	for _, mount := range slices.Concat(sortedKeys(mixTargetSpecs), sortedKeys(mixWeighedWrites), []string{mixSpecRoute}) {
		beside(targetRoute(mount, accesslog.KindSession, landing))
	}
	for _, mount := range sortedKeys(mixItemReads) {
		beside(itemReadRoute(mount, accesslog.KindSession))
	}
	beside(readRoute(http.MethodGet, "/api/v1/artifacts/{id}/blocks/{block_id}", 1))
	s, err := planMixSetup(mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7, editDocuments: classedProduction()},
		mixDocument{Schema: mixSchema, Source: mixSource{From: time.Now().Add(-24 * time.Hour), To: time.Now().Add(24 * time.Hour)}, Routes: routes}, "", classedRecord(1), "", dryMixPools(16))
	if err != nil {
		t.Fatal(err)
	}
	together, err := loadMixPools(ctx, c.url, s)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := openMixListSession(ctx, c.url)
	if err != nil {
		t.Fatal(err)
	}
	defer closeMixListSession(conn)
	apart := together
	apart.edits, apart.targets, apart.weights = nil, maps.Clone(together.targets), &mixWriteWeights{kinds: map[string]mixKindDraw{}}
	for _, list := range apart.weights.reads(&apart, s) {
		put, err := list.read(ctx, conn)
		if err != nil {
			t.Fatal(err)
		}
		if put != nil {
			put()
		}
	}
	held, err := loadMixEditCandidates(ctx, conn, &apart, s)
	if err != nil {
		t.Fatal(err)
	}
	if err := loadMixEditPlan(ctx, c.url, &apart, s, held); err != nil {
		t.Fatal(err)
	}
	chosen := func(p mixPools) (out []string) {
		for _, stand := range p.edits.standIns {
			out = append(out, fmt.Sprintf("%s %.3f an hour", stand.id, stand.hourly))
		}
		return out
	}
	if len(together.edits.standIns) == 0 || !reflect.DeepEqual(together.edits.standIns, apart.edits.standIns) {
		t.Errorf("beside the other lists the edits fall on %v, want those of lists read one after the other: %v", chosen(together), chosen(apart))
	}
}

func (c targetCopy) checked(t *testing.T, in *editDocumentsInput, rec copyRecord, rate float64) (*editDocumentsRecord, error) {
	t.Helper()
	day := mixSource{From: time.Now().Add(-24 * time.Hour), To: time.Now().Add(24 * time.Hour)}
	s, err := planMixSetup(mixReplayOptions{rate: rate, sessions: 1, hour: mixHourDay, rngSeed: 7, editDocuments: in}, mixDocument{Schema: mixSchema, Source: day, Routes: classedRoutes()}, "", rec, "", dryMixPools(16))
	if err != nil {
		t.Fatal(err)
	}
	checked, err := checkMixTargets(context.Background(), c.url, s, 0, time.Hour)
	return checked.EditDocuments, err
}

func TestARunWithoutProductionsClassesDoesNotStart(t *testing.T) {
	t.Parallel()
	c := classedCopy(t)
	check := func(in *editDocumentsInput) error {
		_, err := c.checked(t, in, classedRecord(1), 1)
		return err
	}
	if err := check(classedProduction()); err != nil {
		t.Fatalf("a copy with each of production's classes is refused: %v", err)
	}
	heavier := classedProduction()
	heavier.File.Documents[6] = specRow(0, 4, 9000)
	if err := check(heavier); err == nil || !strings.Contains(err.Error(), "specs") || strings.Contains(err.Error(), "no document") {
		t.Errorf("a plan whose specs read 30%% fewer texts than production's ended with %v, want a refusal by the specs' mean", err)
	}
	t.Run("nor one without its lengths or its pace", func(t *testing.T) { refusesOtherLengthsAndPaces(t, c) })
	t.Run("and the choice alone says the same", func(t *testing.T) { triesTheChoiceReadOnly(t, c) })
	c.exec(t, `update issues set closed_at = now() where key = 'ED-10'`)
	if err := check(classedProduction()); err == nil || !strings.Contains(err.Error(), "specs with more than 2000 texts") || !strings.Contains(err.Error(), "4.0%") {
		t.Errorf("a copy whose only spec above 2000 texts is closed ended with %v, want a refusal that names the class and production's 4.0%%", err)
	}
}

func TestTheCountOfTextsIsTheServersScope(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	ctx := context.Background()
	c.exec(t, `with plan as (select id from artifacts where name = 'plan.md'), spec as (select id from artifacts where issue_key = 'ED-1' and is_primary),
		root as (insert into comments (issue_key, author, body, anchor) select 'ED-1', '{}', 'On the plan.', jsonb_build_object('artifact_id', plan.id) from plan returning id),
		own as (insert into comments (artifact_id, author, body) select id, '{}', 'The plan''s own.' from plan returning id),
		ask as (insert into asks (issue_key, author, question, block_artifact_id, block_id) select 'ED-1', '{}', 'Which?', id, 'b-1' from plan returning id),
		reply as (insert into comments (issue_key, author, body, reply_to) select 'ED-1', '{}', 'A reply.', id from root returning id)
		insert into comments (issue_key, author, body, ask_id) select 'ED-1', '{}', 'On the ask.', id from ask`)
	c.exec(t, `insert into messages (issue_key, author, body) values ('ED-1', '{}', 'A message.'), ('ED-2', '{}', 'Another.')`)
	rows, err := c.database.Pool.Query(ctx, `select d.id::text, count(q.id) from artifacts d left join (`+editScopeTexts("artifacts")+`) q on q.id = d.id group by 1`)
	if err != nil {
		t.Fatal(err)
	}
	counted := map[string]int{}
	var id string
	var n int
	if _, err := pgx.ForEachRow(rows, []any{&id, &n}, func() error { counted[id] = n; return nil }); err != nil {
		t.Fatal(err)
	}
	most := 0
	for id, n := range counted {
		sources, err := refs.ScopeSources(ctx, c.database.Pool, id)
		if err != nil {
			t.Fatal(err)
		}
		if n != len(sources)-1 {
			t.Errorf("document %s has %d texts, and the server reads %d beside the document", id, n, len(sources)-1)
		}
		most = max(most, n)
	}
	if plan := c.document(t, "ED-1", "plan.md"); counted[plan] != 5 || most < 5 {
		t.Errorf("the plan has %d texts, want its comment, the reply, its own comment, its ask and the comment on that", counted[plan])
	}
}

func TestTheCountOfTextsFindsAsksAndCommentsByTheirIndexes(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	conn, err := pgx.Connect(context.Background(), c.url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if _, err := conn.Exec(context.Background(), `set enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	rows, err := conn.Query(context.Background(), `explain (costs off) `+editScopeTexts("artifacts"))
	if err != nil {
		t.Fatal(err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if plan := strings.Join(lines, "\n"); strings.Contains(plan, "Seq Scan on asks") || strings.Contains(plan, "Seq Scan on comments") || !strings.Contains(plan, "asks_issue_key") {
		t.Errorf("the count reads a whole table for its documents' texts:\n%s", plan)
	}
}

func TestProductionsDocumentsCountTextsUpToTheEndOfTheirHourAndDay(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	ctx := context.Background()
	c.exec(t, `update comments set created_at = '2026-12-20T00:00:00Z'`)
	c.exec(t, `update asks set created_at = '2026-12-20T00:00:00Z'`)
	c.exec(t, `insert into comments (issue_key, author, body, created_at) values ('ED-1', '{}', 'In the next hour.', '2026-12-29T01:00:00Z'), ('ED-1', '{}', 'In the next day.', '2026-12-30T00:00:00Z')`)
	c.exec(t, `update artifact_versions set created_at = '2026-12-20T00:00:00Z'`)
	c.exec(t, `update artifact_versions v set created_at = '2026-12-29T00:59:59Z' from artifacts a where a.id = v.artifact_id and a.issue_key = 'ED-1' and (v.number > 1 or a.name = 'plan.md')`)
	c.exec(t, `with last as (select v.artifact_id, max(v.number) as number from artifact_versions v join artifacts a on a.id = v.artifact_id where a.issue_key = 'ED-1' and a.is_primary group by 1)
		insert into artifact_versions (id, artifact_id, number, markdown, authors, named, created_at) select gen_random_uuid(), artifact_id, number + 1, repeat('é', 54321), '[]', false, '2026-12-29T12:00:00Z' from last`)
	conn, err := pgx.Connect(ctx, c.url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var script, answer strings.Builder
	if err := editDocumentsCommand([]string{"-sql"}, &script); err != nil {
		t.Fatal(err)
	}
	results, err := conn.PgConn().Exec(ctx, strings.ReplaceAll(script.String(), `:'hour'`, `'2026-12-29T00:00:00Z'`)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	for _, result := range results {
		for _, row := range result.Rows {
			answer.Write(append(slices.Clone(row[0]), '\n'))
		}
	}
	dir := t.TempDir()
	rows, out := filepath.Join(dir, "rows.jsonl"), filepath.Join(dir, "edit-documents.json")
	if err := os.WriteFile(rows, []byte("SET\n"+answer.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := editDocumentsCommand([]string{"-hour", "2026-12-29T00:00:00Z", "-rows", rows, "-out", out}, &answer); err != nil {
		t.Fatal(err)
	}
	in, err := readEditDocuments(out)
	if err != nil {
		t.Fatal(err)
	}
	documents := in.File.Documents
	if len(documents) != 2 || !documents[0].Spec || documents[1].Spec {
		t.Fatalf("the hour's documents are %+v, want the edited spec and the new plan", documents)
	}
	spec, plan := documents[0], documents[1]
	if spec.Hour != 1 || spec.HourFirst != 0 || spec.Texts != 4 || spec.TextsDay == nil || *spec.TextsDay != 5 {
		t.Errorf("the spec is %+v with %d texts at the day's end, want one later version, 4 texts at the hour's end and 5 at the day's", spec, *spec.TextsDay)
	}
	if *spec.Length == 0 || *spec.Length > 1000 || *spec.LengthDay != 54300 || spec.ProjectRank != 1 {
		t.Errorf("the spec has %d characters at the hour's end and %d at the day's in the project of rank %d, want its short text, then 54300 of the 54321, and rank 1", *spec.Length, *spec.LengthDay, spec.ProjectRank)
	}
	if plan.Hour != 1 || plan.HourFirst != 1 || plan.Texts != 0 || plan.TextsDay != nil {
		t.Errorf("the plan is %+v, want one first version and no text", plan)
	}
}

func TestProductionsSharesComeFromLaterVersionsOfDocuments(t *testing.T) {
	t.Parallel()
	f := classedProduction().File
	reads := f.reads()
	if f.specsOf() != editOfDay || !within(reads.Later.Specs.MeanTexts, 592.66, 0.01) || !within(reads.Later.Others.MeanTexts, 33.48, 0.01) || !within(reads.Later.All.MeanTexts, 54.98, 0.01) || reads.Later.All.Versions != 104 {
		t.Errorf("with 4 specs in the hour the later versions are %+v of the %s, want those of the day's specs in the hour's share", reads.Later, f.specsOf())
	}
	if files, documents, versions := f.uploads(false, 65); files != 20 || documents != 10 || versions != 35 {
		t.Errorf("65 accepted uploads are %d files, %d new documents and %d new versions, want 20, 10 and 35", files, documents, versions)
	}
	f.Documents = append(f.Documents, specRow(196, 196, 50))
	if reads := f.reads(); f.specsOf() != editOfHour || reads.Later.Specs.Versions != 200 || !within(reads.Later.Specs.MeanTexts, 67, 0.01) {
		t.Errorf("with 200 specs in the hour the later versions are %+v of the %s, want the hour's own", reads.Later.Specs, f.specsOf())
	}
}

func standInsOf(t *testing.T, units []editUnit, held []editCandidate, pace float64) map[string]float64 {
	t.Helper()
	choice, err := chooseStandIns(units, held, editGroups{pace, pace, pace}, editReach, func(c editCandidate) (bool, error) { return c.id != "fixed", nil })
	if err != nil || len(choice.missing) != 0 {
		t.Fatalf("missing %v (%v)", choice.missing, err)
	}
	got := map[string]float64{}
	for _, s := range choice.standIns {
		got[s.id] = s.versions
	}
	return got
}

func TestStandInsAreTheNearestDocumentsThatAnEditCanChange(t *testing.T) {
	t.Parallel()
	unit := func(versions float64, texts int64) editUnit {
		return editUnit{editWeight: editWeight{versions: versions, texts: texts}}
	}
	held := func(id string, texts int64) editCandidate { return editCandidate{id: id, texts: texts} }
	for _, tc := range []struct {
		name  string
		units []editUnit
		held  []editCandidate
		want  map[string]float64
	}{
		{"the nearest of the class", []editUnit{unit(3, 130)}, []editCandidate{held("a", 400), held("b", 150), held("c", 99)}, map[string]float64{"b": 3}},
		{"documents as near share the versions", []editUnit{unit(5, 0), unit(4, 0), unit(1, 0)}, []editCandidate{held("a", 0), held("b", 0)}, map[string]float64{"a": 5, "b": 5}},
		{"one whose history holds no change is passed over", []editUnit{unit(2, 600)}, []editCandidate{held("fixed", 600), held("b", 1900)}, map[string]float64{"b": 2}},
	} {
		if got := standInsOf(t, tc.units, tc.held, 1); fmt.Sprint(got) != fmt.Sprint(tc.want) {
			t.Errorf("%s: the versions fall on %v, want %v", tc.name, got, tc.want)
		}
	}
	choice, err := chooseStandIns([]editUnit{unit(2, 600)}, []editCandidate{held("fixed", 600), held("b", 90)}, editGroups{1, 1, 1}, editReach, func(c editCandidate) (bool, error) { return c.id != "fixed", nil })
	if err != nil || choice.missing[editCell{false, 5}] != 2 {
		t.Errorf("a class whose only document takes no edit leaves %v (%v), want its 2 versions missing", choice.missing, err)
	}
}

func TestStandInsAreAsLongAsProductionsDocuments(t *testing.T) {
	t.Parallel()
	unit := func(versions float64, texts, length int64) editUnit {
		return editUnit{editWeight: editWeight{versions: versions, texts: texts, length: length, rank: 1}, heavy: versions > editHeavyDay}
	}
	held := func(id string, texts, length int64) editCandidate {
		return editCandidate{id: id, texts: texts, length: length, rank: 1}
	}
	got := standInsOf(t, []editUnit{unit(4, 300, 400_000), unit(5, 300, 4_000)}, []editCandidate{held("short", 300, 5_000), held("long", 310, 390_000)}, 1)
	if got["long"] != 4 || got["short"] != 5 {
		t.Errorf("the versions fall on %v, want the 4 of the long document on the long one and the 5 of the short on the short", got)
	}
	got = standInsOf(t, []editUnit{unit(80, 200, 400_000)}, []editCandidate{held("as many texts", 200, 300_000), held("as long", 480, 400_000)}, 1)
	if got["as long"] != 80 {
		t.Errorf("a document with 80 versions falls on %v, want the one as long, though its texts are further off", got)
	}
}

func TestNoStandInGetsMoreVersionsThanItsRealDocument(t *testing.T) {
	t.Parallel()
	const pace = 20.0 / 6
	units := []editUnit{{editWeight: editWeight{versions: 255, length: 400_000}}, {editWeight: editWeight{versions: 30, length: 400_000}}, {editWeight: editWeight{versions: 1, length: 400_000}}}
	var held []editCandidate
	for i := range 9 {
		held = append(held, editCandidate{id: fmt.Sprint(i), length: 400_000 + 100*int64(i)})
	}
	got := standInsOf(t, units, held, pace)
	quarters, most := 0, 0.0
	for _, versions := range got {
		if versions >= 255.0/4 {
			quarters++
		}
		most = max(most, versions*pace)
	}
	if quarters != 4 || most > 255 {
		t.Errorf("255, 30 and 1 versions at %.1f an hour each fall on %v, want the 255 in even shares on 4 documents and no document above 255 an hour, got %.0f", pace, got, most)
	}
	if got := standInsOf(t, units[2:], held, pace); len(got) != 1 {
		t.Errorf("one version at %.1f an hour falls on %v, want a single document, since 12 an hour are allowed", pace, got)
	}
}

func TestStandInsStayInProductionsProject(t *testing.T) {
	t.Parallel()
	units := []editUnit{{editWeight: editWeight{versions: 5, length: 200_000, rank: 1}}}
	near, far := editCandidate{id: "near", length: 200_000, rank: 2}, editCandidate{id: "far", length: 180_000, rank: 1}
	if got := standInsOf(t, units, []editCandidate{near, far}, 1); got["far"] != 5 {
		t.Errorf("a document of the largest project falls on %v, want the one of the copy's largest project, 10%% shorter", got)
	}
	far.length = 120_000
	if got := standInsOf(t, units, []editCandidate{near, far}, 1); got["near"] != 5 {
		t.Errorf("a document of the largest project falls on %v, want the one as long, since that of its project is 40%% shorter", got)
	}
}

func TestTheShareOfLongVersionsIsHeld(t *testing.T) {
	t.Parallel()
	shorter, longer := otherRow(10, 0, 0, false), otherRow(10, 0, 0, false)
	shorter.Length, longer.Length = new(int64(99_000)), new(int64(101_000))
	in := &editDocumentsInput{File: editDocumentsFile{Documents: []editedDocument{shorter, longer}}}
	refusal := func(lengths ...int64) error {
		plan := &mixEditPlan{input: in, units: in.File.later()}
		for _, length := range lengths {
			plan.standIns = append(plan.standIns, &editStandIn{editCandidate: editCandidate{length: length}, versions: 10})
		}
		plan.weigh(editGroups{1, 1, 1})
		return plan.refusal(false)
	}
	if err := refusal(99_000, 101_000); err != nil {
		t.Errorf("documents as long as production's are refused: %v", err)
	}
	if err := refusal(100_000, 100_000); err == nil {
		t.Error("a run with production's mean and no version over 100,000 characters starts, and half of production's are over it")
	}
}

func refusesOtherLengthsAndPaces(t *testing.T, c targetCopy) {
	check := func(in *editDocumentsInput, rec copyRecord, rate float64) (*editDocumentsRecord, error) {
		return c.checked(t, in, rec, rate)
	}
	seed := classedRecord(1)
	seed.Source.Kind = copySourceSeed
	seed.WriteTargets.From, seed.WriteTargets.To = time.Now().Add(-24*time.Hour), time.Now().Add(24*time.Hour)
	longer := classedProduction()
	for i := range longer.File.Documents {
		if d := &longer.File.Documents[i]; d.written() {
			d.Length = new(int64(40))
		}
	}
	if _, err := check(longer, classedRecord(1), 1); err == nil || !strings.Contains(err.Error(), "characters") {
		t.Errorf("a copy whose documents are half as long as production's ended with %v, want a refusal by their length", err)
	}
	if _, err := check(withoutLengths(classedProduction()), classedRecord(1), 1); err == nil {
		t.Error("a copy of production takes a file that names no length")
	}
	if record, err := check(withoutLengths(classedProduction()), seed, 1); err != nil || !record.NoLengths {
		t.Errorf("a seed with a file that names no length gives %+v (%v), want a run whose record says that the length is not held", record, err)
	}
	if _, err := check(classedProduction(), classedRecord(1), 3); err == nil || !strings.Contains(err.Error(), "an hour") {
		t.Errorf("three times production's versions on one document of the copy ended with %v, want a refusal", err)
	}
	if record, err := check(classedProduction(), seed, 3); err != nil || record.Most.Over == 0 || record.Most.Planned <= 60 || record.Most.Real != 60 {
		t.Errorf("a seed at three times production's versions gives %+v (%v), want a run whose record says more than production's 60 an hour", record, err)
	}
}

func TestAShortWindowDrawsEachDocumentAtItsShare(t *testing.T) {
	t.Parallel()
	var standIns []*editStandIn
	for i, versions := range []float64{255, 120, 80, 30, 10, 5} {
		standIns = append(standIns, &editStandIn{editCandidate: editCandidate{id: fmt.Sprint(i)}, versions: versions})
	}
	order := newEditOrder([]*editSequence{newEditSequence(standIns[:1]), newEditSequence(standIns[1:])}, []float64{0.04, 0.96})
	for window := range 20 {
		got := map[string]float64{}
		for range 100 {
			got[order.next().id]++
		}
		for i, want := range []float64{4, 96 * 120 / 245., 96 * 80 / 245., 96 * 30 / 245., 96 * 10 / 245., 96 * 5 / 245.} {
			if math.Abs(got[fmt.Sprint(i)]-want) > 3 {
				t.Fatalf("window %d of 100 draws takes document %d %.0f times, want %.1f within 3", window, i, got[fmt.Sprint(i)], want)
			}
		}
	}
}

func TestAnEditMovesWithinItsClass(t *testing.T) {
	t.Parallel()
	ws := newMixEditWalks("")
	ws.movesAmong([]string{"none-1", "none-2", "heavy-1", "heavy-2"})
	ws.movesWithin([][]string{{"none-1", "none-2"}, {"heavy-1", "heavy-2"}})
	ws.takesNoEdit("heavy-1", mixEditUnchanged)
	for range 3 {
		if other, ok := ws.another("heavy-1"); !ok || other != "heavy-2" {
			t.Fatalf("an edit that heavy-1 cannot take goes to %q, want heavy-2, the other document of its class", other)
		}
	}
	ws.takesNoEdit("heavy-2", mixEditUnchanged)
	if other, ok := ws.another("heavy-1"); ok {
		t.Errorf("with no document of its class left the edit goes to %q, want none", other)
	}
}

func TestTheRunCountsTheTextsAndTheQuestionRowsOfItsNewVersions(t *testing.T) {
	t.Parallel()
	for _, table := range []bool{false, true} {
		t.Run(fmt.Sprintf("the table %t", table), func(t *testing.T) {
			t.Parallel()
			c := classedCopy(t)
			ctx := t.Context()
			if table {
				c.exec(t, `insert into document_scope_questions (artifact_id, version, questions) select id, 1, '[]' from artifacts where is_primary or name = 'notes-4.md'`)
			} else {
				c.exec(t, `drop table document_scope_questions`)
			}
			mr, d := c.following(t, classedProduction(), classedRecord(1), 0, classedRoutes()...)
			if err := d.s.edits.prepare(ctx, []string{c.document(t, "ED-2", "notes-0.md")}); err != nil {
				t.Fatal(err)
			}
			heavy := c.document(t, "ED-2", "notes-4.md")
			r := rand.New(rand.NewPCG(5, 8))
			var later, specs, heavies int64
			from := time.Now()
			for range 90 {
				req, ok := d.draw(r)
				if !ok {
					t.Fatal("a draw named no document")
				}
				if status := c.send(t, mr, req); status/100 != 2 {
					t.Fatalf("%s was answered %d", req.path, status)
				}
				if id := writtenDocument(req); id != "" {
					later++
					switch {
					case id == heavy:
						heavies++
					case c.value(t, `select is_primary::text from artifacts where id = $1::uuid`, id) == "true":
						specs++
					}
				}
			}
			if specs == 0 || heavies == 0 {
				t.Fatalf("90 requests wrote %d specs and %d versions of the document with 300 texts, want some of each", specs, heavies)
			}
			record := mr.record(nil, nil, nil, mixSocketCounts{}).EditDocuments
			record.measure(ctx, c.url, from, time.Now().Add(time.Second))
			if record.Run == nil || record.Run.Later.All.Versions != float64(later) || record.Run.Later.Specs.Versions != float64(specs) || !within(record.Run.Later.Others.Shares[4], float64(heavies)/float64(later-specs), 1e-9) {
				t.Errorf("the run's count is %+v (%s), want %d later versions, %d of specs and %d with 300 texts", record.Run, record.Unread, later, specs, heavies)
			}
			if characters := float64(specs*classedSpecLength+(later-specs)*classedNotesLength) / float64(later); record.Run != nil && !within(record.Run.Later.All.MeanLength, characters, 0.1*characters) {
				t.Errorf("the run wrote %.1f characters a version, want %.1f", record.Run.Later.All.MeanLength, characters)
			}
			want := editQuestionCount{Table: table}
			if table {
				want.Specs.With, want.Others = specs, editQuestionRow{With: heavies, Without: later - specs - heavies}
			}
			if record.Questions == nil || *record.Questions != want {
				t.Errorf("with the table %t the rows before the writes are %+v, want %+v", table, record.Questions, want)
			}
		})
	}
}

func readsTextsOnce(t *testing.T, c targetCopy, mr *mixRun, d *mixDrawer) {
	ctx := t.Context()
	ws := d.s.edits
	cells := d.s.pools.edits.moves()
	ws.movesWithin(cells)
	ids := slices.Concat(cells...)
	if err := ws.prepare(ctx, ids); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if !ws.slot(id).read {
			t.Errorf("the texts of document %s are read in the window, want them read at the set-up", id)
		}
	}
	ws.keptBytes.Store(mixUploadWalkBytes)
	r := rand.New(rand.NewPCG(5, 8))
	uploaded := 0
	for range 40 {
		req, ok := d.draw(r)
		if !ok {
			t.Fatal("a draw named no document")
		}
		if upload, ok := req.body.(*mixNewVersion); ok {
			uploaded++
			if status := c.send(t, mr, req); status/100 != 2 || !ws.slot(upload.id).read {
				t.Fatalf("the upload of a new version was answered %d and its document's texts are kept: %t; want them kept for the next one", status, ws.slot(upload.id).read)
			}
		}
	}
	if uploaded == 0 {
		t.Fatal("40 draws held no upload of a new version")
	}
	form, err := versions.ReadForm(ctx, c.database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	for size, want := range map[int]int{600_000: 2, 300_000: 3} {
		c.exec(t, `delete from artifact_versions where artifact_id = $1::uuid and number > 2`, ids[0])
		c.exec(t, `insert into artifact_versions (id, artifact_id, number, markdown, authors, named, created_at)
			select gen_random_uuid(), $1::uuid, n, n || repeat('x', $2::int), '[]', false, now() from generate_series(3, 9) n`, ids[0], size)
		if vs, err := readEditVersions(ctx, c.database.Pool, form, ids[0], mixNewestVersions); err != nil || len(vs) != want {
			t.Errorf("of a document with %d characters %d texts are kept (%v), want %d", size, len(vs), err, want)
		}
	}
}

func TestTheRecordHoldsTheSavesThatWaitedForAnEarlierOne(t *testing.T) {
	t.Parallel()
	ws := newMixEditWalks("")
	ws.slots["a"] = &mixEditSlot{read: true}
	before := time.Now()
	earlier := ws.hold(t.Context(), "a")
	asks, done := make(chan struct{}), make(chan struct{})
	go func() {
		close(asks)
		ws.hold(context.Background(), "a").mu.Unlock()
		close(done)
	}()
	<-asks
	time.Sleep(1300 * time.Millisecond)
	earlier.mu.Unlock()
	<-done
	after := time.Now()
	ws.hold(t.Context(), "a").mu.Unlock()
	record := &editDocumentsRecord{walks: ws}
	record.measure(t.Context(), "postgres://127.0.0.1:1/none?connect_timeout=1", before, after)
	if got := record.Waits; got == nil || got.Saves != 2 || got.Waited != 1 || got.OverSecond != 1 || !within(got.WaitedS, 1.3, 0.3) || got.LongestS != got.WaitedS {
		t.Errorf("two saves of one document in the window, the second while the first held it for 1.3 s, leave %+v, want 2 saves of which 1 waited over a second", got)
	}
}

func triesTheChoiceReadOnly(t *testing.T, c targetCopy) {
	dir := t.TempDir()
	path, pgFile := filepath.Join(dir, "edit-documents.json"), filepath.Join(dir, "pg")
	if err := writeIndentedJSON(path, classedProduction().File); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pgFile, []byte(c.url+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	try := func(rate, copies string) (editDocumentsRecord, string, error) {
		var out strings.Builder
		err := editDocumentsCommand([]string{"-choose", path, "-pg-file", pgFile, "-rate-multiple", rate, "-copies", copies}, &out)
		var record editDocumentsRecord
		if failed := json.Unmarshal([]byte(out.String()), &record); failed != nil {
			t.Fatalf("the output is no record (%v): %v", failed, err)
		}
		return record, out.String(), err
	}
	record, text, err := try("6", "6")
	if err != nil || !within(record.Planned.All.MeanTexts, 54.98, 0.5) || !within(record.Planned.All.Versions, 104, 0.01) || !within(record.Most.Planned, 60, 0.01) || record.Most.Real != 60 {
		t.Errorf("the choice on a copy with each of production's classes ended with %v and %+v, want production's own mean and 60 versions an hour", err, record)
	}
	for _, name := range append([]string{"notes-", "guide", "ED-"}, classedTitles...) {
		if strings.Contains(text, name) {
			t.Errorf("the output holds %q, a name of the copy", name)
		}
	}
	if record, _, err := try("20", "6"); err == nil || record.Most.Over == 0 {
		t.Errorf("3.3 times production's versions on each document ended with %v and %+v, want a refusal and the count of the documents over", err, record.Most)
	}
	if made := c.value(t, `select coalesce(to_regclass('public.loadtest_mix_edit_sources')::text, 'none')`); made != "none" {
		t.Errorf("the choice made the table %s, want a session that only reads", made)
	}
}

func TestAnEditDocumentsFileOfAnotherHourIsRefused(t *testing.T) {
	t.Parallel()
	hour := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	doc := mixDocument{Source: mixSource{From: hour, To: hour.Add(24 * time.Hour)}}
	in := &editDocumentsInput{File: editDocumentsFile{Hour: hour}}
	if err := in.checkMix(doc, 0, false); err != nil {
		t.Errorf("the mix's own hour is refused: %v", err)
	}
	if err := in.checkMix(doc, 1, false); err == nil {
		t.Error("the file of hour 00 is taken for a replay of hour 01")
	}
	later := doc
	later.Agents = &mixAgents{Hour: hour.Add(21 * time.Hour)}
	if err := in.checkMix(later, 21, false); err == nil {
		t.Error("the file of hour 00 is taken for a load of hour 21")
	}
	if err := in.checkMix(later, 21, true); err != nil {
		t.Errorf("a step of another hour refuses the file of its day: %v", err)
	}
	in.File.Hour = hour.Add(-time.Hour)
	if err := in.checkMix(doc, -1, false); err == nil {
		t.Error("the file of the day before the mix's is taken")
	}
	if err := in.checkMix(later, 21, true); err == nil {
		t.Error("a step of another hour takes the file of another day")
	}
	path := filepath.Join(t.TempDir(), "edit-documents.json")
	for name, change := range map[string]func(f *editDocumentsFile){
		"no later version":      func(f *editDocumentsFile) { f.Documents = []editedDocument{otherRow(1, 1, 0, false)} },
		"a spec with no day":    func(f *editDocumentsFile) { f.Documents[0].TextsDay = nil },
		"more first than all":   func(f *editDocumentsFile) { f.Documents[7].HourFirst = 90 },
		"a length of one alone": func(f *editDocumentsFile) { f.Documents[7].Length = nil },
		"another schema":        func(f *editDocumentsFile) { f.Schema = 2 },
		"no start of an hour":   func(f *editDocumentsFile) { f.Hour = f.Hour.Add(time.Minute) },
		"the file as it should": func(*editDocumentsFile) {},
	} {
		f := classedProduction().File
		change(&f)
		raw, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readEditDocuments(path); (err == nil) != (name == "the file as it should") {
			t.Errorf("%s: the file was read with %v", name, err)
		}
	}
}

func TestACampaignsRunsTakeItsEditedDocuments(t *testing.T) {
	t.Parallel()
	c := &campaign{st: &campaignState{Config: campaignConfig{EditDocumentsSHA256: "wanted"}}}
	j := &campaignJob{Name: "edited-control", Dir: t.TempDir()}
	for _, sha := range []string{"wanted", "different", ""} {
		b, err := json.Marshal(summary{Mix: &mixRecord{EditDocuments: &editDocumentsRecord{SHA256: sha}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(j.Dir, summaryFileName), b, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := c.checkRunEditDocuments(j); (err == nil) != (sha == "wanted") {
			t.Errorf("a run whose edited documents have SHA-256 %q is read with %v", sha, err)
		}
	}
}
