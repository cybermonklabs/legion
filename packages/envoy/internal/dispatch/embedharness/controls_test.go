package embedharness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
)

// The two controls of the harness that read a copy of the corpus, and what they share with
// TestHarnessFusionIsTheHeadsFusion, which holds the same code to the head's own search on a
// small database in every run of the suite.

// controlTop is how many results each control compares: the ten nDCG@10 scores.
const controlTop = 10

// topItems is the items of the first controlTop of results.
func topItems(results []RunResult) []Item {
	return items(results[:min(len(results), controlTop)])
}

// fusedThroughTheArms is, for each of queries, the answer the harness's fusion gives the
// keyword-only answers of keywords, the meaning list of set as search's own arms read it
// (meaningOnlyStatement), its rows a fusion can place held to the query's conditions
// (testConditions), and the windows in set of the documents and comments of the query's body list
// as search's own-window legs read them (ownWindowsOf), at floor: the fusion with nothing of the
// harness's sample or of its own ranking in it. Every read runs as the caller whose answers
// keywords holds, who sees what viewer names (copyRunViewer). vectors are the queries' vectors by
// set's embedder, whose identity is identity. A query keywords holds no answer for is fused with
// no keyword hit.
func fusedThroughTheArms(t testing.TB, ctx context.Context, database *store.Store, set vectorsets.Set, identity string, viewer model.Viewer, floor float64, queries []Query, vectors [][]float32, keywords SavedRun) [][]FusedRow {
	t.Helper()
	fused := make([][]FusedRow, len(queries))
	statements := meaningOnlyStatements(t, set)
	for index, query := range queries {
		rows, err := meaningOnlyRows(ctx, database, statements[query.Project != ""], vectors[index], floor, identity, query.Project, viewer)
		if err != nil {
			t.Fatalf("query %s: %v", query.ID, err)
		}
		line, _ := keywords.Line(query.ID)
		answer, _, err := keywordAnswerOf(ctx, database, viewer, query, line)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := testConditions(ctx, database, &answer, meaningPlaces(rows, floor)); err != nil {
			t.Fatalf("query %s: %v", query.ID, err)
		}
		own, err := ownWindowsOf(ctx, database, set, identity, vectors[index], answer.Body)
		if err != nil {
			t.Fatalf("query %s: %v", query.ID, err)
		}
		fused[index] = Fuse(answer, rows, own, floor)
	}
	return fused
}

// degraded reports whether line is no answer to compare: no request of it answered 200, or the
// one that did answered degraded.
func degraded(line RunLine) bool {
	standing := line.Standing()
	return standing == nil || standing.Degraded != nil
}

// currentClient is the client of the candidate marked current among candidates, with that
// candidate.
func currentClient(t *testing.T, candidates []Candidate, signIn SignIn) (Candidate, Client) {
	t.Helper()
	for _, candidate := range candidates {
		if candidate.Current {
			client, err := NewClient(candidate, signIn)
			if err != nil {
				t.Fatal(err)
			}
			return candidate, client
		}
	}
	t.Fatal("no candidate is marked current")
	return Candidate{}, nil
}

