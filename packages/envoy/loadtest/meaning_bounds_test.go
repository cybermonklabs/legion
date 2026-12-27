package main

import (
	"encoding/json"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/fixtureenv"
)

const (
	meaningBoundsKindsFile     = "packages/envoy/internal/dispatch/store/meaning_graph_kinds.go"
	meaningBoundsResidencyFile = "packages/envoy/internal/dispatch/store/meaning_vectors_residency.go"
	meaningConstantsDispatch   = "packages/envoy/internal/dispatch/"
)

const meaningGraphKindsSource = `package store

// MeaningGraphKind is one of the HNSW graphs that each project's partition of meaning_vectors
// holds. The issue, ask and message graphs are partial on their kind over the stored prefix; a
// partial build is not a safe concurrent build, which these minutes-long builds accept. The
// document and comment graphs index a bits column that is null on every other kind and on a row
// marked text_repeat, so they need no predicate and their hours-long builds stay safe.
type MeaningGraphKind struct {
	Key string
	// VectorKind is meaning_vectors.kind of the rows the graph holds.
	VectorKind string
	// NodeKinds are the node kinds of the refs registry whose rows the graph holds, the blocks a
	// window covers among them, since a page names those through the registry.
	NodeKinds []string
	Column    string
	OpClass   string
	// Predicate is the build's where clause, "" for a graph with none.
	Predicate string
	// ExactBound is the slice size in copies up to which a slice is read exactly.
	ExactBound int
	// BytesPerRow is the build memory a row takes, measured at m 16 and ef_construction 64.
	BytesPerRow int
	// L is how many rows each walk hands up, and D how many the merge of every walk keeps, in a
	// search of more than one project.
	L, D int
	// OneProjectDepth is L, D and hnsw.ef_search in a search of one project.
	OneProjectDepth int
	// LeavesOut lists the graphstore visibilities whose rows the graph never holds. A visibility
	// that splits a project's readers and that the store admits for one of NodeKinds must be here,
	// with the column that marks it in meaning_vectors, or a reader could reach rows it may not read
	// through the graph.
	LeavesOut []string
}

// MeaningGraphKinds lists the graph kinds in the order the meaning arms run: issue, ask, message,
// document, comment.
var MeaningGraphKinds = []MeaningGraphKind{
	{
		Key: "issue", VectorKind: "issue", NodeKinds: []string{"issue"},
		Column: "embedding_prefix", OpClass: "halfvec_cosine_ops", Predicate: "kind = 'issue'",
		ExactBound: 5100, BytesPerRow: 2769, L: 150, D: 400, OneProjectDepth: 400,
	},
	{
		Key: "ask", VectorKind: "ask_part", NodeKinds: []string{"ask", "ask_block"},
		Column: "embedding_prefix", OpClass: "halfvec_cosine_ops", Predicate: "kind = 'ask_part'",
		ExactBound: 6590, BytesPerRow: 2769, L: 150, D: 400, OneProjectDepth: 400,
	},
	{
		Key: "message", VectorKind: "message_block", NodeKinds: []string{"message", "message_block"},
		Column: "embedding_prefix", OpClass: "halfvec_cosine_ops", Predicate: "kind = 'message_block'",
		ExactBound: 11669, BytesPerRow: 2769, L: 200, D: 400, OneProjectDepth: 1000,
	},
	{
		Key: "document", VectorKind: "document_block", NodeKinds: []string{"artifact", "block"},
		Column: "document_bits", OpClass: "bit_hamming_ops",
		ExactBound: 10000, BytesPerRow: 845, L: 1000, D: 3000, OneProjectDepth: 1700,
	},
	{
		Key: "comment", VectorKind: "comment_block", NodeKinds: []string{"comment", "comment_block"},
		Column: "comment_bits", OpClass: "bit_hamming_ops",
		ExactBound: 10000, BytesPerRow: 845, L: 3000, D: 3000, OneProjectDepth: 3000,
	},
}

// MeaningGraphKindOf answers the graph kind whose Key is key.
func MeaningGraphKindOf(key string) (MeaningGraphKind, bool) {
	for _, kind := range MeaningGraphKinds {
		if kind.Key == key {
			return kind, true
		}
	}
	return MeaningGraphKind{}, false
}

// MeaningGraphName names the graph of kind key on a partition of meaning_vectors, such as
// meaning_vectors_p_infra_issue_hnsw. A project key holds no underscore, so no graph's name is
// another partition's name with a suffix.
func MeaningGraphName(partition, key string) string {
	return partition + "_" + key + "_hnsw"
}
`

