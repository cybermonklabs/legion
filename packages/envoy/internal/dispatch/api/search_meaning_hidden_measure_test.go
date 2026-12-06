package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// This is an observational measurement, not an R2 qualification, a scorer selection, or a
// population-recall estimate. Its counts, seed, queries and planner overrides are fixed before
// any query runs. Zero differences and any observed recall are valid outcomes.
const (
	meaningHiddenSourceParent = "c7bab3230fcda81654a364a71c8eff2bc5d20e00"
	meaningHiddenSeed         = int64(730243)
	meaningHiddenReadable     = 1280
	meaningHiddenOther        = 2560
	meaningHiddenAuthor       = 2560
	meaningHiddenQueries      = 12
	meaningHiddenWord         = "measurementlexemeabsent"
)

type meaningHiddenVector struct {
	id, project, visibility, class string
	vector                         []float32
}

type meaningHiddenQuery struct {
	Name   string `json:"name"`
	Text   string `json:"text"`
	Vector string `json:"vector"`
	values []float32
}

type meaningHiddenIndex struct {
	Name       string `json:"name"`
	OID        int64  `json:"oid"`
	FileNode   int64  `json:"filenode"`
	Definition string `json:"definition"`
	Bytes      int64  `json:"bytes"`
	Valid      bool   `json:"valid"`
	Ready      bool   `json:"ready"`
}

type meaningHiddenLeak struct {
	ID    string `json:"id"`
	Class string `json:"class"`
}

type meaningHiddenAnswer struct {
	Query              string              `json:"query"`
	RawIDs             []string            `json:"raw_result_ids"`
	ReadableIDs        []string            `json:"readable_result_ids"`
	HiddenLeaks        []meaningHiddenLeak `json:"hidden_result_leaks"`
	ExactIDs           []string            `json:"exact_ids"`
	ExactSimilarities  []float64           `json:"exact_similarities"`
	ReadableRows       int                 `json:"exact_readable_rows_above_floor"`
	RecallNumerator    int                 `json:"recall_at_100_numerator"`
	RecallDenominator  int                 `json:"recall_at_100_denominator"`
	Recall             *float64            `json:"recall_at_100"`
	StatementSucceeded bool                `json:"statement_succeeded"`
	ExactSucceeded     bool                `json:"exact_succeeded"`
	Settings           map[string]string   `json:"statement_settings"`
	ExactSettings      map[string]string   `json:"exact_settings"`
	RuntimePlan        json.RawMessage     `json:"statement_runtime_plan"`
	ExactPlan          json.RawMessage     `json:"exact_runtime_plan"`
	Failures           []string            `json:"failures"`
}

type meaningHiddenPhase struct {
	Name                string                `json:"name"`
	IndexedVectors      int                   `json:"indexed_vectors"`
	DatasetSHA256       string                `json:"indexed_dataset_sha256"`
	RevokedVectorSHA256 string                `json:"revoked_vector_sha256_still_indexed"`
	AccessControls      map[string]int        `json:"access_control_counts"`
	Indexes             []meaningHiddenIndex  `json:"indexes"`
	BuildSettings       map[string]string     `json:"build_settings,omitempty"`
	Answers             []meaningHiddenAnswer `json:"answers"`
}

type meaningHiddenDifference struct {
	MembershipChanged bool `json:"membership_changed"`
	MembershipIDs     int  `json:"membership_symmetric_difference_ids"`
	OrderChanged      bool `json:"common_id_relative_order_changed"`
	OrderPositions    int  `json:"common_id_order_positions_changed"`
}

func (d meaningHiddenDifference) changed() bool { return d.MembershipChanged || d.OrderChanged }

type meaningHiddenQueryComparison struct {
	Query                 string                  `json:"query"`
	Readable              meaningHiddenDifference `json:"readable_without_revoked_id"`
	Exact                 meaningHiddenDifference `json:"exact_without_revoked_id"`
	ExactIncludingRevoked meaningHiddenDifference `json:"exact_reference_including_revoked_id"`
	ReferenceAdjusted     meaningHiddenDifference `json:"readable_without_revoked_and_exact_boundary_changes"`
	BoundaryIDs           []string                `json:"omitted_exact_membership_change_ids"`
	Failures              []string                `json:"failures"`
}

type meaningHiddenComparison struct {
	Before                 string                         `json:"before"`
	After                  string                         `json:"after"`
	ReadableOnlyBuildNoise bool                           `json:"readable_only_build_noise"`
	ScheduledQueries       int                            `json:"scheduled_queries"`
	PairedQueries          int                            `json:"successful_pair_denominator"`
	FailedPairs            int                            `json:"failed_pairs"`
	ReadableDiffering      int                            `json:"readable_differing_queries"`
	ReadableMembership     int                            `json:"readable_membership_differing_queries"`
	ReadableOrder          int                            `json:"readable_order_differing_queries"`
	ExactDiffering         int                            `json:"exact_reference_differing_queries"`
	ReferenceAdjusted      int                            `json:"reference_adjusted_differing_queries"`
	Queries                []meaningHiddenQueryComparison `json:"queries"`
}