// TestHarnessFusionMatchesMainsFullSearch is the harness's fusion control on the copy
// (dispatch://INFRA-5538, RC7): in a copy run of main and the head's commit, both served with
// production's embedder settings, main's keyword-only answers fused at the floor 0.25 with main's
// meaning list of the copy's own vectors, read through main's meaning arms and held to each
// query's conditions, and with the windows of the documents and comments of each query's body
// list, read as main's own-window legs read them (fusedThroughTheArms), are main's full-search top
// 10, for each query neither run answered degraded. embed-harness.sh's fusion-control mode runs it
// with the two saved runs of main the copy Job wrote. A query whose two lists differ fails it; the
// tuning half's are named, and the held-out half's counted.
func TestHarnessFusionMatchesMainsFullSearch(t *testing.T) {
	// Not parallel: a measurement on a copy, which embeds each query through a model service.
	if os.Getenv(fusionControlEnv) != "1" {
		t.Skip(fusionControlEnv + "=1 runs the fusion control on the copy " + benchtime.DatabaseURLEnv + " names (scripts/embed-harness.sh fusion-control); CI leaves both unset")
	}
	databaseURL := os.Getenv(benchtime.DatabaseURLEnv)
	if databaseURL == "" {
		t.Skip(benchtime.DatabaseURLEnv + " must name a copy of the corpus (scripts/embed-harness.sh fusion-control)")
	}
	ctx := context.Background()
	rig := openCopy(t, databaseURL, os.Getenv(serverURLEnv))
	set, err := ReadSet(os.Getenv(setEnv))
	if err != nil {
		t.Fatalf("%s: %v", setEnv, err)
	}
	keywords, err := ReadSavedRun(os.Getenv(keywordsEnv))
	if err != nil {
		t.Fatalf("%s: %v", keywordsEnv, err)
	}
	full, err := ReadSavedRun(os.Getenv(fullEnv))
	if err != nil {
		t.Fatalf("%s: %v", fullEnv, err)
	}
	if keywords.Header.Mode != ModeKeywordsOnly || full.Header.Mode != ModeFull || keywords.Header.SetVersion != set.Version || full.Header.SetVersion != set.Version {
		t.Fatalf("the runs are a %s run of set version %d and a %s run of set version %d, want main's %s and %s runs of set version %d",
			keywords.Header.Mode, keywords.Header.SetVersion, full.Header.Mode, full.Header.SetVersion, ModeKeywordsOnly, ModeFull, set.Version)
	}
	candidates, err := ParseCandidates(os.Getenv(candidatesEnv))
	if err != nil {
		t.Fatalf("%s: %v", candidatesEnv, err)
	}
	candidate, client := currentClient(t, candidates, signInFromEnv(t))
	read, held, err := copyCurrentSet(ctx, rig.database)
	if err != nil {
		t.Fatal(err)
	}
	if !held {
		t.Fatal("the copy holds no current vectors: no set search moved to, and no active identity of the embeddings store")
	}
	if read.Dimension != candidate.Size {
		t.Fatalf("the copy's current %s, and candidate %s, marked current, embeds at %d dimensions: it is not the model of the copy's vectors", read, candidate.Name, candidate.Size)
	}
	var queries []Query
	skipped := 0
	for _, query := range set.Queries {
		keywordLine, answered := keywords.Line(query.ID)
		fullLine, fullAnswered := full.Line(query.ID)
		if !answered || !fullAnswered || degraded(keywordLine) || degraded(fullLine) {
			skipped++
			continue
		}
		queries = append(queries, query)
	}
	if len(queries) == 0 {
		t.Fatalf("neither run answers a query of the set undegraded: %d queries left out", skipped)
	}
	vectors, err := EmbedTexts(ctx, client, candidate.Size, queryTexts(queries), embed.InputQuery, NewPace(client.Limits()), envInt(t, concurrencyEnv, defaultConcurrency))
	if err != nil {
		t.Fatalf("embed the queries for the copy's current vectors: %v", err)
	}
	viewer, err := copyRunViewer(ctx, rig.database)
	if err != nil {
		t.Fatal(err)
	}
	fused := fusedThroughTheArms(t, ctx, rig.database, read, read.Identity, viewer, vectorsets.DefaultFloor, queries, vectors, keywords)
	var tuning []string
	heldOut := 0
	for index, query := range queries {
		line, _ := full.Line(query.ID)
		if slices.Equal(topItems(FusedResults(fused[index], controlTop)), topItems(line.Results)) {
			continue
		}
		if query.HeldOut {
			heldOut++
		} else {
			tuning = append(tuning, query.ID)
		}
	}
	t.Logf("the fusion control at the floor %v: %d queries compared, %d left out as unanswered or degraded; %d differ from main's full-search top %d",
		vectorsets.DefaultFloor, len(queries), skipped, len(tuning)+heldOut, controlTop)
	if len(tuning)+heldOut > 0 {
		t.Errorf("the harness's fusion of main's keyword-only answers and main's meaning list is not main's full-search top %d for %d queries: of the tuning half %s, and %d of the held-out half",
			controlTop, len(tuning)+heldOut, strings.Join(tuning, ", "), heldOut)
	}
}