const meaningResidencySource = `package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ReadMeaningReach answers, read on q, how a meaning arm of each of kinds reaches each of projects
// (every project where projects is nil), by kind key and project, with each slice's copies
// (meaningReachSQL): exactly where the slice is small enough for its kind (meaningSliceExact),
// walked where it is larger and its graph is recorded warm, cold where its graph is built and not
// recorded, and missing where it has none. Each kind's ExactBound is its bound, so a caller that
// lowers one passes a copy. A search reads it in its own transaction, so the graphs it walks are
// the ones its snapshot's catalog names. The answer holds every project and kind asked for.
func ReadMeaningReach(ctx context.Context, q Queryer, projects []string, kinds []MeaningGraphKind) (map[string]map[string]MeaningReach, error) {
	keys, vectorKinds, bounds := make([]string, len(kinds)), make([]string, len(kinds)), make([]int64, len(kinds))
	byKey := make(map[string]MeaningGraphKind, len(kinds))
	reach := make(map[string]map[string]MeaningReach, len(kinds))
	for i, kind := range kinds {
		keys[i], vectorKinds[i], bounds[i] = kind.Key, kind.VectorKind, int64(kind.ExactBound)
		byKey[kind.Key] = kind
		reach[kind.Key] = map[string]MeaningReach{}
	}
	rows, err := q.Query(ctx, meaningReachSQL, projects, keys, vectorKinds, bounds)
	if err != nil {
		return nil, fmt.Errorf("read how the meaning arms reach their projects: %w", err)
	}
	var project, key string
	var copies int64
	var built, warm bool
	_, err = pgx.ForEachRow(rows, []any{&project, &key, &copies, &built, &warm}, func() error {
		state := MeaningReachMissing
		switch {
		case meaningSliceExact(byKey[key], copies):
			state = MeaningReachExact
		case warm:
			state = MeaningReachWalked
		case built:
			state = MeaningReachCold
		}
		reach[key][project] = MeaningReach{State: state, Copies: copies}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read how the meaning arms reach their projects: %w", err)
	}
	return reach, nil
}

// meaningSliceExact is whether a slice of copies of kind is read exactly. A prefix kind's bound is
// its crossover, below which an exact read is the faster; a bit kind's is the most copies an exact
// read stays within its budget at.
func meaningSliceExact(kind MeaningGraphKind, copies int64) bool {
	if kind.Predicate != "" {
		return copies < int64(kind.ExactBound)
	}
	return copies <= int64(kind.ExactBound)
}
`

func meaningBoundsGit(t *testing.T) (dir string, git func(args ...string) string, write func(path, src string)) {
	t.Helper()
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "GIT_") {
			fixtureenv.Unset(t, name)
		}
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	dir = t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
	git = func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=loadgen test", "-c", "user.email=loadgen@example.com", "-c", "init.defaultBranch=main"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write = func(path, src string) {
		t.Helper()
		path = filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	return dir, git, write
}

func meaningEdited(t *testing.T, src string, edits ...string) string {
	t.Helper()
	for i := 0; i+1 < len(edits); i += 2 {
		if !strings.Contains(src, edits[i]) {
			t.Fatalf("the source holds no %q to replace", edits[i])
		}
		src = strings.Replace(src, edits[i], edits[i+1], 1)
	}
	return src
}

func meaningStoreRepo(t *testing.T) (dir string, commit func(kinds, residency string) string) {
	t.Helper()
	dir, git, write := meaningBoundsGit(t)
	return dir, func(kinds, residency string) string {
		t.Helper()
		write(meaningBoundsKindsFile, kinds)
		write(meaningBoundsResidencyFile, residency)
		git("add", "-A")
		git("commit", "-q", "--allow-empty", "-m", "store")
		return git("rev-parse", "HEAD")
	}
}

func meaningConstantsRepo(t *testing.T) (dir, commit string) {
	t.Helper()
	dir, git, write := meaningBoundsGit(t)
	store, api := meaningConstantsDispatch+"store/", meaningConstantsDispatch+"api/"
	write(meaningBoundsKindsFile, meaningGraphKindsSource)
	write(meaningBoundsResidencyFile, meaningResidencySource+`
// MeaningVectorWalkLimit = 5 is no value of it; the declaration below is.
const (
	MeaningVectorWalkLimit = 3000
)
`)
	write(store+"walk.go", `package store

const meaningVectorPerArm = (MeaningVectorWalkLimit + 0x10) / meaningVectorArms << 1

var MeaningVectorWalkVar = 3000
`)
	write(store+"arms.go", "package store\n\nconst meaningVectorArms = 5\n")
	write(store+"twice_linux.go", "//go:build linux\n\npackage store\n\nconst meaningVectorTwice = 1\n")
	write(store+"twice_other.go", "//go:build !linux\n\npackage store\n\nconst meaningVectorTwice = 2\n")
	write(store+"below/below.go", "package below\n\nconst meaningVectorBelow = 9\n")
	write(api+"search.go", `package api

import "example.com/contracts"

const searchBM25RescoreDepth = 20

var meaningVectorWalkDepth = 3000

var (
	searchAssigned    = 40
	searchIncremented = 40
	searchPointed     = 40
)

const (
	searchWindowCandidates = 10 * contracts.SearchKindDepth
	searchName             = "walk"
	searchFirst            = iota
)

func shadow() int {
	meaningVectorWalkDepth := 1
	return meaningVectorWalkDepth
}

func lower() *int {
	searchAssigned = 20
	searchIncremented++
	return &searchPointed
}
`)
	write(api+"search_test.go", `package api

const searchTestDepth = 7

func init() { meaningVectorWalkDepth = 15 }
`)
	git("add", "-A")
	git("commit", "-q", "-m", "constants")
	return dir, git("rev-parse", "HEAD")
}