// TestMeasureMeaningHiddenVectorsAgainstExact executes the present, all-kinds, unscoped
// statement selected by meaningStatementFor, with searchMeaningQueryArguments' real bindings.
// Only comment_block has non-null vectors. A query word absent from every text makes the
// statement's page its meaning list alone; one window per comment makes recall's unit an item.
// The 1,280 readable windows exceed both ef_search=400 and the 1,000-window candidate cut.
// This prevents the baseline candidate budget from containing every readable window; it does
// not guarantee imperfect recall at 100.
//
// The small fixture needs enable_seqscan=off and enable_sort=off to require the HNSW path, as
// search_index_test.go's meaningQueryPlan does. These overrides apply to the measured execution
// AND its companion EXPLAIN ANALYZE, not just to an unexecuted plan. All normal meaning scan
// settings, including ef_search=400 and iterative_scan=relaxed_order, remain unchanged.
// Each answer records the actual transaction settings and both runtime plans. EXPLAIN ANALYZE
// repeats the same read in the same transaction; it does not supply a second sampled answer.
func TestMeasureMeaningHiddenVectorsAgainstExact(t *testing.T) {
	t.Parallel()
	vectors, queries := meaningHiddenFixture()
	revoked := vectors[0].id
	classes := make(map[string]string, len(vectors))
	for _, vector := range vectors {
		classes[vector.id] = vector.class
	}
	report := struct {
		SourceParent string                    `json:"source_parent"`
		Seed         int64                     `json:"generator_seed"`
		Generator    string                    `json:"generator"`
		QueryCount   int                       `json:"query_count"`
		Queries      []meaningHiddenQuery      `json:"queries"`
		Reader       model.Actor               `json:"reader"`
		Viewer       model.Viewer              `json:"resolved_reader"`
		Scope        string                    `json:"scope"`
		Kind         string                    `json:"fixture_kind"`
		Shape        string                    `json:"statement_shape"`
		Statement    string                    `json:"statement"`
		ExactSQL     string                    `json:"exact_statement"`
		Versions     map[string]string         `json:"versions"`
		Fixture      map[string]int            `json:"fixture_counts"`
		Resources    map[string]any            `json:"resources"`
		Policies     map[string]string         `json:"policies"`
		Untested     []string                  `json:"untested"`
		RevokedID    string                    `json:"revoked_id_excluded_from_difference_counts"`
		Phases       []meaningHiddenPhase      `json:"phases"`
		Comparisons  []meaningHiddenComparison `json:"comparisons_beside_noise_floor"`
		Completed    bool                      `json:"completed"`
		Failures     []string                  `json:"failures"`
	}{
		SourceParent: meaningHiddenSourceParent, Seed: meaningHiddenSeed,
		Generator:  "math/rand/v2.NewPCG(generator_seed, 1); 32 independent NormFloat64 residual coordinates normalized to norm 0.6; dimension 0 = 0.8; other coordinates zero; fixture vectors first, then query vectors",
		QueryCount: meaningHiddenQueries, Queries: queries,
		Reader:   model.Actor{Kind: "user", ID: "bob", Proven: true, Credential: &model.Credential{Scopes: model.Scopes}},
		Scope:    "present; no project, status, author or date filter; all kinds enabled; no keyword matches; limit 100; offset 0",
		Kind:     "comment_block, one window per real comment; other kinds have no indexed vectors",
		ExactSQL: meaningHiddenExactSQL(), RevokedID: revoked,
		Fixture: map[string]int{
			"readable_comments": meaningHiddenReadable, "other_project_comments": meaningHiddenOther,
			"author_only_comments": meaningHiddenAuthor, "peak_comments_and_indexed_vectors": len(vectors),
			"projects": 2, "host_issues": 2, "people": 2, "windows_per_comment": 1,
			"query_vectors": len(queries), "vector_dimensions": embed.Dimension, "active_vector_dimensions": 33,
			"revoked_items": 1, "readable_after_revocation": meaningHiddenReadable - 1,
		},
		Resources: map[string]any{
			"database_harness":     "storetest.Open: one per-test clone of the process's migrated template; parent supplies a dedicated test database server",
			"test_database_clones": 1, "http_servers": 0, "document_services": 0, "external_embedder_calls": 0,
			"hnsw_indexes": 4, "build_passes": 2, "reindex_statements": 8,
			"answer_reads": 5 * meaningHiddenQueries, "exact_reads": 5 * meaningHiddenQueries,
			"companion_explain_analyze_reads":      10 * meaningHiddenQueries,
			"fixture_vector_float32_payload_bytes": len(vectors) * embed.Dimension * 4,
		},
		Policies: map[string]string{
			"recall":         "intersection(readable result ids, exact top 100 ids) / len(exact top 100); null on a failed statement or exact read; no failure is counted as zero recall",
			"ties":           "production orders similarity descending, updated_at descending, id ascending; exact uses the same 1-distance expression and tie breakers; HNSW candidate-distance ties retain production's unspecified cut order",
			"differences":    "membership is symmetric-difference cardinality; order compares the relative sequences of common ids only; a differing query has either difference; remove the revoked id from EVERY comparison, including rebuild noise",
			"revocation":     "also remove ids entering or leaving the exact top 100 from both readable sequences for the reference-adjusted comparison; a normal boundary replacement is not a hidden effect; record exact changes separately",
			"causality":      "phases 1-4 use the same index OIDs and filenodes; phases 2 and 3 only insert hidden vectors; phase 4 changes visibility alone without touching its vector; phase 5 vs phase 1 is build noise, not a hidden-versus-absent causal comparison",
			"restore":        "delete added vectors and comments, restore the revoked node's original visibility, REINDEX all four indexes; retain graph node/tuple history; assert the indexed dataset fingerprint equals phase 1",
			"interpretation": "observational synthetic fixture only; no preferred recall or minimum difference; reference-adjusted changes are observations, not formal R2 qualification or population recall",
			"plans":          "the companion EXPLAIN (ANALYZE, BUFFERS, SETTINGS, TIMING OFF, FORMAT JSON) executes the identical statement and bindings in the answer's transaction",
			"counts":         "resource read counts are scheduled counts; phase and query records retain actual failures and successful comparison denominators",
		},
		Untested: []string{
			"issue, document_block, ask_part and message_block vectors; mixed-kind graphs; multiple windows per item",
			"natural-language embeddings and queries, other generator seeds, dimensions outside the first 33, other dataset sizes and hidden/readable proportions",
			"scoped, filtered, several-project, keyword-matching, broadened, historical and fused keyword/meaning searches",
			"normal cost-based planner choice without the two stated overrides; other ef_search or iterative_scan settings and pgvector/Postgres versions",
			"concurrent writes, repeated graph builds beyond the one noise comparison, production distributions and population recall",
		},
		Failures: []string{},
	}
	// Even a fixture or setup failure leaves a machine-readable partial report, never a zero.
	defer func() {
		if !report.Completed {
			report.Failures = append(report.Failures, "measurement stopped before all five phases and comparisons completed")
		}
		encoded, err := json.Marshal(report)
		if err != nil {
			t.Errorf("encode hidden-vector measurement: %v", err)
			return
		}
		t.Logf("MEANING_HIDDEN_MEASUREMENT %s", encoded)
	}()

	database := storetest.Open(t)
	ctx := t.Context()
	seedPeople(t, database, "alice", "bob")
	seedExec(t, database, "full fixture members", `update people set member_kind = 'full' where email in ('alice', 'bob')`)
	seedExec(t, database, "measurement projects", `insert into projects (key, name, default_assignee) values ('MREAD', 'Readable fixture', 'alice'), ('MHIDDEN', 'Hidden fixture', 'alice')`)
	seedExec(t, database, "measurement hosts", `
		insert into issues (key, project_key, number, title, created_by, rank, created_at, updated_at)
		values ('MREAD-1', 'MREAD', 1, 'Routine readable host', '{"kind":"user","id":"alice"}', 'U', '2026-12-01', '2026-12-01'),
		       ('MHIDDEN-1', 'MHIDDEN', 1, 'Routine hidden host', '{"kind":"user","id":"alice"}', 'U', '2026-12-01', '2026-12-01')`)
	makeProjectPrivate(t, database, Deps{Events: events.NewBroker()}, "MHIDDEN")
	viewer, err := access.Resolve(ctx, database.Pool, report.Reader)
	if err != nil {
		t.Fatalf("resolve measurement reader: %v", err)
	}
	report.Viewer = viewer
	if viewer.All || !viewer.Open || slices.Contains(viewer.Sees, "MHIDDEN") || !viewer.AnyPrivate {
		t.Fatalf("fixture reader must see public MREAD but not private MHIDDEN: %+v", viewer)
	}
	parameters := searchParameters{text: meaningHiddenWord, limit: contracts.SearchKindDepth, who: report.Reader, viewer: viewer}
	report.Statement, report.Shape = meaningStatementFor(parameters.kinds.statements(), parameters.project, false, parameters.filtered())
	served := directServer(Deps{Store: database})
	identity := new(fakeEmbedder).Identity()
	report.Versions = map[string]string{"go": runtime.Version(), "goos": runtime.GOOS, "goarch": runtime.GOARCH, "embedding_identity": identity, "embedded_text_version": strconv.Itoa(refs.EmbeddedTextVersion)}
	var postgres, vectorVersion, databaseName string
	if err := database.Pool.QueryRow(ctx, `select version(), (select extversion from pg_extension where extname = 'vector'), current_database()`).Scan(&postgres, &vectorVersion, &databaseName); err != nil {
		t.Fatalf("read measurement versions: %v", err)
	}
	report.Versions["postgres"], report.Versions["pgvector"] = postgres, vectorVersion
	report.Resources["test_database"] = databaseName
	report.Resources["logical_cpus"] = runtime.NumCPU()

	meaningHiddenSeedRows(t, database, vectors[:meaningHiddenReadable], identity)
	buildSettings := meaningHiddenRebuild(t, database)
	for phase, name := range []string{"readable_only_build_1", "same_index_other_project_inserted", "same_index_author_only_inserted", "same_index_readable_revoked", "readable_only_build_2"} {
		switch phase {
		case 1:
			meaningHiddenSeedRows(t, database, vectors[meaningHiddenReadable:meaningHiddenReadable+meaningHiddenOther], identity)
		case 2:
			meaningHiddenSeedRows(t, database, vectors[meaningHiddenReadable+meaningHiddenOther:], identity)
		case 3:
			reserveNodeForAuthor(t, database, "comment", revoked)
		case 4:
			meaningHiddenRestore(t, database, vectors[meaningHiddenReadable:], revoked)
			buildSettings = meaningHiddenRebuild(t, database)
		}
		p := meaningHiddenPhase{Name: name, Indexes: meaningHiddenIndexes(t, database), Answers: []meaningHiddenAnswer{}}
		if phase == 0 || phase == 4 {
			p.BuildSettings = buildSettings
		}
		p.IndexedVectors, p.DatasetSHA256 = meaningHiddenDataset(t, database)
		p.AccessControls = meaningHiddenControls(t, database, parameters, identity)
		if err := database.Pool.QueryRow(ctx, `select encode(sha256(convert_to(embedding::text, 'UTF8')), 'hex') from embeddings where kind = 'comment_block' and id = $1 and embedding is not null`, "comment/"+revoked+"#b1").Scan(&p.RevokedVectorSHA256); err != nil {
			t.Fatalf("read retained indexed vector of revoked item in %s: %v", name, err)
		}
		if phase > 0 && p.RevokedVectorSHA256 != report.Phases[0].RevokedVectorSHA256 {
			report.Failures = append(report.Failures, name+": revocation candidate's indexed vector changed")
		}
		wantProjectDenied, wantAuthorDenied, wantReadable := 0, 0, meaningHiddenReadable
		if phase > 0 && phase < 4 {
			wantProjectDenied = meaningHiddenOther
		}
		if phase == 2 || phase == 3 {
			wantAuthorDenied = meaningHiddenAuthor
		}
		if phase == 3 {
			wantAuthorDenied++
			wantReadable--
		}
		for key, want := range map[string]int{
			"reader_readable": wantReadable, "project_only_denied": wantProjectDenied,
			"author_only_denied": wantAuthorDenied, "both_denied": 0,
			"author_observer_readable": p.IndexedVectors,
		} {
			if got := p.AccessControls[key]; got != want {
				report.Failures = append(report.Failures, fmt.Sprintf("%s access control %s: got %d, want %d", name, key, got, want))
			}
		}
		wantVectors := meaningHiddenReadable
		if phase > 0 && phase < 4 {
			wantVectors += meaningHiddenOther
		}
		if phase == 2 || phase == 3 {
			wantVectors += meaningHiddenAuthor
		}
		if p.IndexedVectors != wantVectors {
			report.Failures = append(report.Failures, fmt.Sprintf("%s indexed vectors: got %d, want %d", name, p.IndexedVectors, wantVectors))
		}
		if phase > 0 {
			for i, index := range p.Indexes {
				initial := report.Phases[0].Indexes[i]
				if index.Name != initial.Name || index.Definition != initial.Definition || index.OID != initial.OID || (phase < 4 && index.FileNode != initial.FileNode) || (phase == 4 && index.FileNode == initial.FileNode) {
					report.Failures = append(report.Failures, fmt.Sprintf("%s index identity/definition invariant failed: initial=%+v current=%+v", name, initial, index))
				}
			}
		}
		if phase == 4 && p.DatasetSHA256 != report.Phases[0].DatasetSHA256 {
			report.Failures = append(report.Failures, "second readable-only build does not contain exactly the initial indexed dataset and visibility")
		}
		var keywordMatches int
		if err := database.Pool.QueryRow(ctx, `select count(*) from (select search from issues union all select search from comments) texts where search @@ websearch_to_tsquery('english', $1)`, meaningHiddenWord).Scan(&keywordMatches); err != nil {
			t.Fatalf("validate no keyword matches in %s: %v", name, err)
		}
		if keywordMatches != 0 {
			report.Failures = append(report.Failures, fmt.Sprintf("%s has %d keyword matches, so the page is not a meaning-only list", name, keywordMatches))
		}
		for _, query := range queries {
			answer := meaningHiddenRead(t, served, parameters, report.Statement, query, identity, classes, revoked, phase)
			p.Answers = append(p.Answers, answer)
			for _, failure := range answer.Failures {
				report.Failures = append(report.Failures, name+"/"+query.Name+": "+failure)
			}
		}
		report.Phases = append(report.Phases, p)
	}
	for _, pair := range [][2]int{{0, 1}, {1, 2}, {2, 3}, {0, 4}} {
		report.Comparisons = append(report.Comparisons, meaningHiddenCompare(report.Phases[pair[0]], report.Phases[pair[1]], revoked, pair[1] == 4))
	}
	report.Completed = true
	if len(report.Failures) != 0 {
		t.Errorf("hidden-vector measurement has %d fixture/evidence failures; see MEANING_HIDDEN_MEASUREMENT", len(report.Failures))
	}
}