// headSet is the vector set the head's search reads on the copy, for the sample control: the live
// set of the new store whose id is id, or with id 0 the one live set of the new store that is not
// the harness's own; and, on a copy that holds no such set, the copy's current set
// (copyCurrentSet), which a head that serves production's model at main's text reads.
func headSet(ctx context.Context, database *store.Store, id int64) (vectorsets.Set, error) {
	found, err := database.Pool.Query(ctx, `
		select s.id, s.identity, s.text_version, s.dimension from embedding_sets s
		where s.store = 'embedding_set_rows' and s.dropped_at is null and s.identity <> $1 and ($2 = 0 or s.id = $2)
		order by s.id`, harnessSetIdentity, id)
	if err != nil {
		return vectorsets.Set{}, fmt.Errorf("read the head's vector set: %w", err)
	}
	sets, err := pgx.CollectRows(found, func(row pgx.CollectableRow) (vectorsets.Set, error) {
		set := vectorsets.Set{Store: vectorsets.SetRowsStore}
		var version int
		if err := row.Scan(&set.ID, &set.Identity, &version, &set.Dimension); err != nil {
			return set, err
		}
		var err error
		set.TextVersion, err = itemblocks.TextVersionOf(version)
		return set, err
	})
	if err != nil {
		return vectorsets.Set{}, fmt.Errorf("read the head's vector set: %w", err)
	}
	switch {
	case len(sets) == 1:
		return sets[0], nil
	case len(sets) > 1:
		return vectorsets.Set{}, fmt.Errorf("the copy holds %d live vector sets of the new store: name the head's with %s", len(sets), setIDEnv)
	case id != 0:
		return vectorsets.Set{}, fmt.Errorf("the copy holds no live vector set %d of the new store", id)
	}
	read, held, err := copyCurrentSet(ctx, database)
	if err != nil {
		return vectorsets.Set{}, err
	}
	if !held {
		return vectorsets.Set{}, errors.New("the copy holds no live vector set of the new store and no current vectors of the embeddings store")
	}
	return read, nil
}

// sampleShare is the sample control's measure: over the queries whose head list holds a row, the
// mean share of the head's top controlTop that the harness's top controlTop holds. head is each
// query's meaning list of the head's set, and harness the harness's saved run of the same setup.
// counted is how many queries the mean is over.
func sampleShare(queries []Query, head [][]Row, harness SavedRun) (mean float64, counted int) {
	for index, query := range queries {
		want := head[index][:min(len(head[index]), controlTop)]
		if len(want) == 0 {
			continue
		}
		line, _ := harness.Line(query.ID)
		got := topItems(line.Results)
		held := 0
		for _, row := range want {
			if slices.Contains(got, row.Item) {
				held++
			}
		}
		mean += float64(held) / float64(len(want))
		counted++
	}
	if counted > 0 {
		mean /= float64(counted)
	}
	return mean, counted
}

// sampleShareBound is the bound of the sample control: below it the sample does not stand for the
// corpus, so it grows and the candidates are compared again (cc-models' negative control).
const sampleShareBound = 0.8