func meaningBoundsOutput(t *testing.T, args ...string) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	runErr := runMeaningBounds(args)
	os.Stdout = stdout
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	return string(out), runErr
}

func meaningRefused(t *testing.T, what, out string, err error, want ...string) {
	t.Helper()
	named := err != nil
	for _, w := range want {
		named = named && strings.Contains(err.Error(), w)
	}
	if !named || out != "" {
		t.Errorf("%s: meaning-bounds printed %q and ended with %v, want a refusal naming %q and nothing printed", what, out, err, want)
	}
}

const meaningBoundsKindsFlags = "-bound ask_part>=6590 -bound comment_block>10000 -bound document_block>10000 -bound issue>=5100 -bound message_block>=11669"

// TestMeaningBoundsReadsEachKindsBound: each kind's bound is the ExactBound its entry of the
// store's MeaningGraphKinds sets, as its parsed source declares it, not as a comment that names it,
// under the entry's VectorKind: large at the bound for a kind of a Predicate, which the residency
// read's comparison reads exactly below it, and above it for a kind of none, read exactly up to it.
// The first line is the -bound flag graph-walkable reads back to the same bounds, and the record
// after it names the commit as git resolves it, the comparison's file and function, and each
// kind's Key, file and symbol.
func TestMeaningBoundsReadsEachKindsBound(t *testing.T) {
	dir, commit := meaningStoreRepo(t)
	kinds := meaningEdited(t, meaningGraphKindsSource, "\t{\n\t\tKey: \"issue\"", "\t// ExactBound: 1 is no value of it; the entry below is.\n\t{\n\t\tKey: \"issue\"")
	sha := commit(kinds, meaningResidencySource)
	out, err := meaningBoundsOutput(t, "-repo", dir, "-commit", sha[:12])
	if err != nil {
		t.Fatalf("meaning-bounds: %v", err)
	}
	flags, record, _ := strings.Cut(out, "\n")
	if flags != meaningBoundsKindsFlags {
		t.Errorf("the first line is %q, want %q", flags, meaningBoundsKindsFlags)
	}
	var r meaningBoundsRecord
	if err := json.Unmarshal([]byte(record), &r); err != nil {
		t.Fatalf("the lines after the first are no JSON record: %v: %s", err, record)
	}
	if r.Commit != sha || r.Comparison != (meaningSource{File: meaningBoundsResidencyFile, Symbol: "meaningSliceExact"}) {
		t.Errorf("the record is %+v, want commit %s and the comparison meaningSliceExact of %s", r, sha, meaningBoundsResidencyFile)
	}
	want := map[string]meaningBoundSource{
		"issue":          {Key: "issue", Column: "embedding_prefix", Predicate: "kind = 'issue'", Bound: 5100, LargeWhen: ">=", File: meaningBoundsKindsFile, Symbol: "MeaningGraphKinds[issue].ExactBound"},
		"ask_part":       {Key: "ask", Column: "embedding_prefix", Predicate: "kind = 'ask_part'", Bound: 6590, LargeWhen: ">=", File: meaningBoundsKindsFile, Symbol: "MeaningGraphKinds[ask].ExactBound"},
		"message_block":  {Key: "message", Column: "embedding_prefix", Predicate: "kind = 'message_block'", Bound: 11669, LargeWhen: ">=", File: meaningBoundsKindsFile, Symbol: "MeaningGraphKinds[message].ExactBound"},
		"document_block": {Key: "document", Column: "document_bits", Predicate: "", Bound: 10000, LargeWhen: ">", File: meaningBoundsKindsFile, Symbol: "MeaningGraphKinds[document].ExactBound"},
		"comment_block":  {Key: "comment", Column: "comment_bits", Predicate: "", Bound: 10000, LargeWhen: ">", File: meaningBoundsKindsFile, Symbol: "MeaningGraphKinds[comment].ExactBound"},
	}
	for kind, w := range want {
		if r.Bounds[kind] != w {
			t.Errorf("the record's %s is %+v, want %+v", kind, r.Bounds[kind], w)
		}
	}
	if len(r.Bounds) != len(want) {
		t.Errorf("the record holds the bounds %v, want the five kinds'", r.Bounds)
	}
	parsed := meaningBoundsFlag{}
	fs := flag.NewFlagSet("graph-walkable", flag.ContinueOnError)
	fs.Var(parsed, "bound", "")
	if err := fs.Parse(strings.Fields(flags)); err != nil {
		t.Fatalf("graph-walkable's -bound refuses the printed flags: %v", err)
	}
	for kind, b := range r.Bounds {
		if parsed[kind] != (meaningBound{Bound: b.Bound, LargeWhen: b.LargeWhen}) {
			t.Errorf("the printed flag gives %s %+v, the record %+v", kind, parsed[kind], b)
		}
	}
	if len(parsed) != len(r.Bounds) {
		t.Errorf("the printed flag gives %v, the record %v", parsed, r.Bounds)
	}
	var source struct {
		Bounds map[string]struct {
			Key, Column, Predicate string
		} `json:"bounds"`
	}
	if err := json.Unmarshal([]byte(record), &source); err != nil {
		t.Fatal(err)
	}
	for kind, column := range map[string]string{"issue": "embedding_prefix", "ask_part": "embedding_prefix", "message_block": "embedding_prefix", "document_block": "document_bits", "comment_block": "comment_bits"} {
		if source.Bounds[kind].Column != column {
			t.Errorf("%s's source column = %q, want %s", kind, source.Bounds[kind].Column, column)
		}
	}
	if source.Bounds["ask_part"].Predicate != "kind = 'ask_part'" || source.Bounds["document_block"].Predicate != "" {
		t.Errorf("the kind predicates were not carried: %+v", source.Bounds)
	}
}