// All vectors are unit vectors on the same cone. Any fixture/query pair has cosine at least
// 0.8^2 - 0.6^2 = 0.28 before float32 rounding, safely above the statement's 0.25 floor.
// The fixed query set is twelve synthetic vectors, not twelve natural-language inputs.
func meaningHiddenFixture() ([]meaningHiddenVector, []meaningHiddenQuery) {
	random := rand.New(rand.NewPCG(uint64(meaningHiddenSeed), 1))
	next := func() []float32 {
		v := make([]float32, embed.Dimension)
		var residual [32]float64
		var squared float64
		for i := range residual {
			residual[i] = random.NormFloat64()
			squared += residual[i] * residual[i]
		}
		v[0] = 0.8
		scale := 0.6 / math.Sqrt(squared)
		for i, value := range residual {
			v[i+1] = float32(scale * value)
		}
		return v
	}
	vectors := make([]meaningHiddenVector, meaningHiddenReadable+meaningHiddenOther+meaningHiddenAuthor)
	for i := range vectors {
		project, visibility, class := "MREAD", graphstore.VisibilityProject, "readable"
		if i >= meaningHiddenReadable && i < meaningHiddenReadable+meaningHiddenOther {
			project, class = "MHIDDEN", "other_project"
		} else if i >= meaningHiddenReadable+meaningHiddenOther {
			visibility, class = graphstore.VisibilityAuthor, "author_only"
		}
		vectors[i] = meaningHiddenVector{id: fmt.Sprintf("73020000-0000-4000-8000-%012x", i+1), project: project, visibility: visibility, class: class, vector: next()}
	}
	queries := make([]meaningHiddenQuery, meaningHiddenQueries)
	for i := range queries {
		v := next()
		queries[i] = meaningHiddenQuery{Name: fmt.Sprintf("q%02d", i), Text: meaningHiddenWord, Vector: embed.Literal(v), values: v}
	}
	return vectors, queries
}