// TestHarnessSampleControl is the harness's sample control (dispatch://INFRA-5538, RC3; the
// check cc-models), which embed-harness.sh's sample-control mode runs in the gate run's Job,
// where the head's build has embedded the whole copy with the chosen setup. For each query of the
// tuning half it reads the head's meaning list on the copy, the top 10 rows of the head's set at
// or above its floor before fusion, through a meaning-only rendering of the head's arms
// (meaningOnlyStatement), and it gives the mean share of that top 10 that the harness's top 10
// for the chosen setup holds. Below 0.8 it fails.
//
// The harness's list is its saved run of the chosen setup: the file DISPATCH_EMBED_HARNESS_RUN
// names, or the one embed-harness.sh has just had the harness write into the run's directory for
// the one candidate that is measured, at the one candidate length.
func TestHarnessSampleControl(t *testing.T) {
	// Not parallel: a measurement on a copy, which embeds each query through a model service.
	if os.Getenv(sampleControlEnv) != "1" {
		t.Skip(sampleControlEnv + "=1 runs the sample control on the copy " + benchtime.DatabaseURLEnv + " names (scripts/embed-harness.sh sample-control); CI leaves both unset")
	}
	databaseURL := os.Getenv(benchtime.DatabaseURLEnv)
	if databaseURL == "" {
		t.Skip(benchtime.DatabaseURLEnv + " must name a copy of the corpus (scripts/embed-harness.sh sample-control)")
	}
	ctx := context.Background()
	rig := openCopy(t, databaseURL, os.Getenv(serverURLEnv))
	cfg := harnessConfigFromEnv(t, rig)
	var measured []Candidate
	for _, candidate := range cfg.candidates {
		if candidate.Steps != StepsNone {
			measured = append(measured, candidate)
		}
	}
	if len(measured) != 1 || len(cfg.specRunes) != 1 {
		t.Fatalf("the sample control reads one chosen setup: %d candidates are measured at %d lengths; give the chosen candidate, steps=none on any other, and the chosen length", len(measured), len(cfg.specRunes))
	}
	chosen := measured[0]
	client, err := NewClient(chosen, cfg.signIn)
	if err != nil {
		t.Fatal(err)
	}
	value, err := strconv.ParseFloat(os.Getenv(floorEnv), 64)
	if err != nil {
		t.Fatalf("%s=%q: expected the chosen setup's floor", floorEnv, os.Getenv(floorEnv))
	}
	floor, err := FloorOf(value)
	if err != nil {
		t.Fatalf("%s: %v", floorEnv, err)
	}
	var setID int64
	if text := os.Getenv(setIDEnv); text != "" {
		if setID, err = strconv.ParseInt(text, 10, 64); err != nil || setID < 1 {
			t.Fatalf("%s=%q: expected the id of the head's vector set", setIDEnv, text)
		}
	}
	set, err := headSet(ctx, rig.database, setID)
	if err != nil {
		t.Fatal(err)
	}
	if set.Dimension != chosen.Size {
		t.Fatalf("the head's %s, and candidate %s embeds at %d dimensions: the candidate is not the one the head serves", set, chosen.Name, chosen.Size)
	}
	path := os.Getenv(runEnv)
	if path == "" {
		path = filepath.Join(cfg.out, LengthLabel(chosen.Name, cfg.specRunes[0])+".jsonl.gz")
	}
	harness, err := ReadSavedRun(path)
	if err != nil {
		t.Fatalf("the harness's saved run of the chosen setup: %v", err)
	}
	if harness.Header.SetVersion != cfg.set.Version {
		t.Fatalf("the harness's saved run answers set version %d, and the set is version %d", harness.Header.SetVersion, cfg.set.Version)
	}
	queries := cfg.set.Tuning()
	vectors, err := EmbedTexts(ctx, client, chosen.Size, queryTexts(queries), embed.InputQuery, NewPace(client.Limits()), cfg.concurrency)
	if err != nil {
		t.Fatalf("embed the queries for the head's vectors: %v", err)
	}
	head := make([][]Row, len(queries))
	statements := meaningOnlyStatements(t, set)
	for index, query := range queries {
		if head[index], err = meaningOnlyRows(ctx, rig.database, statements[query.Project != ""], vectors[index], floor.Value(), set.Identity, query.Project, *model.ServerViewer); err != nil {
			t.Fatalf("query %s: the head's meaning list: %v", query.ID, err)
		}
	}
	mean, counted := sampleShare(queries, head, harness)
	t.Logf("the sample control: over %d of the tuning half's %d queries whose list in the head's %s holds a row at or above the floor %s, the harness's top %d holds a mean share of %.3f of the head's top %d",
		counted, len(queries), set, floor, controlTop, mean, controlTop)
	if counted == 0 {
		t.Fatal("the head's set answers no query of the tuning half at its floor: the control measured nothing")
	}
	if mean < sampleShareBound {
		t.Errorf("the mean share is %.3f, below %.1f: the sample does not stand for the corpus; double it (--sample) and compare the candidates again", mean, sampleShareBound)
	}
}