func TestMeaningBoundsWritesTheGraphKindsRecord(t *testing.T) {
	dir, commit := meaningStoreRepo(t)
	sha := commit(meaningGraphKindsSource, meaningResidencySource)
	path := filepath.Join(t.TempDir(), "graph-kinds.json")
	out, err := meaningBoundsOutput(t, "-repo", dir, "-commit", sha, "-out", path)
	if err != nil {
		t.Fatalf("meaning-bounds -out: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, printed, _ := strings.Cut(out, "\n")
	var saved, stdout any
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(printed), &stdout); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(saved, stdout) {
		t.Fatalf("the carried graph-kind record differs from stdout: %s", raw)
	}
}

// TestMeaningBoundsReadsTheComparisonTheResidencyReadCalls: the side of each kind's bound that is
// large is read from the comparison ReadMeaningReach calls, not assumed: one comparison for every
// kind gives every kind its side, and a branch on whether a field of the kind is "" is read either
// way round.
func TestMeaningBoundsReadsTheComparisonTheResidencyReadCalls(t *testing.T) {
	dir, commit := meaningStoreRepo(t)
	const branch = "\tif kind.Predicate != \"\" {\n\t\treturn copies < int64(kind.ExactBound)\n\t}\n\treturn copies <= int64(kind.ExactBound)\n"
	for _, tc := range []struct {
		what  string
		edits []string
		want  string
	}{
		{"exact up to the bound for every kind", []string{branch, "\treturn copies <= int64(kind.ExactBound)\n"},
			"-bound ask_part>6590 -bound comment_block>10000 -bound document_block>10000 -bound issue>5100 -bound message_block>11669"},
		{"exact below the bound for every kind", []string{branch, "\treturn copies < int64(kind.ExactBound)\n"},
			"-bound ask_part>=6590 -bound comment_block>=10000 -bound document_block>=10000 -bound issue>=5100 -bound message_block>=11669"},
		{"the branch on a field that is \"\"", []string{branch, "\tif kind.Predicate == \"\" {\n\t\treturn copies <= int64(kind.ExactBound)\n\t}\n\treturn copies < int64(kind.ExactBound)\n"},
			meaningBoundsKindsFlags},
	} {
		out, err := meaningBoundsOutput(t, "-repo", dir, "-commit", commit(meaningGraphKindsSource, meaningEdited(t, meaningResidencySource, tc.edits...)))
		if flags, _, _ := strings.Cut(out, "\n"); err != nil || flags != tc.want {
			t.Errorf("%s: meaning-bounds printed %q and ended with %v, want the first line %q", tc.what, flags, err, tc.want)
		}
	}
}

// TestMeaningBoundsRefusesAKindItCannotRead: a MeaningGraphKinds whose entries meaning-bounds
// cannot read each as one kind's bound is refused, naming what it found, and nothing is printed: a
// list of no literal, an entry of no literal or one that sets a field by no name, an entry with no
// Key or a Key of no string literal, an entry with no ExactBound or one of no whole-number literal
// of 0 or more, a VectorKind meaning_vectors does not hold, a kind listed twice by its Key or by
// its VectorKind, and a Predicate of no string literal where the comparison branches on it.
func TestMeaningBoundsRefusesAKindItCannotRead(t *testing.T) {
	dir, commit := meaningStoreRepo(t)
	for _, tc := range []struct {
		what  string
		edits []string
		want  []string
	}{
		{"a list of no literal", []string{"[]MeaningGraphKind{\n\t{", "meaningGraphKindsOf([]MeaningGraphKind{\n\t{", "\t},\n}\n\n// MeaningGraphKindOf", "\t},\n})\n\n// MeaningGraphKindOf"},
			[]string{"MeaningGraphKinds", "meaningGraphKindsOf("}},
		{"an entry of no literal", []string{"\t{\n\t\tKey: \"ask\", VectorKind: \"ask_part\", NodeKinds: []string{\"ask\", \"ask_block\"},\n\t\tColumn: \"embedding_prefix\", OpClass: \"halfvec_cosine_ops\", Predicate: \"kind = 'ask_part'\",\n\t\tExactBound: 6590, BytesPerRow: 2769, L: 150, D: 400, OneProjectDepth: 400,\n\t},", "\taskGraphKind,"},
			[]string{"entry 2", "askGraphKind"}},
		{"an entry that sets a field by no name", []string{"Key: \"ask\", VectorKind: \"ask_part\",", "\"ask\", VectorKind: \"ask_part\","},
			[]string{"entry 2", `"ask"`}},
		{"an entry with no Key", []string{"Key: \"ask\", ", ""}, []string{"entry 2", "Key"}},
		{"a Key of no string literal", []string{"Key: \"issue\"", "Key: issueKey"}, []string{"entry 1", "issueKey"}},
		{"an entry with no ExactBound", []string{"ExactBound: 6590, ", ""}, []string{"MeaningGraphKinds[ask]", "ExactBound"}},
		{"an ExactBound of a name", []string{"ExactBound: 5100", "ExactBound: issueBound"}, []string{"MeaningGraphKinds[issue]", "issueBound"}},
		{"an ExactBound below 0", []string{"ExactBound: 5100", "ExactBound: -5100"}, []string{"MeaningGraphKinds[issue]", "-5100"}},
		{"an ExactBound of no whole number", []string{"ExactBound: 11669", "ExactBound: 11669.5"}, []string{"MeaningGraphKinds[message]", "11669.5"}},
		{"a VectorKind meaning_vectors does not hold", []string{"VectorKind: \"comment_block\"", "VectorKind: \"comment_window\""}, []string{"MeaningGraphKinds[comment]", "comment_window"}},
		{"a kind listed twice", []string{"Key: \"ask\"", "Key: \"issue\""}, []string{"issue", "entries 1 and 2"}},
		{"a VectorKind listed twice", []string{"VectorKind: \"ask_part\"", "VectorKind: \"issue\""}, []string{"MeaningGraphKinds[issue]", "MeaningGraphKinds[ask]", "VectorKind issue"}},
		{"a Predicate of no string literal", []string{"Predicate: \"kind = 'message_block'\"", "Predicate: messagePredicate"}, []string{"MeaningGraphKinds[message]", "messagePredicate"}},
		{"an entry with no Column", []string{"Column: \"document_bits\", ", ""}, []string{"MeaningGraphKinds[document]", "Column"}},
		{"a Column of no string literal", []string{"Column: \"comment_bits\"", "Column: commentCol"}, []string{"MeaningGraphKinds[comment]", "commentCol"}},
	} {
		sha := commit(meaningEdited(t, meaningGraphKindsSource, tc.edits...), meaningResidencySource)
		out, err := meaningBoundsOutput(t, "-repo", dir, "-commit", sha)
		meaningRefused(t, tc.what, out, err, append(tc.want, meaningBoundsKindsFile)...)
	}
}

// TestMeaningBoundsRefusesAComparisonItCannotRead: a residency file whose read meaning-bounds
// cannot read as one comparison of a slice's copies with its kind's ExactBound is refused, naming
// what it found, and nothing is printed: no ReadMeaningReach, a ReadMeaningReach that calls no
// meaningSliceExact, no meaningSliceExact, one that compares another field or compares the other
// way, one that branches on no field being "", and one of another shape.
func TestMeaningBoundsRefusesAComparisonItCannotRead(t *testing.T) {
	dir, commit := meaningStoreRepo(t)
	for _, tc := range []struct {
		what  string
		edits []string
		want  []string
	}{
		{"no residency read", []string{"func ReadMeaningReach(", "func ReadMeaningReaches("}, []string{"ReadMeaningReach"}},
		{"a residency read that calls no comparison", []string{"case meaningSliceExact(byKey[key], copies):", "case copies < int64(byKey[key].ExactBound):"},
			[]string{"ReadMeaningReach", "meaningSliceExact"}},
		{"no comparison", []string{"func meaningSliceExact(", "func meaningSliceExactly("}, []string{"meaningSliceExact"}},
		{"a comparison of another field", []string{"return copies <= int64(kind.ExactBound)", "return copies <= int64(kind.BytesPerRow)"},
			[]string{"meaningSliceExact", "copies <= int64(kind.BytesPerRow)"}},
		{"a comparison the other way", []string{"return copies < int64(kind.ExactBound)", "return copies > int64(kind.ExactBound)"},
			[]string{"meaningSliceExact", "copies > int64(kind.ExactBound)"}},
		{"a branch on no field being \"\"", []string{"if kind.Predicate != \"\" {", "if kind.L > 150 {"}, []string{"meaningSliceExact", "kind.L > 150"}},
		{"a comparison of another shape", []string{"\tif kind.Predicate != \"\" {", "\tif copies == 0 {\n\t\treturn true\n\t}\n\tif kind.Predicate != \"\" {"},
			[]string{"meaningSliceExact", "3 statements"}},
	} {
		sha := commit(meaningGraphKindsSource, meaningEdited(t, meaningResidencySource, tc.edits...))
		out, err := meaningBoundsOutput(t, "-repo", dir, "-commit", sha)
		meaningRefused(t, tc.what, out, err, append(tc.want, meaningBoundsResidencyFile)...)
	}
}

// TestMeaningBoundsRefusesABuildWithNoKinds: a commit whose store lists no meaning graph kinds is
// refused by name, and nothing is printed: a store whose residency file declares one constant
// bound of every kind and holds no kinds file, a kinds file that declares no MeaningGraphKinds or
// one that lists no kind, a kinds file with no residency file beside it, and a commit the
// repository does not hold.
func TestMeaningBoundsRefusesABuildWithNoKinds(t *testing.T) {
	dir, git, write := meaningBoundsGit(t)
	commit := func(msg string) string {
		git("add", "-A")
		git("commit", "-q", "-m", msg)
		return git("rev-parse", "HEAD")
	}
	write(meaningBoundsResidencyFile, "package store\n\nconst MeaningVectorExactWindows = 10000\n")
	oneConstant := commit("one constant")
	write(meaningBoundsKindsFile, "package store\n\ntype MeaningGraphKind struct {\n\tKey string\n}\n")
	write(meaningBoundsResidencyFile, meaningResidencySource)
	noList := commit("no list")
	write(meaningBoundsKindsFile, "package store\n\nvar MeaningGraphKinds = []MeaningGraphKind{}\n")
	empty := commit("an empty list")
	write(meaningBoundsKindsFile, meaningGraphKindsSource)
	git("rm", "-q", meaningBoundsResidencyFile)
	noResidency := commit("no residency")
	for _, tc := range []struct {
		what, commit string
		want         []string
	}{
		{"the one constant", oneConstant, []string{meaningBoundsKindsFile, oneConstant}},
		{"no MeaningGraphKinds", noList, []string{meaningBoundsKindsFile, "MeaningGraphKinds"}},
		{"an empty list", empty, []string{meaningBoundsKindsFile, "MeaningGraphKinds", "no kind"}},
		{"no residency file", noResidency, []string{meaningBoundsResidencyFile, noResidency}},
		{"a commit the repository does not hold", "0123456789abcdef0123456789abcdef01234567", []string{"0123456789abcdef0123456789abcdef01234567"}},
	} {
		out, err := meaningBoundsOutput(t, "-repo", dir, "-commit", tc.commit)
		meaningRefused(t, tc.what, out, err, tc.want...)
	}
}

// TestMeaningBoundsRefusesBadFlags: the flags are judged before git runs.
func TestMeaningBoundsRefusesBadFlags(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"-commit", "HEAD"}, "-repo"},
		{[]string{"-repo", t.TempDir()}, "-commit"},
		{[]string{"-repo", t.TempDir(), "-commit", "HEAD", "extra"}, "extra"},
		{[]string{"-repo", t.TempDir(), "-commit", "HEAD", "-constant", "MeaningVectorWalkLimit"}, "MeaningVectorWalkLimit"},
		{[]string{"-repo", t.TempDir(), "-commit", "HEAD", "-constant", "../store.MeaningVectorWalkLimit"}, "../store.MeaningVectorWalkLimit"},
		{[]string{"-repo", t.TempDir(), "-commit", "HEAD", "-constant", "store.1x"}, "store.1x"},
		{[]string{"-repo", t.TempDir(), "-commit", "HEAD", "-constant", "store.MeaningGraphKinds[issue]"}, "store.MeaningGraphKinds[issue]"},
		{[]string{"-repo", t.TempDir(), "-commit", "HEAD", "-constant", "store.MeaningGraphKinds[].L"}, "store.MeaningGraphKinds[].L"},
		{[]string{"-repo", t.TempDir(), "-commit", "HEAD", "-constant", "store.MeaningGraphKinds[issue]].L"}, "store.MeaningGraphKinds[issue]].L"},
		{[]string{"-repo", t.TempDir(), "-commit", "HEAD", "-constant", "store.MeaningGraphKinds[issue].1x"}, "store.MeaningGraphKinds[issue].1x"},
		{[]string{"-repo", t.TempDir(), "-commit", "HEAD", "-constant", "api.MeaningGraphKinds[issue].L"}, "api.MeaningGraphKinds[issue].L"},
	} {
		if out, err := meaningBoundsOutput(t, tc.args...); err == nil || !strings.Contains(err.Error(), tc.want) || out != "" {
			t.Errorf("meaning-bounds %v printed %q and ended with %v, want a refusal naming %s", tc.args, out, err, tc.want)
		}
	}
}