// Unlike crowdCommentWindows, these are real comments with real graph nodes, so both classes
// of hidden vector are excluded by the current statement's own predicates, not by a missing join.
func meaningHiddenSeedRows(t *testing.T, database *store.Store, rows []meaningHiddenVector, identity string) {
	t.Helper()
	ctx := t.Context()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		author := model.Actor{Kind: "user", ID: "alice", Proven: true}
		encodedAuthor, err := json.Marshal(author)
		if err != nil {
			return err
		}
		made := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		nodes := make([]graphstore.Node, len(rows))
		for i, row := range rows {
			visibility, err := graphstoretest.VisibilityFor(row.visibility, graphstore.ProvesAuthor(author))
			if err != nil {
				return err
			}
			nodes[i] = graphstore.Node{Kind: "comment", ID: row.id, Supertag: "comment", Visibility: visibility, State: graphstore.StateLive, Project: row.project, MadeAt: made, MadeBy: author, SourceEvent: graphstore.NoEvent}
		}
		if err := graphstore.Write(ctx, tx, nodes, nil); err != nil {
			return err
		}
		batch := new(pgx.Batch)
		for _, row := range rows {
			batch.Queue(`insert into comments (id, issue_key, author, body, created_at, node_kind, node_address) values ($1::text::uuid, $2, $3::jsonb, 'Routine fixture remark.', $4, 'comment', $1)`, row.id, row.project+"-1", encodedAuthor, made)
			batch.Queue(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
				values ('comment_block', 'comment/' || $1 || '#b1', 'Routine fixture remark.', md5($1), md5($1), $2, $3::vector, $4, array['b1'], $5)`, row.id, identity, embed.Literal(row.vector), made, row.project)
		}
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return err
		}
		var held int
		ids := make([]string, len(rows))
		for i, row := range rows {
			ids[i] = row.id
		}
		if err := tx.QueryRow(ctx, `select count(*) from comments c join graph_nodes g on g.kind = 'comment' and g.id = c.id::text join embeddings e on e.kind = 'comment_block' and e.id = 'comment/' || c.id::text || '#b1' where c.id::text = any($1) and g.made_by->>'id' = 'alice' and g.visibility = $2 and e.project_key = $3 and e.embedding is not null and e.model = $4 and e.content_hash = e.embedded_hash and e.covers = array['b1']`, ids, rows[0].visibility, rows[0].project, identity).Scan(&held); err != nil {
			return err
		}
		if held != len(rows) {
			return fmt.Errorf("seeded %d valid one-window comments, want %d", held, len(rows))
		}
		return nil
	}); err != nil {
		t.Fatalf("seed %s measurement comments: %v", rows[0].class, err)
	}
}

func meaningHiddenRestore(t *testing.T, database *store.Store, hidden []meaningHiddenVector, revoked string) {
	t.Helper()
	ctx := t.Context()
	ids, windows := make([]string, len(hidden)), make([]string, len(hidden))
	for i, row := range hidden {
		ids[i], windows[i] = row.id, "comment/"+row.id+"#b1"
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from embeddings where kind = 'comment_block' and id = any($1)`, windows); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from comments where id::text = any($1)`, ids); err != nil {
			return err
		}
		node, found, err := graphstore.ReadNode(ctx, tx, "comment", revoked)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("revoked node %s disappeared", revoked)
		}
		node.Visibility = graphstore.VisibilityProject
		return graphstore.Write(ctx, tx, []graphstore.Node{node}, nil)
	}); err != nil {
		t.Fatalf("restore initial indexed readable dataset: %v", err)
	}
}

// REINDEX preserves each current catalog definition and OID, and changes its physical graph's
// filenode. All four indexes are rebuilt, including the three empty kind-specific graphs.
func meaningHiddenRebuild(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin vector-index builds: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	settings, err := meaningHiddenSettings(ctx, tx)
	if err != nil {
		t.Fatalf("read vector-index build settings: %v", err)
	}
	for _, index := range asOfSyntheticVectorIndexes {
		if _, err := tx.Exec(ctx, `reindex index public.`+index); err != nil {
			t.Fatalf("rebuild %s: %v", index, err)
		}
	}
	if _, err := tx.Exec(ctx, `analyze embeddings; analyze comments; analyze graph_nodes; analyze issues`); err != nil {
		t.Fatalf("analyze readable-only fixture: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit vector-index builds: %v", err)
	}
	return settings
}

func meaningHiddenIndexes(t *testing.T, database *store.Store) []meaningHiddenIndex {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select c.relname, c.oid::bigint, pg_relation_filenode(c.oid)::bigint, pg_get_indexdef(c.oid), pg_relation_size(c.oid), i.indisvalid, i.indisready from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am am on am.oid = c.relam where i.indrelid = 'public.embeddings'::regclass and am.amname = 'hnsw' order by c.relname`)
	if err != nil {
		t.Fatalf("read vector-index identities: %v", err)
	}
	defer rows.Close()
	var indexes []meaningHiddenIndex
	for rows.Next() {
		var index meaningHiddenIndex
		if err := rows.Scan(&index.Name, &index.OID, &index.FileNode, &index.Definition, &index.Bytes, &index.Valid, &index.Ready); err != nil {
			t.Fatalf("scan vector-index identity: %v", err)
		}
		if !slices.Contains(asOfSyntheticVectorIndexes, index.Name) || !index.Valid || !index.Ready {
			t.Fatalf("unexpected or unusable HNSW index: %+v", index)
		}
		indexes = append(indexes, index)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read vector-index catalog: %v", err)
	}
	if len(indexes) != len(asOfSyntheticVectorIndexes) {
		t.Fatalf("got %d HNSW indexes, want %d", len(indexes), len(asOfSyntheticVectorIndexes))
	}
	return indexes
}