type meaningConstantRecord struct {
	Value  int64  `json:"value"`
	Decl   string `json:"decl"`
	File   string `json:"file"`
	Symbol string `json:"symbol"`
}

func meaningConstantsOutput(t *testing.T, dir, commit string, refs ...string) map[string]meaningConstantRecord {
	t.Helper()
	args := []string{"-repo", dir, "-commit", commit}
	for _, ref := range refs {
		args = append(args, "-constant", ref)
	}
	out, err := meaningBoundsOutput(t, args...)
	if err != nil {
		t.Fatalf("meaning-bounds: %v", err)
	}
	flags, record, _ := strings.Cut(out, "\n")
	if flags != meaningBoundsKindsFlags {
		t.Errorf("the first line is %q, want %q", flags, meaningBoundsKindsFlags)
	}
	var r struct {
		Constants map[string]meaningConstantRecord `json:"constants"`
	}
	if err := json.Unmarshal([]byte(record), &r); err != nil {
		t.Fatalf("the lines after the first are no JSON record: %v: %s", err, record)
	}
	return r.Constants
}

// TestMeaningBoundsRecordsEachNamedConstant: each -constant PKG.NAME, given more than once, is read
// from the declarations of PKG's files outside its tests at the commit: a literal, not a comment
// that names it with another value; an expression of the package's constants of other files,
// divided as Go divides integers; an unexported name; and a variable only a test assigns, which a
// local of its name in a function does not hide. The record holds each by the name given, with its
// value, declaration, file and symbol, and the first line is the bounds as without -constant.
func TestMeaningBoundsRecordsEachNamedConstant(t *testing.T) {
	dir, commit := meaningConstantsRepo(t)
	store, api := meaningConstantsDispatch+"store/", meaningConstantsDispatch+"api/"
	cases := []struct {
		what, constant string
		want           meaningConstantRecord
	}{
		{"a literal", "store.MeaningVectorWalkLimit", meaningConstantRecord{3000, "const", meaningBoundsResidencyFile, "MeaningVectorWalkLimit"}},
		{"an expression of constants", "store.meaningVectorPerArm", meaningConstantRecord{1206, "const", store + "walk.go", "meaningVectorPerArm"}},
		{"an unexported name", "api.searchBM25RescoreDepth", meaningConstantRecord{20, "const", api + "search.go", "searchBM25RescoreDepth"}},
		{"a variable only a test assigns", "api.meaningVectorWalkDepth", meaningConstantRecord{3000, "var", api + "search.go", "meaningVectorWalkDepth"}},
	}
	var refs []string
	for _, tc := range cases {
		refs = append(refs, tc.constant)
	}
	constants := meaningConstantsOutput(t, dir, commit, refs...)
	for _, tc := range cases {
		if got, ok := constants[tc.constant]; !ok || got != tc.want {
			t.Errorf("%s: the record holds %s as %+v (present: %t), want %+v", tc.what, tc.constant, got, ok, tc.want)
		}
	}
	if len(constants) != len(cases) {
		t.Errorf("the record holds the constants %v, want the %d named", constants, len(cases))
	}
}

// TestMeaningBoundsRecordsEachKindsField: each -constant store.MeaningGraphKinds[KEY].FIELD is the
// whole-number literal that the entry whose Key is KEY sets FIELD to, recorded by the name given
// with the kinds file and the entry's field as its symbol, beside a PKG.NAME constant.
func TestMeaningBoundsRecordsEachKindsField(t *testing.T) {
	dir, commit := meaningConstantsRepo(t)
	field := func(value int64, symbol string) meaningConstantRecord {
		return meaningConstantRecord{value, "field", meaningBoundsKindsFile, symbol}
	}
	want := map[string]meaningConstantRecord{
		"store.MeaningGraphKinds[issue].L":                  field(150, "MeaningGraphKinds[issue].L"),
		"store.MeaningGraphKinds[message].L":                field(200, "MeaningGraphKinds[message].L"),
		"store.MeaningGraphKinds[document].D":               field(3000, "MeaningGraphKinds[document].D"),
		"store.MeaningGraphKinds[document].OneProjectDepth": field(1700, "MeaningGraphKinds[document].OneProjectDepth"),
		"store.MeaningGraphKinds[ask].ExactBound":           field(6590, "MeaningGraphKinds[ask].ExactBound"),
		"store.MeaningVectorWalkLimit":                      {3000, "const", meaningBoundsResidencyFile, "MeaningVectorWalkLimit"},
	}
	var refs []string
	for ref := range want {
		refs = append(refs, ref)
	}
	constants := meaningConstantsOutput(t, dir, commit, refs...)
	for ref, w := range want {
		if got, ok := constants[ref]; !ok || got != w {
			t.Errorf("the record holds %s as %+v (present: %t), want %+v", ref, got, ok, w)
		}
	}
	if len(constants) != len(want) {
		t.Errorf("the record holds the constants %v, want the %d named", constants, len(want))
	}
}