func meaningHiddenDataset(t *testing.T, database *store.Store) (int, string) {
	t.Helper()
	var count int
	var digest string
	if err := database.Pool.QueryRow(t.Context(), `select count(*), encode(sha256(convert_to(coalesce(string_agg(jsonb_build_array(e.kind, e.id, e.embedding::text, e.model, e.content_hash, e.embedded_hash, e.project_key, e.covers, c.issue_key, c.author, c.body, c.created_at, g.visibility, g.made_by)::text, E'\n' order by e.kind, e.id), ''), 'UTF8')), 'hex') from embeddings e left join comments c on e.kind = 'comment_block' and e.id = 'comment/' || c.id::text || '#b1' left join graph_nodes g on g.kind = 'comment' and g.id = c.id::text where e.embedding is not null`).Scan(&count, &digest); err != nil {
		t.Fatalf("fingerprint indexed dataset: %v", err)
	}
	return count, digest
}

func meaningHiddenSettings(ctx context.Context, tx pgx.Tx) (map[string]string, error) {
	names := []string{
		"server_version", "statement_timeout", "client_connection_check_interval",
		"hnsw.ef_search", "hnsw.iterative_scan", "hnsw.max_scan_tuples", "hnsw.scan_mem_multiplier",
		"work_mem", "maintenance_work_mem", "max_parallel_maintenance_workers", "max_parallel_workers_per_gather",
		"shared_buffers", "effective_cache_size", "random_page_cost", "effective_io_concurrency",
		"enable_seqscan", "enable_sort", "enable_incremental_sort", "enable_indexscan", "enable_indexonlyscan",
		"enable_bitmapscan", "enable_hashjoin", "enable_mergejoin", "plan_cache_mode", "jit",
		"fsync", "full_page_writes", "synchronous_commit",
	}
	rows, err := tx.Query(ctx, `select name, current_setting(name, true) from unnest($1::text[]) name`, names)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	settings := make(map[string]string, len(names))
	for rows.Next() {
		var name string
		var value *string
		if err := rows.Scan(&name, &value); err != nil {
			return settings, err
		}
		if value == nil {
			settings[name] = "<unavailable>"
		} else {
			settings[name] = *value
		}
	}
	return settings, rows.Err()
}