// TestMeaningBoundsRefusesAKindsFieldItCannotRead: a -constant store.MeaningGraphKinds[KEY].FIELD
// is refused, naming what could not be read, and nothing is printed, where no entry's Key is KEY,
// the entry sets no FIELD, or sets it to no whole-number literal.
func TestMeaningBoundsRefusesAKindsFieldItCannotRead(t *testing.T) {
	dir, commit := meaningConstantsRepo(t)
	for _, tc := range []struct {
		what, ref string
		want      []string
	}{
		{"a kind the list does not hold", "store.MeaningGraphKinds[project].L", []string{"MeaningGraphKinds", "project"}},
		{"a field the entry does not set", "store.MeaningGraphKinds[document].Predicate", []string{"MeaningGraphKinds[document]", "Predicate"}},
		{"a field of no whole number", "store.MeaningGraphKinds[issue].Column", []string{"MeaningGraphKinds[issue]", "Column", `"embedding_prefix"`}},
	} {
		out, err := meaningBoundsOutput(t, "-repo", dir, "-commit", commit, "-constant", "store.MeaningGraphKinds[issue].L", "-constant", tc.ref)
		meaningRefused(t, tc.what, out, err, append(tc.want, tc.ref)...)
	}
}

// TestMeaningBoundsRefusesAConstantItCannotRead: a -constant the commit's source does not declare
// once, outside PKG's tests, as an integer of literals and PKG's constants is refused, naming what
// could not be read, and nothing is printed, though another -constant is readable: a name no file
// declares, one only a package below PKG's directory declares, one only a test file declares, one
// two files declare for two builds, a variable a function assigns, increments or points to, an
// exported variable, a constant of another package's constant, of iota or of a string, and a
// package the commit does not hold.
func TestMeaningBoundsRefusesAConstantItCannotRead(t *testing.T) {
	dir, commit := meaningConstantsRepo(t)
	for _, tc := range []struct {
		what, constant string
		want           []string
	}{
		{"a name no file declares", "store.meaningVectorNone", []string{"meaningVectorNone"}},
		{"a name of a package below", "store.meaningVectorBelow", []string{"meaningVectorBelow"}},
		{"a name only a test declares", "api.searchTestDepth", []string{"searchTestDepth"}},
		{"a name declared twice", "store.meaningVectorTwice", []string{"meaningVectorTwice", "twice_linux.go", "twice_other.go"}},
		{"an assigned variable", "api.searchAssigned", []string{"searchAssigned"}},
		{"an incremented variable", "api.searchIncremented", []string{"searchIncremented"}},
		{"a variable pointed to", "api.searchPointed", []string{"searchPointed"}},
		{"an exported variable", "store.MeaningVectorWalkVar", []string{"MeaningVectorWalkVar"}},
		{"another package's constant", "api.searchWindowCandidates", []string{"contracts.SearchKindDepth"}},
		{"a constant of iota", "api.searchFirst", []string{"iota"}},
		{"a string", "api.searchName", []string{`"walk"`}},
		{"a package the commit does not hold", "nowhere.Depth", []string{meaningConstantsDispatch + "nowhere"}},
	} {
		out, err := meaningBoundsOutput(t, "-repo", dir, "-commit", commit, "-constant", "store.MeaningVectorWalkLimit", "-constant", tc.constant)
		meaningRefused(t, tc.what, out, err, tc.want...)
	}
}