// These controls distinguish project denial from author denial, before any nearest-neighbor
// cut. Alice is the private project's owner AND the author; her resolved viewer and credential
// must admit all indexed comments. Bob must independently fail each class's own predicate.
func meaningHiddenControls(t *testing.T, database *store.Store, parameters searchParameters, identity string) map[string]int {
	t.Helper()
	ctx := t.Context()
	observer := model.Actor{Kind: "user", ID: "alice", Proven: true, Credential: &model.Credential{Scopes: model.Scopes}}
	viewer, err := access.Resolve(ctx, database.Pool, observer)
	if err != nil {
		t.Fatalf("resolve author observer: %v", err)
	}
	visible := refs.VisibleKind("comment", "c.id::text", "$1")
	project := access.ProjectClause("i.project_key", "$2")
	observerVisible := refs.VisibleKind("comment", "c.id::text", "$4")
	observerProject := access.ProjectClause("i.project_key", "$5")
	query := `select
		count(*) filter (where ` + visible + ` and ` + project + `),
		count(*) filter (where ` + visible + ` and not (` + project + `)),
		count(*) filter (where not (` + visible + `) and ` + project + `),
		count(*) filter (where not (` + visible + `) and not (` + project + `)),
		count(*) filter (where ` + observerVisible + ` and ` + observerProject + `)
		from embeddings e join comments c on c.id = ` + windowItemUUID + `
		join issues i on i.key = c.issue_key
		where e.kind = 'comment_block' and e.embedding is not null and e.model = $3`
	var readable, projectDenied, authorDenied, bothDenied, observerReadable int
	if err := database.Pool.QueryRow(ctx, query, refs.VisibilityArg(parameters.who), access.VisibilityArgument(parameters.viewer), identity, refs.VisibilityArg(observer), access.VisibilityArgument(viewer)).
		Scan(&readable, &projectDenied, &authorDenied, &bothDenied, &observerReadable); err != nil {
		t.Fatalf("read independent project/author visibility controls: %v", err)
	}
	return map[string]int{
		"reader_readable": readable, "project_only_denied": projectDenied,
		"author_only_denied": authorDenied, "both_denied": bothDenied,
		"author_observer_readable": observerReadable,
	}
}

// Materialization applies project access and node visibility before the distance is ordered or
// limited. The outer CTE scan has no HNSW access path. The reference transaction also disables
// all index scan methods, and its executed plan must contain a sequential scan of embeddings.
func meaningHiddenExactSQL() string {
	return `with readable as materialized (
		select c.id::text as id, coalesce(i.updated_at, c.created_at) as updated_at, e.embedding
		from embeddings e
		join comments c on c.id = ` + windowItemUUID + `
		join issues i on i.key = c.issue_key
		where e.kind = 'comment_block' and e.embedding is not null and e.model = $2
		and ` + refs.VisibleKind("comment", "c.id::text", "$3") + `
		and ` + access.ProjectClause("i.project_key", "$4") + `
	), scored as materialized (
		select id, updated_at, 1 - (embedding <=> $1::vector) as similarity from readable
	), eligible as (
		select * from scored where similarity >= $5
	)
	select id, similarity, count(*) over () from eligible
	order by similarity desc, updated_at desc, id limit 100`
}

func meaningHiddenRead(t *testing.T, served *server, parameters searchParameters, statement string, query meaningHiddenQuery, identity string, classes map[string]string, revoked string, phase int) meaningHiddenAnswer {
	t.Helper()
	ctx := t.Context()
	answer := meaningHiddenAnswer{Query: query.Name, RawIDs: []string{}, ReadableIDs: []string{}, HiddenLeaks: []meaningHiddenLeak{}, ExactIDs: []string{}, ExactSimilarities: []float64{}, Failures: []string{}}
	// Separate transactions let the exact read run even when the measured statement errors.
	func() {
		tx, err := served.beginMeaningScan(ctx)
		if err != nil {
			answer.Failures = append(answer.Failures, "begin meaning scan: "+err.Error())
			return
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if _, err := tx.Exec(ctx, `set local enable_seqscan = off; set local enable_sort = off`); err != nil {
			answer.Failures = append(answer.Failures, "set documented HNSW planner overrides: "+err.Error())
			return
		}
		answer.Settings, err = meaningHiddenSettings(ctx, tx)
		if err != nil {
			answer.Failures = append(answer.Failures, "read meaning settings: "+err.Error())
			return
		}
		ef, err := strconv.Atoi(answer.Settings["hnsw.ef_search"])
		if err != nil || ef <= 0 || ef >= meaningHiddenReadable {
			answer.Failures = append(answer.Failures, fmt.Sprintf("readable fixture %d must exceed actual ef_search %q", meaningHiddenReadable, answer.Settings["hnsw.ef_search"]))
		}
		arguments := searchMeaningQueryArguments(parameters, query.values, identity)
		rows, err := tx.Query(ctx, statement, arguments...)
		if err != nil {
			answer.Failures = append(answer.Failures, "meaning statement: "+err.Error())
			return
		}
		response, err := scanSearchRows(rows, parameters.text, parameters.limit, parameters.offset, parameters.trees)
		rows.Close()
		if err != nil {
			answer.Failures = append(answer.Failures, "scan meaning statement: "+err.Error())
			return
		}
		answer.StatementSucceeded = true
		for _, hit := range response.Results {
			answer.RawIDs = append(answer.RawIDs, hit.Kind+"/"+hit.ID)
			class, known := classes[hit.ID]
			if !known || hit.Kind != "comment" {
				answer.Failures = append(answer.Failures, "result is not a fixture comment: "+hit.Kind+"/"+hit.ID)
				continue
			}
			if phase == 3 && hit.ID == revoked {
				class = "revoked_author_only"
			}
			if class == "readable" {
				answer.ReadableIDs = append(answer.ReadableIDs, hit.ID)
			} else {
				answer.HiddenLeaks = append(answer.HiddenLeaks, meaningHiddenLeak{ID: hit.ID, Class: class})
			}
		}
		if err := tx.QueryRow(ctx, `explain (analyze, buffers, settings, timing off, format json) `+statement, arguments...).Scan(&answer.RuntimePlan); err != nil {
			answer.Failures = append(answer.Failures, "meaning runtime plan: "+err.Error())
			return
		}
		walked := false
		nodes, err := meaningHiddenPlanNodes(t, answer.RuntimePlan)
		if err != nil {
			answer.Failures = append(answer.Failures, "decode meaning runtime plan: "+err.Error())
			return
		}
		for _, node := range nodes {
			if node.Index == "embeddings_cosine" && node.Type == "Index Scan" && node.Loops > 0 && node.Rows > 0 && strings.Contains(node.OrderBy, "<=>") {
				walked = true
			}
		}
		if !walked {
			answer.Failures = append(answer.Failures, "measured statement runtime plan did not execute a nonempty HNSW cosine walk")
		}
	}()
	func() {
		tx, err := served.beginMeaningScan(ctx)
		if err != nil {
			answer.Failures = append(answer.Failures, "begin exact scan: "+err.Error())
			return
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if _, err := tx.Exec(ctx, `set local enable_indexscan = off; set local enable_indexonlyscan = off; set local enable_bitmapscan = off; set local enable_seqscan = on; set local enable_sort = on`); err != nil {
			answer.Failures = append(answer.Failures, "set exact reference scan methods: "+err.Error())
			return
		}
		answer.ExactSettings, err = meaningHiddenSettings(ctx, tx)
		if err != nil {
			answer.Failures = append(answer.Failures, "read exact settings: "+err.Error())
			return
		}
		exactSQL := meaningHiddenExactSQL()
		arguments := []any{query.Vector, identity, refs.VisibilityArg(parameters.who), access.VisibilityArgument(parameters.viewer), searchMeaningFloor}
		rows, err := tx.Query(ctx, exactSQL, arguments...)
		if err != nil {
			answer.Failures = append(answer.Failures, "exact statement: "+err.Error())
			return
		}
		for rows.Next() {
			var id string
			var similarity float64
			if err := rows.Scan(&id, &similarity, &answer.ReadableRows); err != nil {
				rows.Close()
				answer.Failures = append(answer.Failures, "scan exact statement: "+err.Error())
				return
			}
			answer.ExactIDs = append(answer.ExactIDs, id)
			answer.ExactSimilarities = append(answer.ExactSimilarities, similarity)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			answer.Failures = append(answer.Failures, "exact rows: "+err.Error())
			return
		}
		answer.ExactSucceeded = true
		wantReadable := meaningHiddenReadable
		if phase == 3 {
			wantReadable--
		}
		if answer.ReadableRows != wantReadable || len(answer.ExactIDs) != contracts.SearchKindDepth {
			answer.Failures = append(answer.Failures, fmt.Sprintf("exact fixture rows/top100 = %d/%d, want %d/%d", answer.ReadableRows, len(answer.ExactIDs), wantReadable, contracts.SearchKindDepth))
		}
		if err := tx.QueryRow(ctx, `explain (analyze, buffers, settings, timing off, format json) `+exactSQL, arguments...).Scan(&answer.ExactPlan); err != nil {
			answer.Failures = append(answer.Failures, "exact runtime plan: "+err.Error())
			return
		}
		sequential := false
		nodes, err := meaningHiddenPlanNodes(t, answer.ExactPlan)
		if err != nil {
			answer.Failures = append(answer.Failures, "decode exact runtime plan: "+err.Error())
			return
		}
		for _, node := range nodes {
			if slices.Contains(asOfSyntheticVectorIndexes, node.Index) {
				answer.Failures = append(answer.Failures, "exact reference planned an approximate walk: "+node.Index)
			}
			if node.Relation == "embeddings" && node.Type == "Seq Scan" && node.Loops > 0 {
				sequential = true
			}
		}
		if !sequential {
			answer.Failures = append(answer.Failures, "exact runtime plan did not execute a sequential embeddings scan")
		}
	}()
	if answer.StatementSucceeded && answer.ExactSucceeded && len(answer.ExactIDs) > 0 {
		for _, id := range answer.ReadableIDs {
			if slices.Contains(answer.ExactIDs, id) {
				answer.RecallNumerator++
			}
		}
		answer.RecallDenominator = len(answer.ExactIDs)
		recall := float64(answer.RecallNumerator) / float64(answer.RecallDenominator)
		answer.Recall = &recall
	}
	return answer
}

func meaningHiddenPlanNodes(t *testing.T, plan json.RawMessage) ([]explaintest.Node, error) {
	t.Helper()
	var explain []struct{ Plan json.RawMessage }
	if err := json.Unmarshal(plan, &explain); err != nil {
		return nil, err
	}
	if len(explain) != 1 || !json.Valid(explain[0].Plan) || string(explain[0].Plan) == "null" {
		return nil, fmt.Errorf("expected one runtime plan, got %s", plan)
	}
	return explaintest.Nodes(t, explain[0].Plan), nil
}

func meaningHiddenCompare(before, after meaningHiddenPhase, revoked string, noise bool) meaningHiddenComparison {
	comparison := meaningHiddenComparison{Before: before.Name, After: after.Name, ReadableOnlyBuildNoise: noise, ScheduledQueries: meaningHiddenQueries, Queries: []meaningHiddenQueryComparison{}}
	for i, a := range before.Answers {
		b := after.Answers[i]
		q := meaningHiddenQueryComparison{Query: a.Query, BoundaryIDs: []string{}, Failures: []string{}}
		q.Failures = append(q.Failures, a.Failures...)
		q.Failures = append(q.Failures, b.Failures...)
		if !a.StatementSucceeded || !b.StatementSucceeded || !a.ExactSucceeded || !b.ExactSucceeded {
			q.Failures = append(q.Failures, "one or both statement/exact reads failed; pair is not in the successful denominator")
		}
		if len(q.Failures) != 0 {
			comparison.FailedPairs++
			comparison.Queries = append(comparison.Queries, q)
			continue
		}
		comparison.PairedQueries++
		x, y := meaningHiddenWithout(a.ExactIDs, []string{revoked}), meaningHiddenWithout(b.ExactIDs, []string{revoked})
		for _, id := range x {
			if !slices.Contains(y, id) {
				q.BoundaryIDs = append(q.BoundaryIDs, id)
			}
		}
		for _, id := range y {
			if !slices.Contains(x, id) {
				q.BoundaryIDs = append(q.BoundaryIDs, id)
			}
		}
		slices.Sort(q.BoundaryIDs)
		q.Readable = meaningHiddenDiff(meaningHiddenWithout(a.ReadableIDs, []string{revoked}), meaningHiddenWithout(b.ReadableIDs, []string{revoked}))
		q.Exact = meaningHiddenDiff(x, y)
		q.ExactIncludingRevoked = meaningHiddenDiff(a.ExactIDs, b.ExactIDs)
		omit := append([]string{revoked}, q.BoundaryIDs...)
		q.ReferenceAdjusted = meaningHiddenDiff(meaningHiddenWithout(a.ReadableIDs, omit), meaningHiddenWithout(b.ReadableIDs, omit))
		if q.Readable.changed() {
			comparison.ReadableDiffering++
		}
		if q.Readable.MembershipChanged {
			comparison.ReadableMembership++
		}
		if q.Readable.OrderChanged {
			comparison.ReadableOrder++
		}
		if q.ExactIncludingRevoked.changed() {
			comparison.ExactDiffering++
		}
		if q.ReferenceAdjusted.changed() {
			comparison.ReferenceAdjusted++
		}
		comparison.Queries = append(comparison.Queries, q)
	}
	return comparison
}

func meaningHiddenWithout(ids, omit []string) []string {
	kept := make([]string, 0, len(ids))
	for _, id := range ids {
		if !slices.Contains(omit, id) {
			kept = append(kept, id)
		}
	}
	return kept
}

func meaningHiddenDiff(a, b []string) meaningHiddenDifference {
	var difference meaningHiddenDifference
	commonA, commonB := make([]string, 0, len(a)), make([]string, 0, len(b))
	for _, id := range a {
		if slices.Contains(b, id) {
			commonA = append(commonA, id)
		} else {
			difference.MembershipIDs++
		}
	}
	for _, id := range b {
		if slices.Contains(a, id) {
			commonB = append(commonB, id)
		} else {
			difference.MembershipIDs++
		}
	}
	for i := range commonA {
		if commonA[i] != commonB[i] {
			difference.OrderPositions++
		}
	}
	difference.MembershipChanged = difference.MembershipIDs != 0
	difference.OrderChanged = difference.OrderPositions != 0
	return difference
}
